package runtimeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
)

func TestSupervisionMetricsExposeEffectiveQuotaAndOccupancy(t *testing.T) {
	ctx := context.Background()
	handler, _ := newAPISupervisionToolTestHandler(t, "api-agent-quota")
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agents.MaxThreads = 4
	cfg.Agents.ReclaimIdleMs = 250
	handler.SetRuntimeConfig(cfg, "")
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/agents.db",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	handler.SetAgentControlAgentStore(store)

	const rootID = "quota-metrics-root"
	_, err = store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: "root:" + rootID, RootSessionID: rootID, SessionID: rootID,
		AgentPath: "/root", AgentType: agentcontrol.AgentTypeRoot, Status: agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)
	for _, child := range []agentcontrol.AgentRecord{
		{AgentID: "quota-child-running", RootSessionID: rootID, SessionID: "quota-child-running", AgentPath: "/root/running", Depth: 1, AgentType: agentcontrol.AgentTypeChild, Status: agentcontrol.AgentStatusActive},
		{AgentID: "quota-child-idle", RootSessionID: rootID, SessionID: "quota-child-idle", AgentPath: "/root/idle", Depth: 1, AgentType: agentcontrol.AgentTypeChild, Status: agentcontrol.AgentStatusActive},
	} {
		_, err = store.UpsertAgentControlAgent(ctx, child)
		require.NoError(t, err)
	}
	_, err = store.SetAgentControlAgentExecutionReleased(ctx, "quota-child-idle", true)
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/supervision/metrics?root_session_id="+rootID, nil)
	handler.GetSupervisionMetrics(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var payload struct {
		AgentQuota struct {
			MaxThreads          int    `json:"max_threads"`
			MaxThreadsMode      string `json:"max_threads_mode"`
			MaxThreadsUnlimited bool   `json:"max_threads_unlimited"`
			ReclaimIdleMs       int    `json:"reclaim_idle_ms"`
			OccupancyAvailable  bool   `json:"occupancy_available"`
			ExecutionOccupants  int    `json:"execution_occupants"`
			ActiveIdentities    int    `json:"active_identities"`
			ExecutionReleased   int    `json:"execution_released"`
		} `json:"agent_quota"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	require.Equal(t, 4, payload.AgentQuota.MaxThreads)
	require.Equal(t, "configured", payload.AgentQuota.MaxThreadsMode)
	require.False(t, payload.AgentQuota.MaxThreadsUnlimited)
	require.Equal(t, 250, payload.AgentQuota.ReclaimIdleMs)
	require.True(t, payload.AgentQuota.OccupancyAvailable)
	require.Equal(t, 1, payload.AgentQuota.ExecutionOccupants)
	require.Equal(t, 2, payload.AgentQuota.ActiveIdentities)
	require.Equal(t, 1, payload.AgentQuota.ExecutionReleased)
}
