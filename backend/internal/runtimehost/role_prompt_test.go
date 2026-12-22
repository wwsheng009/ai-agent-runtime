package runtimehost

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestRoleSnapshotRoundTripAndPromptMerge(t *testing.T) {
	snapshot := agentdef.RoleSnapshot{
		Ref: agentdef.RoleRef{Source: string(agentdef.SourceTeamRole), Key: "review-role"},
		Spec: agentdef.RoleSpec{
			SchemaVersion: agentdef.RoleSpecSchemaVersion,
			Name:          "Review role",
			RolePrompt:    "Review the assigned change with evidence.",
		},
		ContentHash: "hash-1",
	}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	session := chat.NewSession("user-a")
	session.SetContext(toolbroker.AgentSessionContextRoleSnapshot, string(raw))
	ctx := ExtractSessionContext(session)
	require.NotNil(t, ctx.ChildRoleSnapshot)
	require.Equal(t, "review-role", ctx.ChildRoleSnapshot.Ref.Key)
	require.Contains(t, RolePromptForSnapshot(ctx.ChildRoleSnapshot), "Review the assigned change")

	messages := []types.Message{*types.NewSystemMessage("Runtime safety instructions.")}
	merged := MergeRolePromptIntoMessages(messages, RolePromptForSnapshot(ctx.ChildRoleSnapshot))
	require.Len(t, merged, 1)
	require.Contains(t, merged[0].Content, "Runtime safety instructions.")
	require.Contains(t, merged[0].Content, "Review the assigned change")
	// Repeated composition must not duplicate the role prompt.
	again := MergeRolePromptIntoMessages(merged, RolePromptForSnapshot(ctx.ChildRoleSnapshot))
	require.Equal(t, merged[0].Content, again[0].Content)
}

func TestExtractSessionContextIgnoresDefinitionShapedRoleSnapshot(t *testing.T) {
	session := chat.NewSession("user-a")
	session.SetContext(toolbroker.AgentSessionContextRoleSnapshot,
		`{"ref":{"source":"team_role","key":"review-role"},"definition":{"name":"review-role","body":"old"},"content_hash":"hash-1"}`)
	ctx := ExtractSessionContext(session)
	require.Nil(t, ctx.ChildRoleSnapshot)
}

func TestApplyChildAgentdefSkillPolicyNarrowsAgentSkillSurface(t *testing.T) {
	shared := skill.NewRegistry(nil)
	require.NoError(t, shared.Register(&skill.Skill{
		Name:        "alpha-skill",
		Description: "alpha",
		Triggers:    []skill.Trigger{{Type: "keyword", Values: []string{"alpha-trigger"}, Weight: 1}},
	}))
	require.NoError(t, shared.Register(&skill.Skill{
		Name:        "beta-skill",
		Description: "beta",
		Triggers:    []skill.Trigger{{Type: "keyword", Values: []string{"beta-trigger"}, Weight: 1}},
	}))

	apiAgent := agent.NewAgent(&agent.Config{Name: "child"}, nil)
	apiAgent.SetSkillRegistry(shared)

	require.False(t, ApplyChildAgentdefSkillPolicy(apiAgent, &agentdef.Binding{}))
	require.Equal(t, 2, apiAgent.GetSkillRouter().Registry().Count())

	require.True(t, ApplyChildAgentdefSkillPolicy(apiAgent, &agentdef.Binding{
		SkillAllowlist: []string{" ALPHA-SKILL "},
	}))
	narrowed := apiAgent.GetSkillRouter().Registry()
	require.Equal(t, 1, narrowed.Count())
	_, ok := narrowed.Get("alpha-skill")
	require.True(t, ok)
	_, ok = narrowed.Get("beta-skill")
	require.False(t, ok)
	routes := apiAgent.GetSkillRouter().Route(context.Background(), "beta-trigger")
	require.Empty(t, routes)

	// The shared source registry is copied, not mutated.
	require.Equal(t, 2, shared.Count())
}

func TestApplyChildAgentdefSkillPolicyNoAllowlistKeepsInheritedSurface(t *testing.T) {
	shared := skill.NewRegistry(nil)
	require.NoError(t, shared.Register(&skill.Skill{Name: "alpha-skill", Description: "alpha"}))
	apiAgent := agent.NewAgent(&agent.Config{Name: "child"}, nil)
	apiAgent.SetSkillRegistry(shared)

	require.False(t, ApplyChildAgentdefSkillPolicy(apiAgent, &agentdef.Binding{}))
	require.False(t, ApplyChildAgentdefSkillPolicy(apiAgent, &agentdef.Binding{SkillAllowlist: []string{" "}}))
	require.Same(t, shared, apiAgent.GetSkillRouter().Registry())
	require.Equal(t, 1, apiAgent.GetSkillRouter().Registry().Count())

	require.False(t, ApplyChildAgentdefSkillPolicy(nil, &agentdef.Binding{SkillAllowlist: []string{"alpha-skill"}}))
}
