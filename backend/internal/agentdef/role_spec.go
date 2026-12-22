package agentdef

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// RoleSpecSchemaVersion is the first stable schema for the single role
	// value object. Team Template members embed it directly and Agent
	// Definition resolution freezes it into RoleSnapshot.
	RoleSpecSchemaVersion = 1

	maxRoleSpecPrompt    = 64 << 10
	maxRoleSpecListItems = 64
)

var (
	ErrRoleSpecInvalid = errors.New("invalid role spec")
)

// RoleSpec is the single reusable role value object. It contains no
// run-specific session, task, workspace path, or credentials, and it never
// references an external Profile registry.
type RoleSpec struct {
	SchemaVersion         int                      `json:"schema_version"`
	Name                  string                   `json:"name"`
	Description           string                   `json:"description,omitempty"`
	RolePrompt            string                   `json:"role_prompt,omitempty"`
	Responsibilities      []string                 `json:"responsibilities,omitempty"`
	Expertise             []string                 `json:"expertise,omitempty"`
	WorkingStyle          *RoleSpecWorkingStyle    `json:"working_style,omitempty"`
	DecisionPolicy        []string                 `json:"decision_policy,omitempty"`
	OutputContract        *RoleSpecOutputContract  `json:"output_contract,omitempty"`
	ReviewPolicy          *RoleSpecReviewPolicy    `json:"review_policy,omitempty"`
	ToolPolicy            *RoleSpecToolPolicy      `json:"tool_policy,omitempty"`
	SkillPolicy           *RoleSpecSkillPolicy     `json:"skill_policy,omitempty"`
	ModelPreference       *RoleSpecModelPreference `json:"model_preference,omitempty"`
	ContextPolicy         *RoleSpecContextPolicy   `json:"context_policy,omitempty"`
	ReadOnly              *bool                    `json:"read_only,omitempty"`
	PermissionMode        string                   `json:"permission_mode,omitempty"`
	Sandbox               string                   `json:"sandbox,omitempty"`
	MaxTurns              int                      `json:"max_turns,omitempty"`
	CompletionRequirement string                   `json:"completion_requirement,omitempty"`
}

type RoleSpecWorkingStyle struct {
	Approach  string `json:"approach,omitempty"`
	Verbosity string `json:"verbosity,omitempty"`
	Autonomy  string `json:"autonomy,omitempty"`
}

type RoleSpecOutputContract struct {
	RequiredSections []string `json:"required_sections,omitempty"`
	Format           string   `json:"format,omitempty"`
}

type RoleSpecReviewPolicy struct {
	SelfReviewRequired bool `json:"self_review_required,omitempty"`
	EvidenceRequired   bool `json:"evidence_required,omitempty"`
}

// RoleSpecToolPolicy is a restriction only. A RoleSpec may narrow the
// Team/runtime tool set but never grant a tool unavailable to its session.
type RoleSpecToolPolicy struct {
	Allowlist         []string `json:"allowlist,omitempty"`
	Denylist          []string `json:"denylist,omitempty"`
	InheritTeamPolicy bool     `json:"inherit_team_policy,omitempty"`
}

type RoleSpecSkillPolicy struct {
	Mode      string   `json:"mode,omitempty"`
	Preferred []string `json:"preferred,omitempty"`
	Required  []string `json:"required,omitempty"`
}

