package subagentbatch

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ObligationState is the normalized lifecycle state of one obligation,
// independent of which durable store owns it. Readers must consume this
// vocabulary instead of comparing per-kind status strings.
type ObligationState string

const (
	ObligationPending   ObligationState = "pending"
	ObligationRunning   ObligationState = "running"
	ObligationSucceeded ObligationState = "succeeded"
	ObligationFailed    ObligationState = "failed"
	ObligationCanceled  ObligationState = "canceled"
	ObligationTimedOut  ObligationState = "timed_out"
	ObligationOrphaned  ObligationState = "orphaned"
	ObligationUnknown   ObligationState = "unknown"
)

// Obligation kinds. The strings match the id prefixes on TurnSuspension.
const (
	ObligationKindBatch         = "batch"
	ObligationKindAgentSession  = "agent_session"
	ObligationKindTeam          = "team"
	ObligationKindBackgroundJob = "job"
)

// ObligationView is the only read contract between an obligation's owning
// store and the parked-turn join logic. Terminal is explicit so callers never
// infer terminality from a status string.
type ObligationView struct {
	ID         string
	Kind       string
	State      ObligationState
	Terminal   bool
	ErrorClass string
	ErrorCode  string
	Summary    string
	ResultRef  string
	UpdatedAt  time.Time
	// LastProgressAt is the last observed progress timestamp, when the owning
	// store can provide one. Zero means unknown.
	LastProgressAt time.Time
}

// BatchStatusObligationState is the single batch-status mapping. It is a thin
// alias over the shared execution vocabulary so batch and non-batch statuses
// cannot drift apart.
func BatchStatusObligationState(status BatchStatus) ObligationState {
	return ObligationStateFromExecution(ExecutionStatusFromBatch(status))
}

// terminalObligationView is the legacy terminal-only projection kept for
// resolvers that cannot report a specific state. Terminal=true means the child
// finished successfully in this protocol; a resolver with real state must use a
// detail view instead.
func terminalObligationView(id, kind string, terminal, found bool) ObligationView {
	if !found {
		return ObligationView{ID: id, Kind: kind, State: ObligationUnknown}
	}
	if terminal {
		execution := ExecutionSucceeded
		return ObligationView{ID: id, Kind: kind, State: ObligationStateFromExecution(execution), Terminal: ExecutionTerminal(execution)}
	}
	execution := ExecutionRunning
	return ObligationView{ID: id, Kind: kind, State: ObligationStateFromExecution(execution), Terminal: ExecutionTerminal(execution)}
}

