package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func newAPIExecutionOccupancyFixture(t *testing.T) (*Handler, *chat.SessionManager, *agentcontrol.SQLiteGlobalAgentRegistryStore, *chat.Session) {
	t.Helper()
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(manager.Stop)
	handler.SetSessionManager(manager)
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agents.MaxThreads = 1
	cfg.Agents.ReclaimIdleMs = 0
	handler.SetRuntimeConfig(cfg, "")
	runtimeStore := chat.NewInMemoryRuntimeStore(128)
	handler.sessionRuntimeStore = runtimeStore
	handler.sessionEventStore = runtimeStore
	handler.sessionLeaseStore = runtimeStore
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/agents.db",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	handler.SetAgentControlAgentStore(store)
	root, err := manager.Create(ctx, "occupancy-user")
	require.NoError(t, err)
	return handler, manager, store, root
}

func TestAPISpawnGateReleasesFinalizedIdleExecutionOccupancy(t *testing.T) {
	ctx := context.Background()
	handler, manager, store, root := newAPIExecutionOccupancyFixture(t)
	const childID = "api-held-idle-child"
	child := chat.NewSession(root.UserID)
	child.ID = childID
	child.State = chat.StateActive
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextPath, "/root/"+childID)
	child.SetContext(toolbroker.AgentSessionContextDepth, 1)
	child.SetContext(toolbroker.AgentSessionContextAgentType, "worker")
	require.NoError(t, manager.GetStorage().Save(ctx, child))

	_, err := store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: "root:" + root.ID, RootSessionID: root.ID, SessionID: root.ID,
		AgentPath: "/root", AgentType: agentcontrol.AgentTypeRoot, Status: agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)
	_, err = store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: childID, RootSessionID: root.ID, ParentAgentID: "root:" + root.ID,
		ParentSessionID: root.ID, SessionID: childID, AgentPath: "/root/" + childID, Depth: 1,
		AgentType: agentcontrol.AgentTypeChild, Workflow: agentcontrol.WorkflowSpawnAgent,
		Status: agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)
	require.NoError(t, handler.sessionRuntimeStore.(*chat.InMemoryRuntimeStore).SaveState(ctx, &chat.RuntimeState{
		SessionID: childID, Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseFinalized,
		UpdatedAt: time.Now().UTC(),
	}))

	controller := handler.getAgentSessionController()
	_, err = controller.Spawn(ctx, root.ID, toolbroker.SpawnAgentArgs{ID: "api-fresh-child"})
	require.NoError(t, err, "finalized idle child must not hold the spawn slot")

	oldRecords, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{AgentID: childID})
	require.NoError(t, err)
	require.Len(t, oldRecords, 1)
	require.Equal(t, agentcontrol.AgentStatusActive, oldRecords[0].Status, "logical identity remains open")
	require.True(t, oldRecords[0].ExecutionReleased)
	require.False(t, oldRecords[0].HoldsQuota())

	freshRecords, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{AgentID: "api-fresh-child"})
	require.NoError(t, err)
	require.Len(t, freshRecords, 1)
	require.False(t, freshRecords[0].ExecutionReleased)
	require.True(t, freshRecords[0].HoldsQuota())

	_, err = controller.Spawn(ctx, root.ID, toolbroker.SpawnAgentArgs{ID: "api-over-limit"})
	require.Error(t, err, "the fresh execution still occupies the only slot")
}

func TestAPISpawnGateCountsRunningExecutionOccupancy(t *testing.T) {
	ctx := context.Background()
	handler, manager, store, root := newAPIExecutionOccupancyFixture(t)
	const childID = "api-held-running-child"
	child := chat.NewSession(root.UserID)
	child.ID = childID
	child.State = chat.StateActive
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextPath, "/root/"+childID)
	child.SetContext(toolbroker.AgentSessionContextDepth, 1)
	child.SetContext(toolbroker.AgentSessionContextAgentType, "worker")
	require.NoError(t, manager.GetStorage().Save(ctx, child))
	_, err := store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: childID, RootSessionID: root.ID, ParentAgentID: "root:" + root.ID,
		ParentSessionID: root.ID, SessionID: childID, AgentPath: "/root/" + childID, Depth: 1,
		AgentType: agentcontrol.AgentTypeChild, Workflow: agentcontrol.WorkflowSpawnAgent,
		Status: agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)
	require.NoError(t, handler.sessionRuntimeStore.(*chat.InMemoryRuntimeStore).SaveState(ctx, &chat.RuntimeState{
		SessionID: childID, Status: chat.SessionRunning, TurnPhase: chat.ParentTurnPhaseRunning,
		UpdatedAt: time.Now().UTC(),
	}))

	_, err = handler.getAgentSessionController().Spawn(ctx, root.ID, toolbroker.SpawnAgentArgs{ID: "api-blocked-child"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "max_threads=1 active_children=1")
}
