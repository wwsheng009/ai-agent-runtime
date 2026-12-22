package runtimeapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func sessionRoleTestStringPtr(value string) *string {
	return &value
}

func TestBuildSessionAgentAppliesCapturedRoleSnapshot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	snapshot := agentdef.RoleSnapshot{
		Ref: agentdef.RoleRef{Source: string(agentdef.SourceTeamRole), Key: "review-role"},
		Spec: agentdef.RoleSpec{
			SchemaVersion: agentdef.RoleSpecSchemaVersion,
			Name:          "Review role",
			RolePrompt:    "Review the assigned change with evidence.",
			ModelPreference: &agentdef.RoleSpecModelPreference{
				Provider: sessionRoleTestStringPtr("role-provider"),
				Model:    sessionRoleTestStringPtr("role-model"),
			},
			ToolPolicy:  &agentdef.RoleSpecToolPolicy{Allowlist: []string{"view", "grep"}, InheritTeamPolicy: true},
			SkillPolicy: &agentdef.RoleSpecSkillPolicy{Mode: "preferred", Preferred: []string{"review-skill"}},
		},
	}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	workspace := t.TempDir()
	child := chat.NewSession("user")
	child.SetContext(toolbroker.AgentSessionContextAgentType, "review-role")
	child.SetContext(toolbroker.AgentSessionContextRoleSnapshot, string(raw))
	sessionmeta.Set(child.Metadata.Context, sessionmeta.WorkspacePath, workspace)
	sessionCtx := runtimehost.ExtractSessionContext(child)
	require.NotNil(t, sessionCtx.ChildRoleSnapshot)

	sharedRegistry := skill.NewRegistry(nil)
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "review-skill", Description: "review"}))
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "other-skill", Description: "other"}))
	handler := NewHandler(sharedRegistry, nil, nil)
	apiAgent, _ := handler.buildSessionAgentForContext("child-1", sessionCtx, nil, nil)
	require.NotNil(t, apiAgent)
	cfg := apiAgent.GetConfig()
	require.Contains(t, cfg.SystemPrompt, "Review the assigned change with evidence.")
	require.Equal(t, "role-provider", cfg.Provider)
	require.Equal(t, "role-model", cfg.Model)
	policy := apiAgent.GetToolExecutionPolicy()
	require.NotNil(t, policy)
	require.NoError(t, policy.AllowTool("view"))
	require.Error(t, policy.AllowTool("write"))
	narrowed := apiAgent.GetSkillRouter().Registry()
	require.Equal(t, 1, narrowed.Count())
	_, ok := narrowed.Get("review-skill")
	require.True(t, ok)
	_, ok = narrowed.Get("other-skill")
	require.False(t, ok)
	require.Equal(t, 2, sharedRegistry.Count())
}

func TestBuildSessionAgentRolePromptExternalSkipsPromptButAppliesPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	snapshot := agentdef.RoleSnapshot{
		Ref: agentdef.RoleRef{Source: string(agentdef.SourceTeamRole), Key: "review-role"},
		Spec: agentdef.RoleSpec{
			SchemaVersion: agentdef.RoleSpecSchemaVersion,
			Name:          "Review role",
			RolePrompt:    "Review the assigned change with evidence.",
			ModelPreference: &agentdef.RoleSpecModelPreference{
				Provider: sessionRoleTestStringPtr("role-provider"),
				Model:    sessionRoleTestStringPtr("role-model"),
			},
			ToolPolicy:  &agentdef.RoleSpecToolPolicy{Allowlist: []string{"view"}, InheritTeamPolicy: true},
			SkillPolicy: &agentdef.RoleSpecSkillPolicy{Mode: "preferred", Preferred: []string{"review-skill"}},
		},
	}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	child := chat.NewSession("user")
	child.SetContext(toolbroker.AgentSessionContextAgentType, "review-role")
	child.SetContext(toolbroker.AgentSessionContextRoleSnapshot, string(raw))
	child.SetContext(toolbroker.AgentSessionContextRolePromptExternal, true)
	sessionmeta.Set(child.Metadata.Context, sessionmeta.WorkspacePath, t.TempDir())
	sessionCtx := runtimehost.ExtractSessionContext(child)
	require.NotNil(t, sessionCtx.ChildRoleSnapshot)
	require.True(t, sessionCtx.ChildRolePromptExternal)

	sharedRegistry := skill.NewRegistry(nil)
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "review-skill", Description: "review"}))
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "other-skill", Description: "other"}))
	handler := NewHandler(sharedRegistry, nil, nil)
	apiAgent, _ := handler.buildSessionAgentForContext("team-worker-1", sessionCtx, nil, nil)
	require.NotNil(t, apiAgent)
	cfg := apiAgent.GetConfig()
	require.NotContains(t, cfg.SystemPrompt, "Review the assigned change with evidence.")
	require.Equal(t, "role-provider", cfg.Provider)
	require.Equal(t, "role-model", cfg.Model)
	policy := apiAgent.GetToolExecutionPolicy()
	require.NotNil(t, policy)
	require.NoError(t, policy.AllowTool("view"))
	require.Error(t, policy.AllowTool("write"))
	require.Equal(t, 1, apiAgent.GetSkillRouter().Registry().Count())
}
