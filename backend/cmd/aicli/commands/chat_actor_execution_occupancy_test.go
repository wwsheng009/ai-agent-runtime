package commands

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// TestLocalSpawnGateIgnoresFinishedIdleIdentity pins the live-incident gap:
// an open child session whose turn finalized (status=idle) must keep its
// logical identity but release the execution slot so maxThreads cannot stay
// wedged forever behind reusable idle children.
func TestLocalSpawnGateIgnoresFinishedIdleIdentity(t *testing.T) {
	host, rootSession, agentStore := newLocalQuotaHarness(t, 1, 0)
	const childID = "held-child-session"
	require.NoError(t, host.RuntimeStore.SaveState(context.Background(), &runtimechat.RuntimeState{
		SessionID: childID,
		Status:    runtimechat.SessionIdle,
		TurnPhase: runtimechat.ParentTurnPhaseFinalized,
		UpdatedAt: time.Now().UTC(),
	}))

	_, err := host.ActorRegistry.Spawn(context.Background(), rootSession.ID, toolbroker.SpawnAgentArgs{ID: "fresh-child"})
	require.NoError(t, err, "finalized idle child must not hold a spawn slot")

	oldRecord := localAgentReclaimChildRow(t, agentStore, rootSession.ID, "/root/held-child")
	require.Equal(t, agentcontrol.AgentStatusActive, oldRecord.Status, "logical identity must stay open")
	require.False(t, oldRecord.Closed())
	require.True(t, oldRecord.ExecutionReleased)
	require.False(t, oldRecord.HoldsQuota())

	fresh := localAgentReclaimChildRow(t, agentStore, rootSession.ID, "/root/fresh-child")
	require.False(t, fresh.ExecutionReleased)
	require.True(t, fresh.HoldsQuota())

	_, err = host.ActorRegistry.Spawn(context.Background(), rootSession.ID, toolbroker.SpawnAgentArgs{ID: "over-limit-child"})
	require.Error(t, err, "the fresh execution still owns the only slot")
	require.Contains(t, err.Error(), "active_children=1")
	require.NotContains(t, err.Error(), "held-child-session", "released idle identity is not a quota occupant")
}

func TestLocalReconcileIdleReclaimStillClosesReleasedIdentity(t *testing.T) {
	host, rootSession, agentStore := newLocalQuotaHarness(t, 1, 1)
	const childID = "held-child-session"
	require.NoError(t, host.RuntimeStore.SaveState(context.Background(), &runtimechat.RuntimeState{
		SessionID: childID,
		Status:    runtimechat.SessionIdle,
		TurnPhase: runtimechat.ParentTurnPhaseFinalized,
		UpdatedAt: time.Now().UTC(),
	}))
	require.NoError(t, host.ActorRegistry.materializeLocalAgentRegistry(context.Background()))
	released := localAgentReclaimChildRow(t, agentStore, rootSession.ID, "/root/held-child")
	require.True(t, released.ExecutionReleased)

	outcome, err := host.ActorRegistry.reclaimLocalAgentRegistryQuota(
		context.Background(),
		localAgentReclaimRoster(t, agentStore, rootSession.ID),
		true,
		time.Now().UTC().Add(2*time.Second),
	)
	require.NoError(t, err)
	require.Equal(t, 1, outcome.Reclaimed())
	require.Equal(t, []string{agentcontrol.ReclaimReasonIdleTimeout}, outcome.Reasons)
	closed := localAgentReclaimChildRow(t, agentStore, rootSession.ID, "/root/held-child")
	require.True(t, closed.Closed())
}

func TestLocalSpawnGateStillCountsRunningExecution(t *testing.T) {
	host, rootSession, _ := newLocalQuotaHarness(t, 1, 0)
	const childID = "held-child-session"
	require.NoError(t, host.RuntimeStore.SaveState(context.Background(), &runtimechat.RuntimeState{
		SessionID: childID,
		Status:    runtimechat.SessionRunning,
		TurnPhase: runtimechat.ParentTurnPhaseRunning,
		UpdatedAt: time.Now().UTC(),
	}))

	_, err := host.ActorRegistry.Spawn(context.Background(), rootSession.ID, toolbroker.SpawnAgentArgs{ID: "blocked-by-running"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "max_threads=1 active_children=1")
}
