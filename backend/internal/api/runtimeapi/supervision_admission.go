package runtimeapi

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// newAPIResumeAdmission builds the API host's adapter around the same
// supervision.ResumeAdmissionService used by the CLI host. Decision logic stays
// host-neutral; only the durable runtime-state read differs.
func (h *Handler) newAPIResumeAdmission() *supervision.ResumeAdmissionService {
	if h == nil || h.getSupervisionStore() == nil {
		return nil
	}
	return supervision.NewResumeAdmissionService(supervision.ResumeAdmissionConfig{
		Suspensions:    h.peekSubagentBatchStore(),
		ParentStates:   supervision.ParentTurnSnapshotFunc(h.apiParentTurnSnapshot),
		AgentSessions:  h.agentSessionObligationResolver(),
		Teams:          h.teamObligationResolver(),
		BackgroundJobs: h.backgroundJobObligationResolver(),
	})
}

func (h *Handler) apiParentTurnSnapshot(ctx context.Context, sessionID string) (*supervision.ParentTurnSnapshot, error) {
	store := h.getSessionRuntimeStore()
	if store == nil {
		return nil, nil
	}
	state, err := store.LoadState(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	snapshot := apiParentTurnSnapshotFromState(sessionID, state)
	if apiRuntimeStateBusy(state) {
		return snapshot, nil
	}
	record, resolveErr := h.apiParentTurnRecord(ctx, sessionID, state)
	if resolveErr != nil {
		// An unreadable suspension ledger is retryable, never "not parked".
		return nil, resolveErr
	}
	if state == nil && record == nil {
		// Keep the historical "unknown session state is retryable" contract.
		// A synthetic idle snapshot here would consume a wake as notification-only.
		return nil, nil
	}
	if record != nil {
		snapshot.AdoptSuspension(record)
	}
	return snapshot, nil
}
