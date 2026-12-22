package chat

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRetirePendingInteractionDoesNotEraseActiveRunOwnership(t *testing.T) {
	run := &sessionRunControl{sessionID: "child", turnID: "child-turn", episodeID: "episode"}
	run.finished = make(chan struct{})
	actor := &SessionActor{
		id:        "child",
		activeRun: run,
		state: &RuntimeState{
			SessionID: "child", Status: SessionRunning,
			CurrentTurnID: "child-turn", CurrentEpisodeID: "episode",
			TurnPhase: ParentTurnPhaseRunning,
		},
	}
	reply := make(chan retirePendingInteractionResult, 1)
	actor.handleRetirePendingInteraction(RetirePendingInteraction{Ctx: context.Background(), Reply: reply})
	require.ErrorIs(t, (<-reply).err, ErrSessionBusy)
	state := actor.State()
	require.Equal(t, SessionRunning, state.Status)
	require.Equal(t, "child-turn", state.CurrentTurnID)
	require.Equal(t, "episode", state.CurrentEpisodeID)
	require.Equal(t, ParentTurnPhaseRunning, state.TurnPhase)
	require.Same(t, run, actor.activeRun)
}

func TestCancelActiveRunForCloseFencesAgainstFinalizingAndPreservesIdentity(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	run := &sessionRunControl{sessionID: "child", turnID: "child-turn", episodeID: "episode", cancelCause: cancel, finished: make(chan struct{})}
	actor := &SessionActor{
		id: "child", activeRun: run,
		state: &RuntimeState{SessionID: "child", Status: SessionRunning, CurrentTurnID: "child-turn", CurrentEpisodeID: "episode", TurnPhase: ParentTurnPhaseRunning},
	}
	done, requested := actor.CancelActiveRunForClose("agent_session_closed")
	require.True(t, requested)
	require.True(t, (<-chan struct{})(run.finished) == done)
	require.Error(t, ctx.Err())
	require.Equal(t, runCancelCauseAgentSessionClose, context.Cause(ctx).Error())
	require.True(t, run.interrupted.Load())
	require.Equal(t, "agent_session_closed", *run.closeReason.Load())
	state := actor.State()
	require.Equal(t, "child-turn", state.CurrentTurnID)
	require.Equal(t, "episode", state.CurrentEpisodeID)
	require.Equal(t, ParentTurnPhaseRunning, state.TurnPhase)

	run.finalizing.Store(true)
	_, requested = actor.CancelActiveRunForClose("agent_session_closed")
	require.False(t, requested, "a finalizing result must not be overwritten by cancellation")
	require.True(t, actor.closeRequested.Load())
}

func TestWaitForSessionRunHonorsContextWithoutClaimingCompletion(t *testing.T) {
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, WaitForSessionRun(ctx, done), context.Canceled)
	select {
	case <-done:
		t.Fatal("wait must not fabricate run completion")
	default:
	}
}
