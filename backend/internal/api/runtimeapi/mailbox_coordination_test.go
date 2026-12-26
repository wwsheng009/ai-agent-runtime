package runtimeapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

func TestAPIRequiredTaskParkedChild(t *testing.T) {
	ctx := t.Context()
	store := agentmailbox.NewMemoryStore()
	host, states := newAPIRequiredWatchdogFixture(t, store)
	key := registerAPIRequiredWatch(t, store, 1)
	_, err := store.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{ParentSessionID: key.TaskID, OriginTurnID: "nested", TaskID: "grandchild"})
	require.NoError(t, err)
	require.NoError(t, states.SaveState(ctx, &chat.RuntimeState{
		SessionID: key.TaskID, Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseWaiting,
		CurrentTurnID: "nested", CurrentEpisodeID: "episode",
	}))
	_, err = states.AcquireLease(ctx, chat.LeaseRequest{SessionID: key.TaskID, OwnerID: "live", TTL: time.Minute, Now: time.Now().UTC()})
	require.NoError(t, err)
	installAPIRequiredWatchActor(t, host)
	require.NoError(t, host.getSessionHub().WakeMailbox(key.TaskID))
	primeAPIRequiredWatch(t, store, key, 2)
	result, err := host.reconcilePendingRequiredTasks(ctx)
	require.NoError(t, err)
	liveness, reason, err := host.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: key.TaskID})
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Equal(t, agentmailbox.RequiredTaskLivenessAlive, liveness)
	require.Zero(t, result.Attention)
	require.True(t, goalDriverStateHasPendingWork(&chat.RuntimeState{Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseWaiting}))
	require.True(t, goalDriverStateHasPendingWork(&chat.RuntimeState{Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseAttention}))
	require.False(t, goalDriverStateHasPendingWork(&chat.RuntimeState{Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseFinalized}))

	require.NoError(t, states.SaveState(ctx, &chat.RuntimeState{
		SessionID: key.TaskID, Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseWaiting,
		CurrentTurnID: "no-downstream", CurrentEpisodeID: "episode",
	}))
	liveness, _, err = host.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: key.TaskID})
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessIdle, liveness)
}
