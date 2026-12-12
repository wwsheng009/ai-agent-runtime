package toolbroker

import (
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

const (
	// ContinueParentWorkNextAction releases a child wait without deciding
	// whether the parent's own task is complete.
	ContinueParentWorkNextAction = "continue_parent_work"
	synthesisSummaryLimit        = 1200
	// SynthesisChildLimit bounds the compact packet; full outputs remain in the
	// wait result / task capsule.
	SynthesisChildLimit = 16
)

// SynthesisChildResult is the bounded per-child projection used by the parent
// synthesis phase. Full child output stays in the wait result; this packet is
// deliberately small enough to be injected into a resume mailbox.
type SynthesisChildResult struct {
	TaskID            string   `json:"task_id,omitempty"`
	SessionID         string   `json:"session_id,omitempty"`
	Status            string   `json:"status,omitempty"`
	DurationMs        int64    `json:"duration_ms,omitempty"`
	Summary           string   `json:"summary,omitempty"`
	ResultDisposition string   `json:"result_disposition,omitempty"`
	Error             string   `json:"error,omitempty"`
	ArtifactRef       string   `json:"artifact_ref,omitempty"`
	RouteWarnings     []string `json:"route_warnings,omitempty"`
}

// SynthesisJobResult keeps process exit semantics separate from child sessions.
type SynthesisJobResult struct {
	JobID    string `json:"job_id"`
	Status   string `json:"status"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Error    string `json:"error,omitempty"`
}

// SynthesisPacket is the shared resume/synthesis contract for subagent_wait and
// batch completion mailboxes. It tells the parent what completed and in what
// order. Receiving child results never decides the parent's lifecycle.
type SynthesisPacket struct {
	BatchID         string                 `json:"batch_id,omitempty"`
	Status          string                 `json:"status,omitempty"`
	TaskCount       int                    `json:"task_count,omitempty"`
	CompletedCount  int                    `json:"completed_count,omitempty"`
	FailedCount     int                    `json:"failed_count,omitempty"`
	CanceledCount   int                    `json:"canceled_count,omitempty"`
	TimedOutCount   int                    `json:"timed_out_count,omitempty"`
	ElapsedMs       int64                  `json:"elapsed_ms,omitempty"`
	CompletionOrder []string               `json:"completion_order,omitempty"`
	Children        []SynthesisChildResult `json:"children,omitempty"`
	Jobs            []SynthesisJobResult   `json:"jobs,omitempty"`
	NextAction      string                 `json:"next_action,omitempty"`
	Truncated       bool                   `json:"truncated,omitempty"`
}

// BuildSynthesisPacketFromWaitResult derives the compact packet from a wait
// result. It is intentionally best-effort: a wait result without result rows
// returns nil rather than inventing a packet.
func BuildSynthesisPacketFromWaitResult(result *AgentWaitResult) *SynthesisPacket {
	if result == nil {
		return nil
	}
	agents := result.Agents
	if result.Agent != nil && !agentWaitListContains(agents, result.Agent) {
		agents = append(append([]AgentStatusResult(nil), agents...), *result.Agent)
	}
	if len(agents) == 0 && len(result.JobResults) == 0 {
		return nil
	}
	packet := &SynthesisPacket{
		TaskCount:  len(agents) + len(result.JobResults),
		NextAction: strings.TrimSpace(result.NextAction),
	}
	for _, obligation := range result.Obligations {
		if strings.EqualFold(strings.TrimSpace(obligation.SubjectKind), "batch") ||
			strings.HasPrefix(strings.TrimSpace(obligation.ObligationID), "batch_") {
			packet.BatchID = firstNonEmptySynthesisValue(obligation.SubjectID, obligation.ObligationID)
			break
		}
	}
	pending := 0
	for _, agent := range agents {
		status := agentResultStatus(agent)
		child := SynthesisChildResult{
			TaskID:            firstNonEmptySynthesisValue(agent.CurrentTaskID, agent.ID),
			SessionID:         strings.TrimSpace(agent.SessionID),
			Status:            status,
			Summary:           truncateSynthesisSummary(agent.Output),
			ResultDisposition: agent.ResultDisposition,
			Error:             strings.TrimSpace(agentResultError(agent, status)),
			RouteWarnings:     append([]string(nil), agent.RouteWarnings...),
		}
		if len(packet.Children) < SynthesisChildLimit {
			packet.Children = append(packet.Children, child)
		} else {
			packet.Truncated = true
		}
		switch synthesisStatusClass(child.Status) {
		case "completed":
			packet.CompletedCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		case "failed":
			packet.FailedCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		case "canceled":
			packet.CanceledCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		case "timed_out":
			packet.TimedOutCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		default:
			pending++
		}
	}
	for _, job := range result.JobResults {
		item := SynthesisJobResult{JobID: job.JobID, Status: jobResultStatus(job),
			ExitCode: job.ExitCode, Summary: truncateSynthesisSummary(job.Output),
			Error: firstNonEmptySynthesisValue(job.ErrorCode, job.Message)}
		if job.ExitCode != nil && *job.ExitCode != 0 {
			item.Error = fmt.Sprintf("process exit code %d: %s", *job.ExitCode, item.Error)
		}
		if len(packet.Children)+len(packet.Jobs) < SynthesisChildLimit {
			packet.Jobs = append(packet.Jobs, item)
		} else {
			packet.Truncated = true
		}
		switch synthesisStatusClass(item.Status) {
		case "completed":
			packet.CompletedCount++
		case "failed":
			packet.FailedCount++
		case "canceled":
			packet.CanceledCount++
		case "timed_out":
			packet.TimedOutCount++
		default:
			pending++
		}
		if synthesisStatusClass(item.Status) != "pending" {
			packet.CompletionOrder = append(packet.CompletionOrder, "job:"+job.JobID)
		}
	}
	if isLegacyChildFinalizationAction(packet.NextAction) || (pending == 0 && packet.NextAction == "") {
		packet.NextAction = ContinueParentWorkNextAction
	}
	return packet
}

// AttachSynthesisPacket refreshes the result packet and child-settlement fact.
// Settlement only releases waiting; it must not require parent finalization.
// Recompute from the rows rather than trusting flags from older hosts.
func AttachSynthesisPacket(result *AgentWaitResult) *AgentWaitResult {
	if result == nil {
		return nil
	}
	result.FinalizationRequired = false
	result.ChildrenSettled = false
	if isLegacyChildFinalizationAction(result.NextAction) {
		result.NextAction = ContinueParentWorkNextAction
	}
	packet := BuildSynthesisPacketFromWaitResult(result)
	result.Synthesis = packet
	if packet == nil {
		return result
	}
	pendingObligations := 0
	for _, obligation := range result.Obligations {
		if !obligation.Terminal {
			pendingObligations++
		}
	}
	result.ChildrenSettled = result.PendingCount == 0 && pendingObligations == 0 &&
		len(result.Obligations) > 0 && packet.TaskCount > 0 &&
		packet.CompletedCount+packet.FailedCount+packet.CanceledCount+packet.TimedOutCount >= packet.TaskCount
	return result
}

func isLegacyChildFinalizationAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "finalize", "synthesize_and_finalize":
		return true
	default:
		return false
	}
}

// synthesisStatusClass maps a child status onto the packet's coarse buckets
// through the shared execution vocabulary, so the wait/synthesis packet cannot
// classify a status differently from the parent join or the UI projection.
//
// One deliberate exception stays visible here: "skipped" means the child never
// ran (dependency failed), which this packet has always reported under canceled.
func synthesisStatusClass(status string) string {
	lower := strings.ToLower(strings.TrimSpace(status))
	// Legacy spellings that predate the shared vocabulary stay explicit before
	// the lookup. They are task/session-only words, not execution states:
	//   - "idle" is a child session that finished and went back to idle — it is
	//     a COMPLETED child in a synthesis packet (a subagent_wait that saw
	//     "idle" must count the child as ready, not pending). Mapping it through
	//     the runtime vocabulary would turn it into ExecutionPending and leave
	//     the parent turn waiting forever.
	//   - "complete"/"success" are normal-completion aliases.
	//   - "failure"/"error"/"failed_with_result" are failure aliases.
	//   - "skipped" is work that never ran (dependency failed).
	switch lower {
	case "idle", "complete", "success":
		return "completed"
	case "failure", "error", "failed_with_result":
		return "failed"
	case "skipped", "cancelled":
		return "canceled"
	}
	execution := subagentbatch.ExecutionStatusFromRuntimeStatus(status)
	if execution == "" {
		execution = subagentbatch.ExecutionStatusFromBatch(subagentbatch.BatchStatus(lower))
	}
	switch execution {
	case subagentbatch.ExecutionSucceeded:
		return "completed"
	case subagentbatch.ExecutionFailed:
		return "failed"
	case subagentbatch.ExecutionCanceled, subagentbatch.ExecutionOrphaned:
		return "canceled"
	case subagentbatch.ExecutionTimedOut:
		return "timed_out"
	default:
		return "pending"
	}
}

func truncateSynthesisSummary(value string) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) <= synthesisSummaryLimit {
		return value
	}
	return string(runes[:synthesisSummaryLimit]) + "…"
}

func firstNonEmptySynthesisValue(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