type RoleSpecModelPreference struct {
	Provider        *string `json:"provider,omitempty"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
}

type RoleSpecContextPolicy struct {
	IncludeTaskContext        bool `json:"include_task_context,omitempty"`
	IncludeTeamDigest         bool `json:"include_team_digest,omitempty"`
	IncludeDependencyOutcomes bool `json:"include_dependency_outcomes,omitempty"`
	MaxContextBudget          *int `json:"max_context_budget,omitempty"`
}

// RoleSpecValidationError identifies the invalid JSON field so API adapters
// can expose field-addressable validation without parsing prose.
type RoleSpecValidationError struct {
	Field  string
	Reason string
}

func (e *RoleSpecValidationError) Error() string {
	if e == nil {
		return ErrRoleSpecInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrRoleSpecInvalid, e.Field, e.Reason)
}

func (e *RoleSpecValidationError) Unwrap() error {
	return ErrRoleSpecInvalid
}

// NormalizeRoleSpec trims and validates a RoleSpec, returning its canonical
// form. It is the only normalization path for Team-embedded roles and
// Agent Definition role snapshots.
func NormalizeRoleSpec(role RoleSpec) (RoleSpec, error) {
	normalized, err := normalizeRoleSpec(role)
	if err != nil {
		return RoleSpec{}, err
	}
	if err := validateRoleSpecRuntimeFields(normalized); err != nil {
		return RoleSpec{}, err
	}
	return normalized, nil
}

func normalizeRoleSpec(role RoleSpec) (RoleSpec, error) {
	role.Name = strings.TrimSpace(role.Name)
	role.Description = strings.TrimSpace(role.Description)
	role.RolePrompt = strings.TrimSpace(role.RolePrompt)
	role.PermissionMode = strings.ToLower(strings.TrimSpace(role.PermissionMode))
	role.Sandbox = strings.ToLower(strings.TrimSpace(role.Sandbox))
	role.CompletionRequirement = strings.ToLower(strings.TrimSpace(role.CompletionRequirement))
	if role.WorkingStyle != nil {
		role.WorkingStyle.Approach = strings.TrimSpace(role.WorkingStyle.Approach)
		role.WorkingStyle.Verbosity = strings.TrimSpace(role.WorkingStyle.Verbosity)
		role.WorkingStyle.Autonomy = strings.TrimSpace(role.WorkingStyle.Autonomy)
	}
	if role.OutputContract != nil {
		role.OutputContract.Format = strings.TrimSpace(role.OutputContract.Format)
		role.OutputContract.RequiredSections = normalizeRoleSpecList(role.OutputContract.RequiredSections)
	}
	if role.ToolPolicy != nil {
		role.ToolPolicy.Allowlist = normalizeRoleSpecList(role.ToolPolicy.Allowlist)
		role.ToolPolicy.Denylist = normalizeRoleSpecList(role.ToolPolicy.Denylist)
	}
	if role.SkillPolicy != nil {
		role.SkillPolicy.Mode = strings.TrimSpace(role.SkillPolicy.Mode)
		role.SkillPolicy.Preferred = normalizeRoleSpecList(role.SkillPolicy.Preferred)
		role.SkillPolicy.Required = normalizeRoleSpecList(role.SkillPolicy.Required)
	}
	role.Responsibilities = normalizeRoleSpecList(role.Responsibilities)
	role.Expertise = normalizeRoleSpecList(role.Expertise)
	role.DecisionPolicy = normalizeRoleSpecList(role.DecisionPolicy)
	if role.ModelPreference != nil {
		role.ModelPreference.Provider = normalizeOptionalRoleString(role.ModelPreference.Provider)
		role.ModelPreference.Model = normalizeOptionalRoleString(role.ModelPreference.Model)
		role.ModelPreference.ReasoningEffort = normalizeOptionalRoleString(role.ModelPreference.ReasoningEffort)
	}

	switch {
	case role.SchemaVersion != RoleSpecSchemaVersion:
		return RoleSpec{}, roleSpecFieldError("schema_version", "must be %d", RoleSpecSchemaVersion)
	case role.Name == "":
		return RoleSpec{}, roleSpecFieldError("name", "is required")
	case !validRoleText(role.Name, 128):
		return RoleSpec{}, roleSpecFieldError("name", "must be valid text of at most 128 characters")
	case !validRoleText(role.Description, 2048):
		return RoleSpec{}, roleSpecFieldError("description", "must be valid text of at most 2048 characters")
	case !validRoleText(role.RolePrompt, maxRoleSpecPrompt):
		return RoleSpec{}, roleSpecFieldError("role_prompt", "must be valid text of at most %d characters", maxRoleSpecPrompt)
	case role.MaxTurns < 0 || role.MaxTurns > 10000:
		return RoleSpec{}, roleSpecFieldError("max_turns", "must be between 0 and 10000")
	}

	if role.WorkingStyle != nil {
		for _, item := range []struct{ field, value string }{
			{"working_style.approach", role.WorkingStyle.Approach},
			{"working_style.verbosity", role.WorkingStyle.Verbosity},
			{"working_style.autonomy", role.WorkingStyle.Autonomy},
		} {
			if !validRoleText(item.value, 128) {
				return RoleSpec{}, roleSpecFieldError(item.field, "must be valid text of at most 128 characters")
			}
		}
	}
	if role.OutputContract != nil &&
		role.OutputContract.Format != "" &&
		role.OutputContract.Format != "markdown" &&
		role.OutputContract.Format != "json" &&
		role.OutputContract.Format != "text" {
		return RoleSpec{}, roleSpecFieldError("output_contract.format", "must be markdown, json, or text")
	}
	if role.SkillPolicy != nil && role.SkillPolicy.Mode == "" {
		role.SkillPolicy.Mode = "auto"
	}
	if role.SkillPolicy != nil && role.SkillPolicy.Mode != "auto" &&
		role.SkillPolicy.Mode != "preferred" &&
		role.SkillPolicy.Mode != "required" {
		return RoleSpec{}, roleSpecFieldError("skill_policy.mode", "must be auto, preferred, or required")
	}
	if role.ContextPolicy != nil && role.ContextPolicy.MaxContextBudget != nil &&
		(*role.ContextPolicy.MaxContextBudget < 1 || *role.ContextPolicy.MaxContextBudget > 1_000_000) {
		return RoleSpec{}, roleSpecFieldError("context_policy.max_context_budget", "must be between 1 and 1000000")
	}

	var requiredSections, allowedTools, deniedTools, preferredSkills, requiredSkills []string
	if role.OutputContract != nil {
		requiredSections = role.OutputContract.RequiredSections
	}
	if role.ToolPolicy != nil {
		allowedTools = role.ToolPolicy.Allowlist
		deniedTools = role.ToolPolicy.Denylist
	}
	if role.SkillPolicy != nil {
		preferredSkills = role.SkillPolicy.Preferred
		requiredSkills = role.SkillPolicy.Required
	}
	for _, list := range []struct {
		field string
		items []string
	}{
		{"responsibilities", role.Responsibilities},
		{"expertise", role.Expertise},
		{"decision_policy", role.DecisionPolicy},
		{"output_contract.required_sections", requiredSections},
		{"tool_policy.allowlist", allowedTools},
		{"tool_policy.denylist", deniedTools},
		{"skill_policy.preferred", preferredSkills},
		{"skill_policy.required", requiredSkills},
	} {
		if err := validateRoleSpecList(list.field, list.items, maxRoleSpecListItems, 256); err != nil {
			return RoleSpec{}, err
		}
	}
	denied := make(map[string]struct{}, len(deniedTools))
	for _, name := range deniedTools {
		denied[strings.ToLower(name)] = struct{}{}
	}
	for _, name := range allowedTools {
		if _, exists := denied[strings.ToLower(name)]; exists {
			return RoleSpec{}, roleSpecFieldError("tool_policy", "tool %q cannot appear in both allowlist and denylist", name)
		}
	}
	if role.ModelPreference != nil {
		if err := validateOptionalRoleString("model_preference.provider", role.ModelPreference.Provider, 128); err != nil {
			return RoleSpec{}, err
		}
		if err := validateOptionalRoleString("model_preference.model", role.ModelPreference.Model, 256); err != nil {
			return RoleSpec{}, err
		}
		if err := validateOptionalRoleString("model_preference.reasoning_effort", role.ModelPreference.ReasoningEffort, 32); err != nil {
			return RoleSpec{}, err
		}
	}
	return role, nil
}

func validateRoleSpecRuntimeFields(role RoleSpec) error {
	if role.PermissionMode != "" {
		switch role.PermissionMode {
		case "default", "accept_edits", "plan", "bypass_permissions", "dont_ask", "dont-ask":
		default:
			return roleSpecFieldError("permission_mode", "must be default, accept_edits, plan, bypass_permissions, or dont_ask")
		}
	}
	switch role.Sandbox {
	case "", "off", "workspace", "read-only", "readonly", "strict":
	default:
		return roleSpecFieldError("sandbox", "must be off, workspace, read-only, or strict")
	}
	switch role.CompletionRequirement {
	case "", "none", "complete_task":
	default:
		return roleSpecFieldError("completion_requirement", "must be none or complete_task")
	}
	return nil
}

func normalizeRoleSpecList(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, strings.TrimSpace(value))
	}
	return out
}

func normalizeOptionalRoleString(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func validateRoleSpecList(field string, values []string, maxItems, maxItemBytes int) error {
	if len(values) > maxItems {
		return roleSpecFieldError(field, "must contain at most %d items", maxItems)
	}
	seen := make(map[string]struct{}, len(values))
	for index, value := range values {
		if !validRoleText(value, maxItemBytes) || value == "" {
			return roleSpecFieldError(fmt.Sprintf("%s[%d]", field, index), "must be non-empty valid text of at most %d characters", maxItemBytes)
		}
		key := strings.ToLower(value)
		if _, exists := seen[key]; exists {
			return roleSpecFieldError(field, "contains duplicate value %q", value)
		}
		seen[key] = struct{}{}
	}
	return nil
}

func validRoleText(value string, maxLength int) bool {
	if utf8.RuneCountInString(value) > maxLength || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	return true
}

func validateOptionalRoleString(field string, value *string, maxLength int) error {
	if value != nil && !validRoleText(*value, maxLength) {
		return roleSpecFieldError(field, "must be valid text of at most %d characters", maxLength)
	}
	return nil
}

func roleSpecFieldError(field, format string, args ...any) error {
	return &RoleSpecValidationError{Field: field, Reason: fmt.Sprintf(format, args...)}
}
