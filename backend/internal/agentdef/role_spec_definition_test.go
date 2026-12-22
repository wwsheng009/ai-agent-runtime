package agentdef

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRoleSpecRoundTripPreservesAgentDefinitionRuntimeFields(t *testing.T) {
	readOnly := true
	definition := Definition{
		Name:                  "review-role",
		Description:           "Review role",
		Tools:                 []string{"view", "grep"},
		DisallowedTools:       []string{"shell"},
		PermissionMode:        "plan",
		Skills:                []string{"review-skill"},
		Model:                 "review-model",
		Provider:              "review-provider",
		CompletionRequirement: CompletionCompleteTask,
		Sandbox:               "workspace",
		ReadOnly:              &readOnly,
		MaxTurns:              8,
		ReasoningEffort:       "high",
		Body:                  "Review the assigned change.",
		Source:                SourceProject,
	}

	spec, err := RoleSpecFromDefinition(definition)
	require.NoError(t, err)
	require.Equal(t, RoleSpecSchemaVersion, spec.SchemaVersion)
	require.Equal(t, "review-role", spec.Name)
	require.Equal(t, "Review role", spec.Description)
	require.Equal(t, "Review the assigned change.", spec.RolePrompt)
	require.Equal(t, "plan", spec.PermissionMode)
	require.Equal(t, "workspace", spec.Sandbox)
	require.Equal(t, 8, spec.MaxTurns)
	require.Equal(t, "complete_task", spec.CompletionRequirement)
	require.NotNil(t, spec.ReadOnly)
	require.True(t, *spec.ReadOnly)
	require.NotNil(t, spec.ToolPolicy)
	require.Equal(t, []string{"view", "grep"}, spec.ToolPolicy.Allowlist)
	require.Equal(t, []string{"shell"}, spec.ToolPolicy.Denylist)
	require.NotNil(t, spec.SkillPolicy)
	require.Equal(t, "preferred", spec.SkillPolicy.Mode)
	require.Equal(t, []string{"review-skill"}, spec.SkillPolicy.Preferred)
	require.NotNil(t, spec.ModelPreference)
	require.Equal(t, "review-provider", *spec.ModelPreference.Provider)
	require.Equal(t, "review-model", *spec.ModelPreference.Model)
	require.Equal(t, "high", *spec.ModelPreference.ReasoningEffort)

	projected, err := RoleSpecToDefinition("review-role", string(SourceProject), spec)
	require.NoError(t, err)
	binding, err := BuildBinding(projected)
	require.NoError(t, err)
	require.Equal(t, "review-provider", binding.Provider)
	require.Equal(t, "review-model", binding.Model)
	require.Equal(t, "high", binding.ReasoningEffort)
	require.Equal(t, "Review the assigned change.", binding.PromptText)
	require.Equal(t, []string{"view", "grep"}, binding.ToolAllowlist)
	require.Equal(t, []string{"shell"}, binding.ToolDenylist)
	require.Equal(t, []string{"review-skill"}, binding.SkillAllowlist)
	require.Equal(t, 8, binding.MaxTurns)
	require.Equal(t, map[string]interface{}{"mode": "workspace"}, binding.Sandbox)
	require.NotNil(t, binding.ReadOnly)
	require.True(t, *binding.ReadOnly)
	require.Equal(t, SourceProject, binding.Source)
	require.Equal(t, CompletionCompleteTask, binding.CompletionRequirement)
}

func TestRoleSnapshotStoresRoleSpecAndPreservesSourceSafetyChecks(t *testing.T) {
	base := RoleSnapshot{
		Ref: RoleRef{Source: string(SourceProject), Key: "review-role"},
		Spec: RoleSpec{
			SchemaVersion:  RoleSpecSchemaVersion,
			Name:           "Reviewer",
			Description:    "Reviews changes",
			RolePrompt:     "Review safely.",
			PermissionMode: "plan",
			ToolPolicy:     &RoleSpecToolPolicy{Allowlist: []string{"view"}},
		},
		ContentHash: "hash-1",
	}
	raw, err := json.Marshal(base)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"role_spec"`)
	require.NotContains(t, string(raw), `"definition"`)

	var decoded RoleSnapshot
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, "Reviewer", decoded.Spec.Name)
	binding, err := decoded.Binding()
	require.NoError(t, err)
	require.Equal(t, "Review safely.", binding.PromptText)
	require.Equal(t, []string{"view"}, binding.ToolAllowlist)

	profileBypass := decoded
	profileBypass.Ref.Source = string(SourceProfile)
	profileBypass.Spec.PermissionMode = "bypass_permissions"
	_, err = profileBypass.Binding()
	require.Error(t, err)
	require.Contains(t, err.Error(), "bypass_permissions")
}
