package runtimeapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

func TestAuditAPIParkedChild(t *testing.T) {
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
	t.Logf("child has a live lease and a pending grandchild, probe=%v reason=%q result=%+v", liveness, reason, result)
	if result.Attention > 0 {
		t.Logf("attention class=%s", apiRequiredWatchAttention(t, ctx, store).ErrorClass)
	}
	require.Equal(t, agentmailbox.RequiredTaskLivenessAlive, liveness)
	require.Zero(t, result.Attention)
}
