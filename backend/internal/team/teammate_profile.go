package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// TeammateProfileSchemaVersion is the first stable schema for reusable
	// professional roles. It is separate from runtime/session agent profiles.
	TeammateProfileSchemaVersion = 1

	maxTeammateProfileJSONBytes = 128 << 10
	maxTeammateProfilePrompt    = 64 << 10
	maxTeammateProfileListItems = 64
)

var (
	ErrTeammateProfileInvalid = errors.New("invalid teammate profile")
	teammateProfileKeyPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// TeammateProfile is a versioned role definition used by a Team Blueprint.
// It contains no run-specific session, task, workspace path, or credentials.
type TeammateProfile struct {
	SchemaVersion    int                             `json:"schema_version"`
	ProfileKey       string                          `json:"profile_key"`
	Name             string                          `json:"name"`
	Description      string                          `json:"description,omitempty"`
	RolePrompt       string                          `json:"role_prompt,omitempty"`
	Responsibilities []string                        `json:"responsibilities,omitempty"`
	Expertise        []string                        `json:"expertise,omitempty"`
	WorkingStyle     *TeammateProfileWorkingStyle    `json:"working_style,omitempty"`
	DecisionPolicy   []string                        `json:"decision_policy,omitempty"`
	OutputContract   *TeammateProfileOutputContract  `json:"output_contract,omitempty"`
	ReviewPolicy     *TeammateProfileReviewPolicy    `json:"review_policy,omitempty"`
	ToolPolicy       *TeammateProfileToolPolicy      `json:"tool_policy,omitempty"`
	SkillPolicy      *TeammateProfileSkillPolicy     `json:"skill_policy,omitempty"`
	ModelPreference  *TeammateProfileModelPreference `json:"model_preference,omitempty"`
	ContextPolicy    *TeammateProfileContextPolicy   `json:"context_policy,omitempty"`
}

type TeammateProfileWorkingStyle struct {
	Approach  string `json:"approach,omitempty"`
	Verbosity string `json:"verbosity,omitempty"`
	Autonomy  string `json:"autonomy,omitempty"`
}

type TeammateProfileOutputContract struct {
	RequiredSections []string `json:"required_sections,omitempty"`
	Format           string   `json:"format,omitempty"`
}

type TeammateProfileReviewPolicy struct {
	SelfReviewRequired bool `json:"self_review_required,omitempty"`
	EvidenceRequired   bool `json:"evidence_required,omitempty"`
}

// TeammateProfileToolPolicy is a restriction only. A Profile may narrow the
// Team/runtime tool set but never grant a tool unavailable to its session.
type TeammateProfileToolPolicy struct {
	Allowlist         []string `json:"allowlist,omitempty"`
	Denylist          []string `json:"denylist,omitempty"`
	InheritTeamPolicy bool     `json:"inherit_team_policy,omitempty"`
}

type TeammateProfileSkillPolicy struct {
	Mode      string   `json:"mode,omitempty"`
	Preferred []string `json:"preferred,omitempty"`
	Required  []string `json:"required,omitempty"`
}

type TeammateProfileModelPreference struct {
	Provider        *string `json:"provider,omitempty"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
}

type TeammateProfileContextPolicy struct {
	IncludeTaskContext        bool `json:"include_task_context,omitempty"`
	IncludeTeamDigest         bool `json:"include_team_digest,omitempty"`
	IncludeDependencyOutcomes bool `json:"include_dependency_outcomes,omitempty"`
	MaxContextBudget          *int `json:"max_context_budget,omitempty"`
}

// TeammateProfileValidationError identifies the invalid JSON field so API
// adapters can expose field-addressable validation without parsing prose.
type TeammateProfileValidationError struct {
	Field  string
	Reason string
}

func (e *TeammateProfileValidationError) Error() string {
	if e == nil {
		return ErrTeammateProfileInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrTeammateProfileInvalid, e.Field, e.Reason)
}

func (e *TeammateProfileValidationError) Unwrap() error {
	return ErrTeammateProfileInvalid
}

// ValidateTeammateProfile validates the v1 product role contract. It does not
// resolve Profile references, tool grants, Skills, or model availability; those
// checks require owner/workspace and runtime context and belong in a service.
func ValidateTeammateProfile(profile TeammateProfile) error {
	_, err := normalizeTeammateProfile(profile)
	return err
}

// NormalizeTeammateProfileJSON strictly decodes, validates, and serializes a
// canonical v1 Profile representation. Unknown fields and trailing JSON are
// rejected rather than silently discarded.
func NormalizeTeammateProfileJSON(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxTeammateProfileJSONBytes {
		return nil, teammateProfileFieldError("$", "profile JSON is required and must be at most %d bytes", maxTeammateProfileJSONBytes)
	}
	if raw[0] != '{' {
		return nil, teammateProfileFieldError("$", "profile must be a JSON object")
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var profile TeammateProfile
	if err := decoder.Decode(&profile); err != nil {
		return nil, teammateProfileFieldError("$", "decode profile: %v", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, teammateProfileFieldError("$", "profile must contain exactly one JSON object")
		}
		return nil, teammateProfileFieldError("$", "decode trailing content: %v", err)
	}

	normalized, err := normalizeTeammateProfile(profile)
	if err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(normalized)
	if err != nil {
		return nil, teammateProfileFieldError("$", "encode profile: %v", err)
	}
	if len(canonical) > maxTeammateProfileJSONBytes {
		return nil, teammateProfileFieldError("$", "normalized profile exceeds %d bytes", maxTeammateProfileJSONBytes)
	}
	return canonical, nil
}

func normalizeTeammateProfile(profile TeammateProfile) (TeammateProfile, error) {
	profile.ProfileKey = strings.TrimSpace(profile.ProfileKey)
	profile.Name = strings.TrimSpace(profile.Name)
	profile.Description = strings.TrimSpace(profile.Description)
	profile.RolePrompt = strings.TrimSpace(profile.RolePrompt)
	if profile.WorkingStyle != nil {
		profile.WorkingStyle.Approach = strings.TrimSpace(profile.WorkingStyle.Approach)
		profile.WorkingStyle.Verbosity = strings.TrimSpace(profile.WorkingStyle.Verbosity)
		profile.WorkingStyle.Autonomy = strings.TrimSpace(profile.WorkingStyle.Autonomy)
	}
	if profile.OutputContract != nil {
		profile.OutputContract.Format = strings.TrimSpace(profile.OutputContract.Format)
		profile.OutputContract.RequiredSections = normalizeTeammateProfileList(profile.OutputContract.RequiredSections)
	}
	if profile.ToolPolicy != nil {
		profile.ToolPolicy.Allowlist = normalizeTeammateProfileList(profile.ToolPolicy.Allowlist)
		profile.ToolPolicy.Denylist = normalizeTeammateProfileList(profile.ToolPolicy.Denylist)
	}
	if profile.SkillPolicy != nil {
		profile.SkillPolicy.Mode = strings.TrimSpace(profile.SkillPolicy.Mode)
		profile.SkillPolicy.Preferred = normalizeTeammateProfileList(profile.SkillPolicy.Preferred)
		profile.SkillPolicy.Required = normalizeTeammateProfileList(profile.SkillPolicy.Required)
	}
	profile.Responsibilities = normalizeTeammateProfileList(profile.Responsibilities)
	profile.Expertise = normalizeTeammateProfileList(profile.Expertise)
	profile.DecisionPolicy = normalizeTeammateProfileList(profile.DecisionPolicy)
	if profile.ModelPreference != nil {
		profile.ModelPreference.Provider = normalizeOptionalProfileString(profile.ModelPreference.Provider)
		profile.ModelPreference.Model = normalizeOptionalProfileString(profile.ModelPreference.Model)
		profile.ModelPreference.ReasoningEffort = normalizeOptionalProfileString(profile.ModelPreference.ReasoningEffort)
	}

	switch {
	case profile.SchemaVersion != TeammateProfileSchemaVersion:
		return TeammateProfile{}, teammateProfileFieldError("schema_version", "must be %d", TeammateProfileSchemaVersion)
	case profile.ProfileKey == "":
		return TeammateProfile{}, teammateProfileFieldError("profile_key", "is required")
	case len(profile.ProfileKey) > 64 || !teammateProfileKeyPattern.MatchString(profile.ProfileKey):
		return TeammateProfile{}, teammateProfileFieldError("profile_key", "must be a lowercase kebab-case key of at most 64 bytes")
	case profile.Name == "":
		return TeammateProfile{}, teammateProfileFieldError("name", "is required")
	case !validProfileText(profile.Name, 128):
		return TeammateProfile{}, teammateProfileFieldError("name", "must be valid text of at most 128 characters")
	case !validProfileText(profile.Description, 2048):
		return TeammateProfile{}, teammateProfileFieldError("description", "must be valid text of at most 2048 characters")
	case !validProfileText(profile.RolePrompt, maxTeammateProfilePrompt):
		return TeammateProfile{}, teammateProfileFieldError("role_prompt", "must be valid text of at most %d characters", maxTeammateProfilePrompt)
	}

	if profile.WorkingStyle != nil {
		for _, item := range []struct{ field, value string }{
			{"working_style.approach", profile.WorkingStyle.Approach},
			{"working_style.verbosity", profile.WorkingStyle.Verbosity},
			{"working_style.autonomy", profile.WorkingStyle.Autonomy},
		} {
			if !validProfileText(item.value, 128) {
				return TeammateProfile{}, teammateProfileFieldError(item.field, "must be valid text of at most 128 characters")
			}
		}
	}
	if profile.OutputContract != nil &&
		profile.OutputContract.Format != "" &&
		profile.OutputContract.Format != "markdown" &&
		profile.OutputContract.Format != "json" &&
		profile.OutputContract.Format != "text" {
		return TeammateProfile{}, teammateProfileFieldError("output_contract.format", "must be markdown, json, or text")
	}
	if profile.SkillPolicy != nil && profile.SkillPolicy.Mode == "" {
		profile.SkillPolicy.Mode = "auto"
	}
	if profile.SkillPolicy != nil && profile.SkillPolicy.Mode != "auto" &&
		profile.SkillPolicy.Mode != "preferred" &&
		profile.SkillPolicy.Mode != "required" {
		return TeammateProfile{}, teammateProfileFieldError("skill_policy.mode", "must be auto, preferred, or required")
	}
	if profile.ContextPolicy != nil && profile.ContextPolicy.MaxContextBudget != nil &&
		(*profile.ContextPolicy.MaxContextBudget < 1 || *profile.ContextPolicy.MaxContextBudget > 1_000_000) {
		return TeammateProfile{}, teammateProfileFieldError("context_policy.max_context_budget", "must be between 1 and 1000000")
	}

	var requiredSections, allowedTools, deniedTools, preferredSkills, requiredSkills []string
	if profile.OutputContract != nil {
		requiredSections = profile.OutputContract.RequiredSections
	}
	if profile.ToolPolicy != nil {
		allowedTools = profile.ToolPolicy.Allowlist
		deniedTools = profile.ToolPolicy.Denylist
	}
	if profile.SkillPolicy != nil {
		preferredSkills = profile.SkillPolicy.Preferred
		requiredSkills = profile.SkillPolicy.Required
	}
	for _, list := range []struct {
		field string
		items []string
	}{
		{"responsibilities", profile.Responsibilities},
		{"expertise", profile.Expertise},
		{"decision_policy", profile.DecisionPolicy},
		{"output_contract.required_sections", requiredSections},
		{"tool_policy.allowlist", allowedTools},
		{"tool_policy.denylist", deniedTools},
		{"skill_policy.preferred", preferredSkills},
		{"skill_policy.required", requiredSkills},
	} {
		if err := validateTeammateProfileList(list.field, list.items, maxTeammateProfileListItems, 256); err != nil {
			return TeammateProfile{}, err
		}
	}
	denied := make(map[string]struct{}, len(deniedTools))
	for _, name := range deniedTools {
		denied[strings.ToLower(name)] = struct{}{}
	}
	for _, name := range allowedTools {
		if _, exists := denied[strings.ToLower(name)]; exists {
			return TeammateProfile{}, teammateProfileFieldError("tool_policy", "tool %q cannot appear in both allowlist and denylist", name)
		}
	}
	if profile.ModelPreference != nil {
		if err := validateOptionalProfileString("model_preference.provider", profile.ModelPreference.Provider, 128); err != nil {
			return TeammateProfile{}, err
		}
		if err := validateOptionalProfileString("model_preference.model", profile.ModelPreference.Model, 256); err != nil {
			return TeammateProfile{}, err
		}
		if err := validateOptionalProfileString("model_preference.reasoning_effort", profile.ModelPreference.ReasoningEffort, 32); err != nil {
			return TeammateProfile{}, err
		}
	}
	return profile, nil
}

func normalizeTeammateProfileList(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, strings.TrimSpace(value))
	}
	return out
}

func normalizeOptionalProfileString(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func validateTeammateProfileList(field string, values []string, maxItems, maxItemBytes int) error {
	if len(values) > maxItems {
		return teammateProfileFieldError(field, "must contain at most %d items", maxItems)
	}
	seen := make(map[string]struct{}, len(values))
	for index, value := range values {
		if !validProfileText(value, maxItemBytes) || value == "" {
			return teammateProfileFieldError(fmt.Sprintf("%s[%d]", field, index), "must be non-empty valid text of at most %d characters", maxItemBytes)
		}
		key := strings.ToLower(value)
		if _, exists := seen[key]; exists {
			return teammateProfileFieldError(field, "contains duplicate value %q", value)
		}
		seen[key] = struct{}{}
	}
	return nil
}

func validProfileText(value string, maxLength int) bool {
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

func validateOptionalProfileString(field string, value *string, maxLength int) error {
	if value != nil && !validProfileText(*value, maxLength) {
		return teammateProfileFieldError(field, "must be valid text of at most %d characters", maxLength)
	}
	return nil
}

func teammateProfileFieldError(field, format string, args ...any) error {
	return &TeammateProfileValidationError{Field: field, Reason: fmt.Sprintf(format, args...)}
}
