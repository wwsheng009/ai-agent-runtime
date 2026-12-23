package agentcontrol

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func occupancyTestRoot() AgentRecord {
	return AgentRecord{
		AgentID:       "root:occupancy-root",
		RootSessionID: "occupancy-root",
		SessionID:     "occupancy-root",
		AgentPath:     "/root",
		AgentType:     AgentTypeRoot,
		Status:        AgentStatusActive,
	}
}

func occupancyTestChild(id string) AgentRecord {
	return AgentRecord{
		AgentID:         "child-" + id,
		RootSessionID:   "occupancy-root",
		ParentAgentID:   "root:occupancy-root",
		ParentSessionID: "occupancy-root",
		SessionID:       "session-" + id,
		AgentPath:       "/root/" + id,
		Depth:           1,
		AgentType:       AgentTypeChild,
		Workflow:        WorkflowSpawnAgent,
		Status:          AgentStatusActive,
	}
}

func TestExecutionOccupancySeparatesQuotaFromLogicalLifecycle(t *testing.T) {
	ctx := context.Background()
	store := newTestGlobalAgentRegistryStore(t)
	root := occupancyTestRoot()
	_, err := store.ReserveAgentControlAgentSpawn(ctx, root, occupancyTestChild("one"), 1)
	require.NoError(t, err)

	_, err = store.ReserveAgentControlAgentSpawn(ctx, root, occupancyTestChild("two"), 1)
	require.Error(t, err, "an occupied slot must block the second reservation")

	changed, err := store.SetAgentControlAgentExecutionReleased(ctx, "child-one", true)
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = store.SetAgentControlAgentExecutionReleased(ctx, "child-one", true)
	require.NoError(t, err)
	require.False(t, changed, "releasing an already released slot is idempotent")

	records, err := store.ListAgentControlAgents(ctx, AgentFilter{RootSessionID: "occupancy-root"})
	require.NoError(t, err)
	require.Len(t, records, 2)
	child := records[1]
	require.Equal(t, AgentStatusActive, child.Status, "logical identity remains open for routing/follow-up")
	require.Nil(t, child.ClosedAt)
	require.True(t, child.ExecutionReleased)
	require.False(t, child.HoldsQuota())
	require.Empty(t, QuotaChildren(records))
	require.Len(t, ActiveChildren(records), 1)
	require.Len(t, QuotaRoots(records), 1, "idle open identities still participate in lifecycle reconciliation")

	_, err = store.ReserveAgentControlAgentSpawn(ctx, root, occupancyTestChild("two"), 1)
	require.NoError(t, err, "released idle child must not block a new execution")
	_, err = store.ReserveAgentControlAgentSpawn(ctx, root, occupancyTestChild("three"), 1)
	require.Error(t, err, "the newly reserved execution must occupy the slot")

	// Releasing a closed row is a no-op.
	_, err = store.CloseAgentControlAgentSubtree(ctx, "occupancy-root", "/root/two", time.Now().UTC())
	require.NoError(t, err)
	changed, err = store.SetAgentControlAgentExecutionReleased(ctx, "child-two", false)
	require.NoError(t, err)
	require.False(t, changed)
}

func TestReserveExecutionSlotReacquiresReleasedIdentity(t *testing.T) {
	ctx := context.Background()
	store := newTestGlobalAgentRegistryStore(t)
	root := occupancyTestRoot()
	child := occupancyTestChild("reused")
	_, err := store.ReserveAgentControlAgentSpawn(ctx, root, child, 1)
	require.NoError(t, err)
	_, err = store.SetAgentControlAgentExecutionReleased(ctx, child.AgentID, true)
	require.NoError(t, err)

	// Re-projection/upsert preserves the execution-occupancy bit; only a spawn
	// reservation or host observation changes it.
	_, err = store.UpsertAgentControlAgent(ctx, child)
	require.NoError(t, err)
	records, err := store.ListAgentControlAgents(ctx, AgentFilter{AgentID: child.AgentID})
	require.NoError(t, err)
	require.True(t, records[0].ExecutionReleased)

	_, err = store.ReserveAgentControlAgentSpawn(ctx, root, child, 1)
	require.NoError(t, err)
	records, err = store.ListAgentControlAgents(ctx, AgentFilter{AgentID: child.AgentID})
	require.NoError(t, err)
	require.False(t, records[0].ExecutionReleased)
	require.True(t, records[0].HoldsQuota())
}

func TestThreadOccupantsSortsIdleTiesByAgentPath(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	observations := []ReclaimObservation{
		{AgentPath: "/root/b", Status: AgentStatusActive, SessionIdleSince: now.Add(-time.Minute)},
		{AgentPath: "/root/a", Status: AgentStatusActive, SessionIdleSince: now.Add(-time.Minute)},
	}
	occupants := ThreadOccupants(observations, now)
	require.Equal(t, "/root/a", occupants[0].AgentPath)
	require.Equal(t, "/root/b", occupants[1].AgentPath)
}
