package agentdef

import (
	"fmt"
	"strings"
)

// RoleSpecFromDefinition copies a portable Agent Definition into the shared
// RoleSpec value object. It is an import/copy operation: the resulting role no
// longer references the source definition, and both subagent_spawn.agent_ref
// and Team preset import freeze the same schema.
func RoleSpecFromDefinition(def Definition) (RoleSpec, error) {
	normalized := def
	normalized.Normalize()
	if err := Validate(&normalized); err != nil {
		return RoleSpec{}, fmt.Errorf("import Agent Definition %q: %w", normalized.Name, err)
	}
	role := RoleSpec{
		SchemaVersion:         RoleSpecSchemaVersion,
		Name:                  strings.TrimSpace(normalized.Name),
		Description:           strings.TrimSpace(normalized.Description),
		RolePrompt:            strings.TrimSpace(normalized.Body),
		ReadOnly:              cloneRoleBoolPointer(normalized.ReadOnly),
		PermissionMode:        strings.TrimSpace(normalized.PermissionMode),
		Sandbox:               strings.TrimSpace(normalized.Sandbox),
		MaxTurns:              normalized.MaxTurns,
		CompletionRequirement: string(normalized.CompletionRequirement),
	}
	if len(normalized.Tools) > 0 || len(normalized.DisallowedTools) > 0 {
		role.ToolPolicy = &RoleSpecToolPolicy{
			Allowlist:         append([]string(nil), normalized.Tools...),
			Denylist:          append([]string(nil), normalized.DisallowedTools...),
			InheritTeamPolicy: true,
		}
	}
	if len(normalized.Skills) > 0 {
		role.SkillPolicy = &RoleSpecSkillPolicy{
			Mode:      "preferred",
			Preferred: append([]string(nil), normalized.Skills...),
		}
	}
	if strings.TrimSpace(normalized.Provider) != "" ||
		strings.TrimSpace(normalized.Model) != "" ||
		strings.TrimSpace(normalized.ReasoningEffort) != "" {
		role.ModelPreference = &RoleSpecModelPreference{}
		if provider := strings.TrimSpace(normalized.Provider); provider != "" {
			role.ModelPreference.Provider = &provider
		}
		if model := strings.TrimSpace(normalized.Model); model != "" {
			role.ModelPreference.Model = &model
		}
		if effort := strings.TrimSpace(normalized.ReasoningEffort); effort != "" {
			role.ModelPreference.ReasoningEffort = &effort
		}
	}
	return NormalizeRoleSpec(role)
}

// RoleSpecToDefinition projects a frozen RoleSpec into the runtime Definition
// shape consumed by Binding. The projection keeps the role prompt, tool/skill
// restrictions, model preferences, and runtime role fields; it does not grant
// permission or invent a session. source/refKey preserve snapshot identity and
// source-specific safety checks such as profile-only permission narrowing.
func RoleSpecToDefinition(refKey, source string, role RoleSpec) (*Definition, error) {
	normalized, err := NormalizeRoleSpec(role)
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(refKey)
	if name == "" {
		name = "role"
	}
	projectedSource := Source(strings.TrimSpace(source))
	def := &Definition{
		Name:                  name,
		Description:           normalized.Description,
		PermissionMode:        normalized.PermissionMode,
		PromptMode:            PromptModeExtend,
		CompletionRequirement: CompletionRequirement(normalized.CompletionRequirement),
		Sandbox:               normalized.Sandbox,
		ReadOnly:              cloneRoleBoolPointer(normalized.ReadOnly),
		MaxTurns:              normalized.MaxTurns,
		Body:                  normalized.RolePrompt,
		Source:                projectedSource,
	}
	if projectedSource == SourceTeamRole {
		def.SourcePath = "team_role:" + name
	}
	if def.CompletionRequirement == "" {
		def.CompletionRequirement = CompletionNone
	}
	if normalized.ToolPolicy != nil {
		def.Tools = append([]string(nil), normalized.ToolPolicy.Allowlist...)
		def.DisallowedTools = append([]string(nil), normalized.ToolPolicy.Denylist...)
	}
	if normalized.SkillPolicy != nil {
		def.Skills = append([]string(nil), normalized.SkillPolicy.Required...)
		for _, skill := range normalized.SkillPolicy.Preferred {
			if !containsRoleSpecString(def.Skills, skill) {
				def.Skills = append(def.Skills, skill)
			}
		}
	}
	if normalized.ModelPreference != nil {
		if normalized.ModelPreference.Provider != nil {
			def.Provider = strings.TrimSpace(*normalized.ModelPreference.Provider)
		}
		if normalized.ModelPreference.Model != nil {
			def.Model = strings.TrimSpace(*normalized.ModelPreference.Model)
		}
		if normalized.ModelPreference.ReasoningEffort != nil {
			def.ReasoningEffort = strings.TrimSpace(*normalized.ModelPreference.ReasoningEffort)
		}
	}
	def.Normalize()
	if err := Validate(def); err != nil {
		return nil, fmt.Errorf("project RoleSpec %q to Agent Definition: %w", normalized.Name, err)
	}
	return def, nil
}

func containsRoleSpecString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func cloneRoleBoolPointer(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
