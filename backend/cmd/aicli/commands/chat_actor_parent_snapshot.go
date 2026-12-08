package commands

import (
	"context"
	"strings"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// newLocalResumeAdmission builds the CLI host's view of the shared admission
// decision service. It is intentionally a thin adapter: the decision logic lives
// in supervision and is shared byte-for-byte with the API host.
func (h *localChatRuntimeHost) newLocalResumeAdmission() *supervision.ResumeAdmissionService {
	if h == nil || h.Supervision == nil || h.Supervision.Store == nil {
		return nil
	}
	var suspensions subagentbatch.BatchStore
	if h.SubagentBatches != nil {
		suspensions = h.SubagentBatches
	}
	return supervision.NewResumeAdmissionService(supervision.ResumeAdmissionConfig{
		Suspensions:    suspensions,
		ParentStates:   supervision.ParentTurnSnapshotFunc(h.localParentTurnSnapshot),
		AgentSessions:  h.agentSessionObligationResolver(),
		Teams:          h.teamObligationResolver(),
		BackgroundJobs: h.backgroundJobObligationResolver(),
	})
}

// localParentTurnSnapshot maps the CLI's durable RuntimeState to the neutral
// admission snapshot. The phase is authoritative when written by the actor; an
// older state without TurnPhase is inferred from the suspension/finalized ids.
func (h *localChatRuntimeHost) localParentTurnSnapshot(ctx context.Context, sessionID string) (*supervision.ParentTurnSnapshot, error) {
	if h == nil {
		return nil, nil
	}
	var state *runtimechat.RuntimeState
	if h.RuntimeStore != nil {
		loaded, err := h.RuntimeStore.LoadState(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		state = loaded
	}
	snapshot := &supervision.ParentTurnSnapshot{
		SessionID: strings.TrimSpace(sessionID),
		Status:    string(runtimechat.SessionIdle),
		Phase:     supervision.ParentTurnUnknown,
	}
	if state != nil {
		if stateSessionID := strings.TrimSpace(state.SessionID); stateSessionID != "" {
			snapshot.SessionID = stateSessionID
		}
		snapshot.Status = string(state.Status)
		snapshot.CurrentTurnID = state.CurrentTurnID
		snapshot.CurrentEpisodeID = state.CurrentEpisodeID
		snapshot.SuspendedTurnID = state.SuspendedTurnID
		snapshot.SuspendedEpisodeID = state.SuspendedEpisodeID
		snapshot.FinalizedTurnID = state.FinalizedTurnID
		snapshot.FinalizedEpisodeID = state.FinalizedEpisodeID
		if phase := strings.TrimSpace(string(state.TurnPhase)); phase != "" {
			snapshot.Phase = supervision.ParentTurnState(phase)
		} else {
			switch {
			case strings.TrimSpace(state.SuspendedTurnID) != "":
				snapshot.Phase = supervision.ParentTurnParked
			case strings.TrimSpace(state.FinalizedTurnID) != "":
				snapshot.Phase = supervision.ParentTurnFinalized
			case strings.TrimSpace(state.CurrentTurnID) != "":
				snapshot.Phase = supervision.ParentTurnRunning
			}
		}
	}
	if localParentTurnStatusBusy(snapshot.Status) {
		return snapshot, nil
	}
	if h.SubagentBatches != nil && strings.TrimSpace(snapshot.SuspendedTurnID) == "" {
		records, err := h.SubagentBatches.ListTurnSuspensions(ctx, strings.TrimSpace(sessionID))
		if err != nil {
			// An unreadable suspension ledger is retryable, never "not parked".
			return nil, err
		}
		for _, record := range records {
			if snapshot.AdoptSuspension(record) {
				break
			}
		}
	}
	if state == nil && strings.TrimSpace(snapshot.SuspendedTurnID) == "" {
		// Unknown session state stays retryable; a synthetic idle snapshot
		// would consume a wake as notification-only.
		return nil, nil
	}
	return snapshot, nil
}

func localParentTurnStatusBusy(status string) bool {
	switch runtimechat.SessionStatus(strings.TrimSpace(status)) {
	case runtimechat.SessionRunning, runtimechat.SessionWaitingApproval,
		runtimechat.SessionWaitingInput, runtimechat.SessionRewinding:
		return true
	default:
		return false
	}
}
