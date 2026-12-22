package runtimeapi

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/planmode"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestPrepareSessionAgentForRunRefreshesRootsPromptAndPlanMode(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(nil, nil, nil)
	session := chat.NewSession("run-prepare-user")
	allowedRoot := filepath.Join(t.TempDir(), "allowed")
	session.SetContext(chat.AllowedRootsContextKey, []string{allowedRoot})
	session.SetContext(sessionmeta.PermissionMode, string(runtimepolicy.ModeDefault))
	planmode.Save(session, planmode.Enter(string(runtimepolicy.ModeDefault), "plan.md"))

	apiAgent := agent.NewAgent(&agent.Config{
		Name:         "run-prepare",
		Model:        "test-model",
		SystemPrompt: "composed-head",
		Options:      map[string]interface{}{"stale": true},
	}, nil)

	require.NoError(t, handler.prepareSessionAgentForRun(ctx, apiAgent, nil, true, session))
	require.Equal(t, "composed-head", sessionmeta.String(session.Metadata.Context, sessionmeta.SystemPromptFrozen))
	require.Equal(t, []string{filepath.Clean(allowedRoot)}, apiAgent.GetConfig().Options["allowed_roots"])
	require.NotNil(t, apiAgent.GetPermissionEngine())
	require.Equal(t, runtimepolicy.ModePlan, apiAgent.GetPermissionEngine().Mode)

	// A later run reuses the anchor instead of accepting a rebuilt prompt.
	apiAgent.GetConfig().SystemPrompt = "rewritten-head"
	session.SetContext(sessionmeta.SystemPromptFrozen, "anchored-head")
	require.NoError(t, handler.prepareSessionAgentForRun(ctx, apiAgent, nil, true, session))
	require.Equal(t, "anchored-head", apiAgent.GetConfig().SystemPrompt)
}

func TestPrepareSessionAgentForRunDoesNotWidenRoleToolAllowlist(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "role-tool-policy.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(nil, nil, nil)
	session := chat.NewSession("role-worker-user")
	session.SetContext(toolbroker.AgentSessionContextAgentType, "goal-live-verifier")
	session.SetContext(toolbroker.AgentSessionContextRolePromptExternal, true)

	apiAgent := agent.NewAgent(&agent.Config{
		Name:  "role-worker",
		Model: "test-model",
	}, nil)
	apiAgent.SetToolExecutionPolicy(agent.NewToolExecutionPolicy([]string{"team_task_report"}, false))
	apiAgent.SetToolBroker(&toolbroker.Broker{TeamStore: store})

	require.NoError(t, handler.prepareSessionAgentForRunPolicy(ctx, apiAgent, nil, false, session, true))
	policy := apiAgent.GetToolExecutionPolicy()
	require.NotNil(t, policy)
	require.True(t, policy.AllowedTools["team_task_report"])
	require.False(t, policy.AllowedTools[toolbroker.ToolTeamRunCreate],
		"role-scoped tool policy must not be widened by the base-session sync")
	require.False(t, policy.AllowedTools[toolbroker.ToolTeamRunPlanPropose])
}
