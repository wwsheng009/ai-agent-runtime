package toolbroker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type spawnRoleCaptureStub struct {
	AgentSessionController
	captured SpawnAgentArgs
	called   bool
}

func (s *spawnRoleCaptureStub) Spawn(_ context.Context, _ string, args SpawnAgentArgs) (*AgentStatusResult, error) {
	s.captured = args
	s.called = true
	return &AgentStatusResult{ID: "child-1", SessionID: "child-1"}, nil
}

func TestSubagentSpawnExplicitAgentDefinitionCapturesSnapshot(t *testing.T) {
	project := t.TempDir()
	dir := filepath.Join(project, ".agents", "agents")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "review-role.md"), []byte(`---
name: review-role
description: Review role
tools: [view, grep]
model: review-model
reasoningEffort: high
permissionMode: plan
---
Review the assigned change.
`), 0o600))

	stub := &spawnRoleCaptureStub{}
	broker := &Broker{AgentSessions: stub}
	execCtx := toolctx.WithWorkspaceRoot(context.Background(), project)
	_, _, err := broker.ExecuteToolCall(execCtx, "parent", types.ToolCall{
		ID:   "spawn-role-1",
		Name: ToolSubagentSpawn,
		Args: map[string]interface{}{
			"message": "Check the diff.",
			"agent_ref": map[string]interface{}{
				"source": "project",
				"key":    "review-role",
			},
		},
	})
	require.NoError(t, err)
	require.True(t, stub.called)
	require.Equal(t, "review-role", stub.captured.AgentType)
	require.Equal(t, "review-model", stub.captured.Model)
	require.Equal(t, "high", stub.captured.ReasoningEffort)
	require.Equal(t, "plan", stub.captured.PermissionMode)
	require.NotEmpty(t, stub.captured.RoleSnapshotJSON)
	var snapshot agentdef.RoleSnapshot
	require.NoError(t, json.Unmarshal([]byte(stub.captured.RoleSnapshotJSON), &snapshot))
	require.Equal(t, "project", snapshot.Ref.Source)
	require.Equal(t, agentdef.RoleSpecSchemaVersion, snapshot.Spec.SchemaVersion)
	require.Equal(t, "review-role", snapshot.Spec.Name)
	require.Contains(t, snapshot.Spec.RolePrompt, "Review the assigned change.")
	require.NotNil(t, snapshot.Spec.ToolPolicy)
	require.Equal(t, []string{"view", "grep"}, snapshot.Spec.ToolPolicy.Allowlist)
	require.Contains(t, stub.captured.RoleSnapshotJSON, `"role_spec"`)
	require.NotContains(t, stub.captured.RoleSnapshotJSON, `"definition"`)
}

func TestSubagentSpawnExplicitUnknownAgentRefFailsClosed(t *testing.T) {
	stub := &spawnRoleCaptureStub{}
	broker := &Broker{AgentSessions: stub}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "spawn-role-missing",
		Name: ToolSubagentSpawn,
		Args: map[string]interface{}{
			"message": "Check the diff.",
			"agent_ref": map[string]interface{}{
				"source": "project",
				"key":    "missing-role",
			},
		},
	})
	require.Error(t, err)
	require.False(t, stub.called)
}

func TestSubagentSpawnLegacyAgentTypeStillResolvesFileDefinition(t *testing.T) {
	stub := &spawnRoleCaptureStub{}
	broker := &Broker{AgentSessions: stub}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "spawn-legacy-role",
		Name: ToolSubagentSpawn,
		Args: map[string]interface{}{
			"message":    "Explore the repository.",
			"agent_type": "explore",
		},
	})
	require.NoError(t, err)
	require.True(t, stub.called)
	require.NotEmpty(t, stub.captured.RoleSnapshotJSON)
	require.Equal(t, "plan", stub.captured.PermissionMode)
	require.True(t, stub.captured.ReadOnly)
}
