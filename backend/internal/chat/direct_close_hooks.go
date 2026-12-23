package chat

import "context"

// DirectCloseHooks lets the receiving actor persist and settle a durable close
// intent for a required direct child execution. The recipient runtime owns the
// cancellation, so Prepare must run before CancelActiveRunForClose and Settle
// runs after the execution/session close path is durable. A nil hook preserves
// legacy behavior for non-required sessions and tests.
type DirectCloseHooks struct {
	// Prepare returns true when the session belongs to a required direct task
	// and a durable intent exists (or was just created). An error fails the
	// close instruction before any cancellation.
	Prepare func(ctx context.Context, session *Session, reason string) (bool, error)
	// Settle confirms cancellation evidence, reconciles the verified terminal,
	// and completes the durable intent. It runs before the signal is recorded as
	// consumed so transient failures retry in the recipient loop.
	Settle func(ctx context.Context, session *Session, canceled bool, reason string) error
}

func (a *SessionActor) prepareDirectClose(ctx context.Context, session *Session, reason string) (bool, error) {
	if a == nil || a.directClose == nil || a.directClose.Prepare == nil || session == nil {
		return false, nil
	}
	return a.directClose.Prepare(ctx, session, reason)
}

func (a *SessionActor) settleDirectClose(ctx context.Context, session *Session, prepared bool, canceled bool, reason string) error {
	if !prepared || a == nil || a.directClose == nil || a.directClose.Settle == nil || session == nil {
		return nil
	}
	return a.directClose.Settle(ctx, session, canceled, reason)
}

// closeCancellationEvidence reports whether this close actually stopped the
// run (requested=true) or a previous half-completed close left the canonical
// canceled marker. A natural finalization or idle state alone is not evidence.
func (a *SessionActor) closeCancellationEvidence(requested bool) bool {
	if requested {
		return true
	}
	state := a.State()
	return state != nil && state.CurrentTurnID == "" &&
		state.TurnPhase == ParentTurnPhaseCanceled &&
		state.LastRunTerminalReason == runCancelCauseAgentSessionClose
}
