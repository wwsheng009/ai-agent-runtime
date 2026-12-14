package chat

import (
	"context"
	"strings"
	"time"

	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// markTurnFinalizing records the durable FINALIZING phase before the sequence
// gate runs. It is not a terminal transition: parked/finalized/canceled phases
// are left untouched, and the caller still applies the final phase after the
// gate. Keeping this as a separate state write makes "request finished but the
// logical turn is still finalizing" observable to hosts and debug surfaces.
func (a *SessionActor) markTurnFinalizing(ctx context.Context, turnID string) bool {
	turnID = strings.TrimSpace(turnID)
	if a == nil || turnID == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	applied := false
	run, _ := sessionRunControlFromContext(ctx)
	_ = a.updateStateConvergent(ctx, func(state *RuntimeState) error {
		if state.CurrentTurnID != turnID || (run != nil && (run.abandoned.Load() || state.CurrentEpisodeID != run.episodeID)) {
			return nil
		}
		switch state.TurnPhase {
		case ParentTurnPhaseFinalized, ParentTurnPhaseCanceled, ParentTurnPhaseAttention:
			return nil
		}
		state.TurnPhase = ParentTurnPhaseFinalizing
		state.UpdatedAt = time.Now().UTC()
		applied = true
		return nil
	})
	return applied
}

// A failed terminal SaveState must not leave an active local run or a
// successful terminal marker. Only the original owner may demote its run.
func (a *SessionActor) retainFailedFinalization(run *sessionRunControl, historyFailure string) {
	a.statePersistMu.Lock()
	defer a.statePersistMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.state
	if s == nil || a.activeRun != run || run.abandoned.Load() || s.SessionID != a.id ||
		s.CurrentTurnID != run.turnID || s.CurrentEpisodeID != run.episodeID ||
		(s.TurnPhase != ParentTurnPhaseFinalizing && s.TurnPhase != ParentTurnPhaseRunning) {
		return
	}
	s.Status, s.TurnPhase = SessionStopped, ParentTurnPhaseFinalizing
	s.CurrentRunMeta = nil
	s.LastRunTerminalReason = "terminal_state_unavailable"
	if historyFailure != "" {
		s.TurnPhase, s.LastRunTerminalReason = ParentTurnPhaseAttention, historyFailure
	}
	s.UpdatedAt = time.Now().UTC()
}

// annotateLogicalTurnPayload makes "request finished" distinguishable from
// "logical parent turn finalized" on the client-visible terminal events.
// assistant_message/session_end are also published for a parked run, so clients
// must not infer that the logical turn is complete from those events alone.
func annotateLogicalTurnPayload(payload map[string]interface{}, episodeID string, phase ParentTurnPhase) {
	if payload == nil {
		return
	}
	if episodeID = strings.TrimSpace(episodeID); episodeID != "" {
		payload["episode_id"] = episodeID
	}
	payload["turn_phase"] = string(phase)
	payload["final"] = phase == ParentTurnPhaseFinalized || phase == ParentTurnPhaseCanceled
}

// continuationKind classifies a run's entry point without changing the legacy
// "resume" flag semantics (which means an explicit user/session resume).
func continuationKind(prompt string, resume bool) string {
	switch {
	case resume:
		return "user_resume"
	case runtimetypes.IsControlPlanePromptText(prompt):
		return "supervision_wake"
	default:
		return "user"
	}
}