// JoinObligationViews reads every obligation kind once and returns the only
// view list permitted to decide terminality. Missing rows become
// ObligationUnknown, never completion.
func JoinObligationViews(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	resolvers ObligationResolvers,
) ([]ObligationView, error) {
	if record == nil {
		return nil, nil
	}
	// U1 single identity: every obligation is first resolved to its ExecutionIdentity
	// so kind selection never relies on string heuristics at the call site.
	obligationIDs := record.RequiredObligationIDs()
	if len(obligationIDs) == 0 {
		obligationIDs = record.ObligationIDs
	}
	var batchIDs, agentSessionIDs, teamIDs, jobIDs []string
	for _, obligationID := range obligationIDs {
		identity, ok := ExecutionIdentityFromObligation(obligationID)
		if !ok {
			continue
		}
		switch identity.Kind {
		case ExecutionKindAgentSession:
			agentSessionIDs = append(agentSessionIDs, identity.DomainRecordID)
		case ExecutionKindTeam:
			teamIDs = append(teamIDs, identity.DomainRecordID)
		case ExecutionKindBackgroundJob:
			jobIDs = append(jobIDs, identity.DomainRecordID)
		default:
			batchIDs = append(batchIDs, identity.DomainRecordID)
		}
	}
	views := make([]ObligationView, 0, len(batchIDs)+len(agentSessionIDs)+len(teamIDs)+len(jobIDs))

	for _, batchID := range batchIDs {
		if store == nil {
			views = append(views, ObligationView{ID: batchID, Kind: ObligationKindBatch, State: ObligationUnknown})
			continue
		}
		batch, err := store.GetBatch(ctx, batchID)
		if err != nil {
			return nil, err
		}
		if batch == nil {
			views = append(views, ObligationView{ID: batchID, Kind: ObligationKindBatch, State: ObligationUnknown})
			continue
		}
		execution := ExecutionStatusFromBatch(batch.Status)
		view := ObligationView{
			ID:         batchID,
			Kind:       ObligationKindBatch,
			State:      ObligationStateFromExecution(execution),
			Terminal:   ExecutionTerminal(execution),
			ErrorClass: strings.TrimSpace(batch.ErrorClass),
			Summary:    firstNonEmptyString(batch.ErrorDetail, batch.CancelReason),
			ResultRef:  batch.ResultSummaryRef,
			UpdatedAt:  batch.UpdatedAt,
		}
		view.LastProgressAt = batch.UpdatedAt
		if batch.StartedAt != nil && view.LastProgressAt.Before(*batch.StartedAt) {
			view.LastProgressAt = *batch.StartedAt
		}
		// A status the mapping does not know stays explicitly unknown (Terminal
		// is false), so a strict resume read blocks instead of treating it as
		// completion. Both fields come from the one execution mapping above.
		views = append(views, view)
	}

	for _, sessionID := range agentSessionIDs {
		if resolvers.AgentSessions == nil {
			views = append(views, ObligationView{ID: AgentSessionObligationID(sessionID), Kind: ObligationKindAgentSession, State: ObligationUnknown})
			continue
		}
		if detail, ok := resolvers.AgentSessions.(AgentSessionObligationViewResolver); ok {
			view, found, err := detail.AgentSessionObligationView(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if !found {
				views = append(views, ObligationView{ID: AgentSessionObligationID(sessionID), Kind: ObligationKindAgentSession, State: ObligationUnknown})
				continue
			}
			view.ID = AgentSessionObligationID(sessionID)
			view.Kind = ObligationKindAgentSession
			views = append(views, normalizeObligationView(view))
			continue
		}
		terminal, found, err := resolvers.AgentSessions.AgentSessionTerminal(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		views = append(views, terminalObligationView(AgentSessionObligationID(sessionID), ObligationKindAgentSession, terminal, found))
	}

	for _, teamID := range teamIDs {
		if resolvers.Teams == nil {
			views = append(views, ObligationView{ID: TeamObligationID(teamID), Kind: ObligationKindTeam, State: ObligationUnknown})
			continue
		}
		if detail, ok := resolvers.Teams.(TeamObligationViewResolver); ok {
			view, found, err := detail.TeamObligationView(ctx, teamID)
			if err != nil {
				return nil, err
			}
			if !found {
				views = append(views, ObligationView{ID: TeamObligationID(teamID), Kind: ObligationKindTeam, State: ObligationUnknown})
				continue
			}
			view.ID = TeamObligationID(teamID)
			view.Kind = ObligationKindTeam
			views = append(views, normalizeObligationView(view))
			continue
		}
		terminal, found, err := resolvers.Teams.TeamTerminal(ctx, teamID)
		if err != nil {
			return nil, err
		}
		views = append(views, terminalObligationView(TeamObligationID(teamID), ObligationKindTeam, terminal, found))
	}

	for _, jobID := range jobIDs {
		if resolvers.BackgroundJobs == nil {
			views = append(views, ObligationView{ID: BackgroundJobObligationID(jobID), Kind: ObligationKindBackgroundJob, State: ObligationUnknown})
			continue
		}
		if detail, ok := resolvers.BackgroundJobs.(BackgroundJobObligationViewResolver); ok {
			view, found, err := detail.BackgroundJobObligationView(ctx, jobID)
			if err != nil {
				return nil, err
			}
			if !found {
				views = append(views, ObligationView{ID: BackgroundJobObligationID(jobID), Kind: ObligationKindBackgroundJob, State: ObligationUnknown})
				continue
			}
			view.ID = BackgroundJobObligationID(jobID)
			view.Kind = ObligationKindBackgroundJob
			views = append(views, normalizeObligationView(view))
			continue
		}
		terminal, found, err := resolvers.BackgroundJobs.BackgroundJobTerminal(ctx, jobID)
		if err != nil {
			return nil, err
		}
		views = append(views, terminalObligationView(BackgroundJobObligationID(jobID), ObligationKindBackgroundJob, terminal, found))
	}

	return views, nil
}

// VerdictFromObligationViews is the only view -> TurnJoinVerdict translation.
// A batch that vanished is MissingBatch (strict-only block); every other
// unknown id is Unresolved (both readings block).
func VerdictFromObligationViews(views []ObligationView) TurnJoinVerdict {
	var verdict TurnJoinVerdict
	verdict.Total = len(views)
	for _, view := range views {
		switch {
		case view.State == ObligationUnknown && strings.EqualFold(view.Kind, ObligationKindBatch):
			verdict.MissingBatch++
		case view.State == ObligationUnknown:
			verdict.Unresolved++
		default:
			verdict.Known++
			if view.Terminal {
				verdict.Terminal++
			} else {
				verdict.Pending++
			}
		}
	}
	return verdict
}

// ValidateObligationView rejects an inconsistent view (terminal flag disagreeing
// with the state) so tests and new resolvers fail closed instead of drifting.
func ValidateObligationView(view ObligationView) error {
	terminalState := view.State == ObligationSucceeded ||
		view.State == ObligationFailed ||
		view.State == ObligationCanceled ||
		view.State == ObligationTimedOut ||
		view.State == ObligationOrphaned
	if terminalState != view.Terminal {
		return fmt.Errorf("obligation view %s/%s: state %q and terminal=%v disagree",
			view.Kind, view.ID, view.State, view.Terminal)
	}
	return nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// normalizeObligationView keeps Terminal consistent with State and fills the
// identity fields a detail resolver may omit.
// normalizeObligationView makes Terminal authoritative from State using the
// shared execution vocabulary, so a detail resolver's own Terminal flag can
// never disagree with its State.
func normalizeObligationView(view ObligationView) ObligationView {
	execution := ExecutionStatusFromObligationState(view.State)
	view.Terminal = ExecutionTerminal(execution)
	return view
}
