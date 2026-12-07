package runtimeapi

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestRuntimeConfigAgentControlStorePathOpensUnifiedRegistryService(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.AgentControl.StorePath = filepath.Join(t.TempDir(), "agent-control.sqlite")
	handler.SetRuntimeConfig(cfg, "")
	t.Cleanup(func() {
		if handler.agentControlRegistryService != nil {
			_ = handler.agentControlRegistryService.Close()
		}
	})

	mailboxStore := handler.getAgentControlMailboxStore()
	agentStore := handler.getAgentControlAgentStore()
	require.NotNil(t, mailboxStore)
	require.NotNil(t, agentStore)
	require.NotNil(t, handler.agentControlRegistryService)

	_, err := mailboxStore.AppendPrimaryGlobalMailboxRecord(ctx, agentcontrol.MailboxRecord{
		Workflow:  agentcontrol.WorkflowSpawnAgent,
		Scope:     agentcontrol.MailboxScopeSession,
		SessionID: "root-session",
		MessageID: "message-1",
		FromAgent: "child",
		ToAgent:   "parent",
		Kind:      "agent_message",
		Body:      "hello",
		CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	_, err = agentStore.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID:       "agent-1",
		RootSessionID: "root-session",
		SessionID:     "root-session",
		AgentPath:     "/root",
		AgentType:     agentcontrol.AgentTypeRoot,
		Status:        agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)

	mailboxRows, err := mailboxStore.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{SessionID: "root-session"})
	require.NoError(t, err)
	require.Len(t, mailboxRows, 1)
	agentRows, err := agentStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{RootSessionID: "root-session", IncludeClosed: true})
	require.NoError(t, err)
	require.Len(t, agentRows, 1)
}

func newTeamAgentRegistryTestHandler(t *testing.T) (*Handler, *team.SQLiteStore, *agentcontrol.SQLiteGlobalAgentRegistryStore) {
	t.Helper()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = teamStore.Close() })
	registry, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "agents.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })
	handler.SetTeamStore(teamStore)
	handler.SetAgentControlAgentStore(registry)
	return handler, teamStore, registry
}
