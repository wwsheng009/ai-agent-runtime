package runtimeapi

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// The durable §6.12 suspension ledger is the source of truth for a parked turn;
// RuntimeState.SuspendedTurnID/TurnPhase are a cache written at run
// finalization. A suspension can land after that cache was finalized (the
// dispatch-before-park race), so admission, /runtime and the UI banner must be
// able to recover the parked view from the ledger on every read. Keeping this
// projection in one place prevents those three consumers from disagreeing.

// latestAPITurnSuspension returns the newest durable parked-turn record for one
// session. The store already orders rows newest parked first; a nil result is a
// clean "not parked" answer, never an error.
func (h *Handler) latestAPITurnSuspension(ctx context.Context, sessionID string) (*subagentbatch.TurnSuspension, error) {
	if h == nil {
		return nil, nil
	}
	store := h.peekSubagentBatchStore()
	if store == nil {
		return nil, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, nil
	}
	records, err := store.ListTurnSuspensions(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if record != nil && strings.TrimSpace(record.TurnID) != "" {
			return record, nil
		}
	}
	return nil, nil
}

// apiParentTurnRecord resolves the parked-turn record that governs one session
// read. A busy runtime state is authoritative (an executing/approval-blocked
// turn must not be reclassified by a late record); otherwise the durable
// suspension wins, even when the state cache still says finalized/idle.
func (h *Handler) apiParentTurnRecord(ctx context.Context, sessionID string, state *chat.RuntimeState) (*subagentbatch.TurnSuspension, error) {
	if h == nil {
		return nil, nil
	}
	if state != nil && apiRuntimeStateBusy(state) {
		return nil, nil
	}
	if state != nil {
		if turnID := strings.TrimSpace(state.SuspendedTurnID); turnID != "" {
			if store := h.peekSubagentBatchStore(); store != nil {
				record, ok, err := store.GetTurnSuspension(ctx, strings.TrimSpace(sessionID), turnID)
				if err != nil {
					return nil, err
				}
				if ok && record != nil {
					return record, nil
				}
			}
		}
	}
	return h.latestAPITurnSuspension(ctx, sessionID)
}

func apiRuntimeStateBusy(state *chat.RuntimeState) bool {
	if state == nil {
		return false
	}
	switch state.Status {
	case chat.SessionRunning, chat.SessionWaitingApproval, chat.SessionWaitingInput, chat.SessionRewinding:
		return true
	default:
		return false
	}
}

func apiParentTurnSnapshotFromState(sessionID string, state *chat.RuntimeState) *supervision.ParentTurnSnapshot {
	snapshot := &supervision.ParentTurnSnapshot{
		SessionID: strings.TrimSpace(sessionID),
		Status:    string(chat.SessionIdle),
		Phase:     supervision.ParentTurnUnknown,
	}
	if state == nil {
		return snapshot
	}
	snapshot.SessionID = firstNonEmptyString(strings.TrimSpace(state.SessionID), snapshot.SessionID)
	snapshot.Status = string(state.Status)
	snapshot.CurrentTurnID = state.CurrentTurnID
	snapshot.CurrentEpisodeID = state.CurrentEpisodeID
	snapshot.SuspendedTurnID = state.SuspendedTurnID
	snapshot.SuspendedEpisodeID = state.SuspendedEpisodeID
	snapshot.FinalizedTurnID = state.FinalizedTurnID
	snapshot.FinalizedEpisodeID = state.FinalizedEpisodeID
	if phase := strings.TrimSpace(string(state.TurnPhase)); phase != "" {
		snapshot.Phase = supervision.ParentTurnState(phase)
		return snapshot
	}
	switch {
	case strings.TrimSpace(state.SuspendedTurnID) != "":
		snapshot.Phase = supervision.ParentTurnParked
	case strings.TrimSpace(state.FinalizedTurnID) != "":
		snapshot.Phase = supervision.ParentTurnFinalized
	case strings.TrimSpace(state.CurrentTurnID) != "":
		snapshot.Phase = supervision.ParentTurnRunning
	}
	return snapshot
}

// projectAPIRuntimeStateParked returns a read-only RuntimeState with the parked
// identity projected from the durable record. It never mutates the cached
// state; callers expose the projection to admission/UI while the workflow
// continues to use the persisted row as the authority.
func projectAPIRuntimeStateParked(sessionID string, state *chat.RuntimeState, record *subagentbatch.TurnSuspension) *chat.RuntimeState {
	if record == nil {
		return state
	}
	snapshot := apiParentTurnSnapshotFromState(sessionID, state)
	if !snapshot.AdoptSuspension(record) {
		return state
	}
	var projected *chat.RuntimeState
	if state != nil {
		projected = state.Clone()
	}
	if projected == nil {
		projected = &chat.RuntimeState{SessionID: firstNonEmptyString(strings.TrimSpace(record.SessionID), strings.TrimSpace(sessionID))}
	}
	if projected.Status != chat.SessionStopped {
		projected.Status = chat.SessionIdle
	}
	projected.CurrentTurnID = snapshot.CurrentTurnID
	projected.CurrentEpisodeID = snapshot.CurrentEpisodeID
	projected.SuspendedTurnID = snapshot.SuspendedTurnID
	projected.SuspendedEpisodeID = snapshot.SuspendedEpisodeID
	projected.TurnPhase = chat.ParentTurnPhaseParked
	projected.CurrentRunMeta = nil
	if projected.UpdatedAt.IsZero() && !record.ParkedAt.IsZero() {
		projected.UpdatedAt = record.ParkedAt
	}
	return projected
}

func (h *Handler) projectAPIRuntimeState(ctx context.Context, sessionID string, state *chat.RuntimeState) (*chat.RuntimeState, *subagentbatch.TurnSuspension, error) {
	record, err := h.apiParentTurnRecord(ctx, sessionID, state)
	if err != nil || record == nil {
		return state, record, err
	}
	return projectAPIRuntimeStateParked(sessionID, state, record), record, nil
}

// reconcileParkedRuntimeCache writes the parked identity back into the actor's
// RuntimeState cache. It is intentionally called from background maintenance
// (the periodic parked-turn sweep), never from an EventBus callback: the actor
// command may wait behind prompt admission.
func (h *Handler) reconcileParkedRuntimeCache(ctx context.Context, record *subagentbatch.TurnSuspension) {
	if h == nil || record == nil {
		return
	}
	sessionID := strings.TrimSpace(record.SessionID)
	turnID := strings.TrimSpace(record.TurnID)
	if sessionID == "" || turnID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if h.sessionManager != nil {
		session, err := h.sessionManager.Get(ctx, sessionID)
		if err != nil || session == nil {
			return
		}
		if session.State == chat.StateClosed || session.State == chat.StateArchived {
			return
		}
	}
	hub := h.getSessionHub()
	if hub == nil {
		return
	}
	actor, err := hub.GetOrCreate(sessionID)
	if err != nil || actor == nil {
		return
	}
	reconcileCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := actor.ReconcileParkedTurn(reconcileCtx, turnID, strings.TrimSpace(record.EpisodeID)); err != nil {
		logger.Debugf("session runtime: reconcile parked state failed for %s/%s: %v", sessionID, turnID, err)
	}
}
