package commands

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
)

func localRoleTestStringPtr(value string) *string {
	return &value
}

func TestApplyLocalRoleSnapshotAppliesPromptModelAndNarrowingPolicy(t *testing.T) {
	snapshot := &agentdef.RoleSnapshot{
		Ref: agentdef.RoleRef{Source: string(agentdef.SourceTeamRole), Key: "review-role"},
		Spec: agentdef.RoleSpec{
			SchemaVersion: agentdef.RoleSpecSchemaVersion,
			Name:          "Review role",
			RolePrompt:    "Review the assigned change.",
			ModelPreference: &agentdef.RoleSpecModelPreference{
				Provider: localRoleTestStringPtr("role-provider"),
				Model:    localRoleTestStringPtr("role-model"),
			},
			ToolPolicy:  &agentdef.RoleSpecToolPolicy{Allowlist: []string{"view", "grep"}, InheritTeamPolicy: true},
			SkillPolicy: &agentdef.RoleSpecSkillPolicy{Mode: "preferred", Preferred: []string{"review-skill"}},
		},
	}
	apiAgent := agent.NewAgent(&agent.Config{
		Name: "child", SystemPrompt: "Runtime safety instructions.",
	}, nil)
	sharedRegistry := skill.NewRegistry(nil)
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "review-skill", Description: "review"}))
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "other-skill", Description: "other"}))
	apiAgent.SetSkillRegistry(sharedRegistry)
	ctx := runtimehost.SessionContext{
		ChildAgentType:    "review-role",
		ChildRoleSnapshot: snapshot,
	}
	applyLocalRoleSnapshot(apiAgent, ctx, t.TempDir(), t.TempDir())
	cfg := apiAgent.GetConfig()
	require.Contains(t, cfg.SystemPrompt, "Runtime safety instructions.")
	require.Contains(t, cfg.SystemPrompt, "Review the assigned change.")
	head, _ := cfg.Options[agent.ChildPromptHeadOption].(string)
	require.Contains(t, head, "Review the assigned change.")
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

func TestApplyLocalRoleSnapshotExternalPromptSkipsPromptButAppliesPolicy(t *testing.T) {
	snapshot := &agentdef.RoleSnapshot{
		Ref: agentdef.RoleRef{Source: string(agentdef.SourceTeamRole), Key: "review-role"},
		Spec: agentdef.RoleSpec{
			SchemaVersion: agentdef.RoleSpecSchemaVersion,
			Name:          "Review role",
			RolePrompt:    "Review the assigned change.",
			ModelPreference: &agentdef.RoleSpecModelPreference{
				Provider: localRoleTestStringPtr("role-provider"),
				Model:    localRoleTestStringPtr("role-model"),
			},
			ToolPolicy:  &agentdef.RoleSpecToolPolicy{Allowlist: []string{"view"}, InheritTeamPolicy: true},
			SkillPolicy: &agentdef.RoleSpecSkillPolicy{Mode: "preferred", Preferred: []string{"review-skill"}},
		},
	}
	apiAgent := agent.NewAgent(&agent.Config{
		Name: "team-worker", SystemPrompt: "Runtime safety instructions.",
	}, nil)
	sharedRegistry := skill.NewRegistry(nil)
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "review-skill", Description: "review"}))
	require.NoError(t, sharedRegistry.Register(&skill.Skill{Name: "other-skill", Description: "other"}))
	apiAgent.SetSkillRegistry(sharedRegistry)

	ctx := runtimehost.SessionContext{
		ChildAgentType:          "review-role",
		ChildRoleSnapshot:       snapshot,
		ChildRolePromptExternal: true,
	}
	applyLocalRoleSnapshot(apiAgent, ctx, t.TempDir(), t.TempDir())

	cfg := apiAgent.GetConfig()
	require.Equal(t, "Runtime safety instructions.", cfg.SystemPrompt)
	require.NotContains(t, cfg.SystemPrompt, "Review the assigned change.")
	require.Equal(t, "role-provider", cfg.Provider)
	require.Equal(t, "role-model", cfg.Model)
	policy := apiAgent.GetToolExecutionPolicy()
	require.NotNil(t, policy)
	require.NoError(t, policy.AllowTool("view"))
	require.Error(t, policy.AllowTool("write"))
	require.Equal(t, 1, apiAgent.GetSkillRouter().Registry().Count())
}
