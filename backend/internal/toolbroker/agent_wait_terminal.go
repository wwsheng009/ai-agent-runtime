package toolbroker

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// MaterializedResultCohort returns a copy of the canonical cohort proven by
// terminal result loading. It is deliberately absent from JSON: receiving a
// lifecycle packet (or decoding one supplied by another tool) is not evidence.
func (r *AgentWaitResult) MaterializedResultCohort() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.materializedCohort...)
}

// BuildTerminalAgentWaitResult performs one read of the entire parked cohort.
// An all-terminal ledger means "do not wait", not "omit the results": returning
// an empty finalize result leaves the durable ResultsConsumed gate closed and
// the parent parks again after its only settlement wake was already delivered.
//
// Hosts supply their existing durable batch/session readers. Targets come only
// from the caller's ledger, not model-supplied ids; even a wait for the last
// child must deliver all results before the per-turn consumption gate can close.
func BuildTerminalAgentWaitResult(
	ctx context.Context,
	observed *AgentWaitResult,
	obligations []AgentWaitObligation,
	baseline []string,
	load func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error),
	loadJobs ...AgentWaitJobLoader,
) (*AgentWaitResult, error) {
	// Capture before any result reader runs. Shared wait flows also fence the
	// ledger projection with this snapshot; direct callers capture here.
	settlement := agentWaitSettlementForResult(ctx)
	startedAt := time.Now()
	result := &AgentWaitResult{}
	if observed != nil {
		// Keep window timing, mailbox events and interruption metadata when a
		// formerly pending ledger settles during the observation.
		*result = *observed
	}
	result.Agent, result.Agents = nil, nil
	result.JobResults = nil
	result.ReadyCount, result.PendingCount = 0, 0
	result.ReadyIDs, result.PendingIDs = nil, nil
	result.MatchedID, result.MatchedSessionID = "", ""
	result.Synthesis = nil
	result.materializedCohort = nil
	result.receipt = nil
	result.ExecutionContinues = false
	seen := make(map[string]bool)
	complete := len(obligations) > 0
	cohort := make([]string, 0, len(obligations))
	for _, obligation := range obligations {
		if !obligation.Terminal {
			return nil, fmt.Errorf("terminal wait requires a terminal ledger: %s", obligation.ObligationID)
		}
		if obligation.SubjectKind == "background_job" {
			if len(loadJobs) == 0 || loadJobs[0] == nil {
				complete = false
				result.PendingCount++
				result.PendingIDs = append(result.PendingIDs, obligation.ObligationID)
				continue
			}
			job, err := loadJobs[0](ctx, obligation)
			if err != nil {
				return nil, err
			}
			cohort = append(cohort, obligation.ObligationID)
			if job != nil {
				result.JobResults = append(result.JobResults, *job)
			}
			if job == nil || job.JobID != obligation.SubjectID || !job.complete ||
				synthesisStatusClass(jobResultStatus(*job)) == "pending" {
				complete = false
				result.PendingCount++
				result.PendingIDs = append(result.PendingIDs, obligation.ObligationID)
			} else {
				result.ReadyCount++
				result.ReadyIDs = append(result.ReadyIDs, obligation.ObligationID)
			}
			continue
		}
		if obligation.SubjectKind != "batch" && obligation.SubjectKind != "agent_session" {
			complete = false
			result.PendingCount++
			result.PendingIDs = append(result.PendingIDs, obligation.ObligationID)
			continue
		}
		if load == nil {
			return nil, fmt.Errorf("terminal wait result reader is unavailable")
		}
		agents, err := load(ctx, obligation)
		if err != nil {
			return nil, err
		}
		if len(agents) == 0 {
			complete = false
		}
		cohort = append(cohort, obligation.ObligationID)
		for _, item := range agents {
			id := firstNonEmptySynthesisValue(item.SessionID, item.ID)
			// Unstarted tasks can share a task id across different batches.
			// Deduplicate only within the same obligation, never across them.
			key := obligation.ObligationID + "|" + id + "|" + item.CurrentTaskID
			if seen[key] {
				continue
			}
			seen[key] = true
			status := agentResultStatus(item)
			item.Error = agentResultError(item, status)
			result.Agents = append(result.Agents, item)
			if !item.Exists || synthesisStatusClass(status) == "pending" ||
				(strings.TrimSpace(item.Output) == "" && strings.TrimSpace(item.Error) == "") {
				complete = false
			}
			if item.Exists && synthesisStatusClass(status) != "pending" {
				result.ReadyCount++
				result.ReadyIDs = append(result.ReadyIDs, id)
				if result.Agent == nil {
					copy := item
					result.Agent = &copy
					result.MatchedID = item.ID
					result.MatchedSessionID = item.SessionID
				}
			} else {
				// Missing data or a restarted child is not evidence of consumed
				// results, even if an older lifecycle projection was terminal.
				result.PendingCount++
				result.PendingIDs = append(result.PendingIDs, id)
			}
		}
	}
	if observed != nil {
		startedAt = time.Time{}
	}
	result = ApplyAgentWaitLedger(FinalizeAgentWaitResult(result, startedAt), obligations, baseline)
	if complete && result.ChildrenSettled {
		result.materializedCohort = cohort
		sealAgentWaitReceipt(result, settlement)
	}
	if !complete || result.PendingCount > 0 {
		result.NextAction = "inspect: terminal ledger has unavailable, incomplete or non-terminal results; inspect subagent_status / subagent_inspect_task or job_output before finalizing. Truncated job output is not consumption evidence"
		if result.Synthesis != nil {
			result.Synthesis.NextAction = result.NextAction
		}
	}
	return result, nil
}
