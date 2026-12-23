package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestMailboxClosePrepareFailurePreventsCancellation(t *testing.T) {
	h := newTriggerDrainHarness(t)
	ctx := context.Background()
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &sessionRunControl{
		sessionID: h.session.ID, turnID: "turn-prepare-fail", episodeID: "episode-prepare-fail",
		cancel: cancel, finished: make(chan struct{}),
	}
	h.actor.activeRun = run
	h.actor.state = &RuntimeState{
		SessionID: h.session.ID, Status: SessionRunning,
		CurrentTurnID: run.turnID, CurrentEpisodeID: run.episodeID, TurnPhase: ParentTurnPhaseRunning,
	}
	intentErr := errors.New("durable close intent store unavailable")
	settled := false
	h.actor.directClose = &DirectCloseHooks{
		Prepare: func(context.Context, *Session, string) (bool, error) { return false, intentErr },
		Settle: func(context.Context, *Session, bool, string) error {
			settled = true
			return nil
		},
	}
	mail := toolbroker.BuildAgentSignalMailboxMessage("parent", h.session.ID, toolbroker.AgentMailboxSignalClose, "")
	err := h.actor.consumeMailboxSignal(ctx, mail, toolbroker.AgentMailboxSignalClose)
	require.ErrorIs(t, err, intentErr)
	require.NoError(t, runCtx.Err(), "cancellation must not run before the durable intent is accepted")
	require.False(t, settled)
	require.Zero(t, countEventType(h.events(t), EventAgentSignalConsumed))
	require.Same(t, run, h.actor.activeRun)
	require.Equal(t, SessionRunning, h.actor.State().Status)
}

func TestMailboxClosePersistsBeforeCancelAndSettlesWithEvidence(t *testing.T) {
	h := newTriggerDrainHarness(t)
	ctx := context.Background()
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &sessionRunControl{
		sessionID: h.session.ID, turnID: "turn-close-intent", episodeID: "episode-close-intent",
		cancel: cancel, finished: make(chan struct{}),
	}
	h.actor.activeRun = run
	h.actor.state = &RuntimeState{
		SessionID: h.session.ID, Status: SessionRunning,
		CurrentTurnID: run.turnID, CurrentEpisodeID: run.episodeID, TurnPhase: ParentTurnPhaseRunning,
	}
	var prepared, canceledAfterPrepare, settled, settleCanceled bool
	h.actor.directClose = &DirectCloseHooks{
		Prepare: func(context.Context, *Session, string) (bool, error) {
			prepared = true
			return true, nil
		},
		Settle: func(_ context.Context, _ *Session, canceled bool, _ string) error {
			settled = true
			settleCanceled = canceled
			return nil
		},
	}
	context.AfterFunc(runCtx, func() { canceledAfterPrepare = prepared })
	go func() {
		<-runCtx.Done()
		h.actor.mu.Lock()
		h.actor.state.Status = SessionStopped
		h.actor.state.CurrentTurnID = ""
		h.actor.state.CurrentEpisodeID = ""
		h.actor.state.TurnPhase = ParentTurnPhaseCanceled
		h.actor.state.LastRunTerminalReason = runCancelCauseAgentSessionClose
		h.actor.mu.Unlock()
		run.complete(SubmitResult{})
	}()
	mail := toolbroker.BuildAgentSignalMailboxMessage("parent", h.session.ID, toolbroker.AgentMailboxSignalClose, "")
	done := make(chan error, 1)
	go func() {
		done <- h.actor.consumeMailboxSignal(ctx, mail, toolbroker.AgentMailboxSignalClose)
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("close signal did not settle")
	}
	require.True(t, prepared)
	require.True(t, canceledAfterPrepare, "prepare must be persisted before cancellation")
	require.True(t, settled)
	require.True(t, settleCanceled, "fresh cancellation is evidence for the canceled fallback")
	require.Equal(t, 1, countEventType(h.events(t), EventAgentSignalConsumed))
}
