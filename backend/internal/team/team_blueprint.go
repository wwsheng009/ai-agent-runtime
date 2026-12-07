package team

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	TeamBlueprintSchemaVersion = 1
	maxTeamBlueprintMembers    = 128
	maxTeamBlueprintTasks      = 1000
	maxTeamBlueprintReplans    = 10
)

var (
	ErrTeamBlueprintInvalid              = errors.New("invalid Team Blueprint")
	ErrTeamDefinitionProfileUnresolved   = errors.New("Team Definition Profile reference is unresolved")
	ErrTeamDefinitionProfileNotPublished = errors.New("Team Definition Profile version is not published")
	ErrTeamDefinitionWorkflowUnresolved  = errors.New("Team Definition Workflow reference is unresolved")
	ErrTeamDefinitionVersionNotFound     = errors.New("Team Definition version not found")
	teamBlueprintKeyPattern              = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// TeamBlueprint is the v1 reusable organization template. Its members are role
// slots, not live sessions; Profile and Workflow references are resolved when
// the Blueprint is published.
type TeamBlueprint struct {
	SchemaVersion  int                             `json:"schema_version"`
	BlueprintKey   string                          `json:"blueprint_key"`
	Name           string                          `json:"name"`
	Description    string                          `json:"description,omitempty"`
	GoalTemplate   string                          `json:"goal_template"`
	LeadProfileRef TeamBlueprintProfileReference   `json:"lead_profile_ref"`
	Members        []TeamBlueprintMember           `json:"members"`
	WorkflowRef    *TeamBlueprintWorkflowReference `json:"workflow_ref,omitempty"`
	Policy         json.RawMessage                 `json:"policy,omitempty"`
	Preferences    json.RawMessage                 `json:"preferences,omitempty"`
	SkillPolicy    *TeammateProfileSkillPolicy     `json:"skill_policy,omitempty"`
	ToolPolicy     *TeammateProfileToolPolicy      `json:"tool_policy,omitempty"`
	OutputContract *TeammateProfileOutputContract  `json:"output_contract,omitempty"`
	Limits         TeamBlueprintLimits             `json:"limits"`
}

type TeamBlueprintProfileReference struct {
	ProfileKey string `json:"profile_key"`
	Version    int64  `json:"version,omitempty"`
}

type TeamBlueprintWorkflowReference struct {
	WorkflowKey string `json:"workflow_key"`
	Version     int64  `json:"version,omitempty"`
}

type TeamBlueprintMember struct {
	MemberKey          string                        `json:"member_key"`
	DisplayName        string                        `json:"display_name"`
	ProfileRef         TeamBlueprintProfileReference `json:"profile_ref"`
	BindingID          string                        `json:"binding_id,omitempty"`
	Capacity           int                           `json:"capacity"`
	TaskAssignmentMode string                        `json:"task_assignment_mode,omitempty"`
	Enabled            bool                          `json:"enabled"`
}

type TeamBlueprintLimits struct {
	MaxTeammates    int `json:"max_teammates"`
	MaxTasks        int `json:"max_tasks"`
	MaxReplanCycles int `json:"max_replan_cycles"`
}

// TeamBlueprintFinding is stable, field-addressable validation output.
type TeamBlueprintFinding struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

// TeamBlueprintValidationError lets persistence and HTTP adapters preserve
// structured findings while callers can still use errors.Is.
type TeamBlueprintValidationError struct {
	Findings []TeamBlueprintFinding
}

func (e *TeamBlueprintValidationError) Error() string {
	if e == nil || len(e.Findings) == 0 {
		return ErrTeamBlueprintInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrTeamBlueprintInvalid, e.Findings[0].Path, e.Findings[0].Message)
}

func (e *TeamBlueprintValidationError) Unwrap() error {
	return ErrTeamBlueprintInvalid
}

// TeamDefinitionReferenceError preserves the exact field and reference
// problem found while resolving a Blueprint for publication.
type TeamDefinitionReferenceError struct {
	Cause    error
	Findings []TeamBlueprintFinding
}

func (e *TeamDefinitionReferenceError) Error() string {
	if e == nil || e.Cause == nil {
		return "Team Definition reference resolution failed"
	}
	if len(e.Findings) == 0 {
		return e.Cause.Error()
	}
	return fmt.Sprintf("%s: %s: %s", e.Cause, e.Findings[0].Path, e.Findings[0].Message)
}

func (e *TeamDefinitionReferenceError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// TeamBlueprintValidationReport describes validation of a persisted draft.
// Profile references may be unresolved while drafting; that condition is
// reported as a warning and becomes a blocker only at publish time.
type TeamBlueprintValidationReport struct {
	DefinitionID string                 `json:"definition_id"`
	Version      int64                  `json:"version"`
	Valid        bool                   `json:"valid"`
	Findings     []TeamBlueprintFinding `json:"findings"`
}

// TeamBlueprintResolvedProfileReference embeds the immutable Profile payload
// into the Blueprint revision. Runtime consumers can use this snapshot without
// consulting mutable Profile registry metadata.
type TeamBlueprintResolvedProfileReference struct {
	Path string `json:"path"`
	// MemberKey is the stable Blueprint role-slot identity for this resolved
	// Profile. Path remains useful for diagnostics, but MemberKey lets a Run
	// map a frozen Profile to a runtime member without consulting the mutable
	// Blueprint or Profile registries.
	MemberKey   string          `json:"member_key,omitempty"`
	ProfileKey  string          `json:"profile_key"`
	ProfileID   string          `json:"profile_id"`
	VersionID   string          `json:"version_id"`
	Version     int64           `json:"version"`
	ContentHash string          `json:"content_hash"`
	Config      json.RawMessage `json:"config"`
}

// TeamDefinitionVersion is an immutable, published Blueprint revision.
type TeamDefinitionVersion struct {
	ID               string                                  `json:"id"`
	DefinitionID     string                                  `json:"definition_id"`
	Version          int64                                   `json:"version"`
	SchemaVersion    int                                     `json:"schema_version"`
	Config           json.RawMessage                         `json:"config"`
	ResolvedProfiles []TeamBlueprintResolvedProfileReference `json:"resolved_profiles"`
	ResolvedWorkflow *TeamWorkflowResolvedReference          `json:"resolved_workflow,omitempty"`
	ContentHash      string                                  `json:"content_hash"`
	CreatedBy        string                                  `json:"created_by"`
	CreatedAt        time.Time                               `json:"created_at"`
	Published        bool                                    `json:"published"`
}

type TeamDefinitionBlueprintRequest struct {
	OwnerID         string
	WorkspaceID     string
	DefinitionID    string
	ExpectedVersion int64
	CreatedBy       string
}

// TeamDefinitionBlueprintStore is optional so older/compatibility stores do
// not accidentally advertise Blueprint publish or immutable version support.
type TeamDefinitionBlueprintStore interface {
	ValidateTeamDefinition(ctx context.Context, request TeamDefinitionBlueprintRequest) (*TeamBlueprintValidationReport, error)
	PublishTeamDefinition(ctx context.Context, request TeamDefinitionBlueprintRequest) (*TeamDefinition, *TeamDefinitionVersion, error)
	GetTeamDefinitionVersion(ctx context.Context, ownerID, workspaceID, definitionID string, version int64) (*TeamDefinitionVersion, error)
}

// ValidateTeamBlueprint strictly decodes and validates the v1 Blueprint
// contract. It does not resolve external references; callers publishing must
// do that under the authenticated owner/workspace scope.
func ValidateTeamBlueprint(raw json.RawMessage) (json.RawMessage, TeamBlueprint, []TeamBlueprintFinding) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxTeamDefinitionConfigBytes {
		return nil, TeamBlueprint{}, []TeamBlueprintFinding{blueprintFinding("config", "config_size_invalid", "must be a non-empty JSON object within the configured size limit")}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, TeamBlueprint{}, []TeamBlueprintFinding{blueprintFinding("config", "invalid_object", "must be exactly one JSON object")}
	}
	if findings := validateStrictBlueprintNestedFields(object); len(findings) > 0 {
		return nil, TeamBlueprint{}, findings
	}
	var blueprint TeamBlueprint
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&blueprint); err != nil {
		path := "config"
		code := "invalid_json"
		if strings.Contains(err.Error(), "unknown field") {
			code = "unknown_field"
			if start := strings.Index(err.Error(), `unknown field "`); start >= 0 {
				field := strings.TrimSuffix(err.Error()[start+len(`unknown field "`):], `"`)
				if field != "" {
					path += "." + field
				}
			}
		}
		return nil, TeamBlueprint{}, []TeamBlueprintFinding{blueprintFinding(path, code, "does not match the Team Blueprint v1 schema")}
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, TeamBlueprint{}, []TeamBlueprintFinding{blueprintFinding("config", "trailing_json", "must contain exactly one JSON object")}
	}
	findings := make([]TeamBlueprintFinding, 0)
	add := func(path, code, message string) {
		findings = append(findings, blueprintFinding(path, code, message))
	}
	blueprint.BlueprintKey = strings.TrimSpace(blueprint.BlueprintKey)
	blueprint.Name = strings.TrimSpace(blueprint.Name)
	blueprint.Description = strings.TrimSpace(blueprint.Description)
	blueprint.GoalTemplate = strings.TrimSpace(blueprint.GoalTemplate)

	if blueprint.SchemaVersion != TeamBlueprintSchemaVersion {
		add("schema_version", "unsupported_schema_version", "must be 1")
	}
	if blueprint.BlueprintKey == "" || len(blueprint.BlueprintKey) > 64 || !teamBlueprintKeyPattern.MatchString(blueprint.BlueprintKey) {
		add("blueprint_key", "invalid_blueprint_key", "must be a lowercase kebab-case key of at most 64 bytes")
	}
	if !validProfileText(blueprint.Name, 128) || blueprint.Name == "" {
		add("name", "invalid_name", "is required and must be valid text of at most 128 characters")
	}
	if !validProfileText(blueprint.Description, 2048) {
		add("description", "invalid_description", "must be valid text of at most 2048 characters")
	}
	if blueprint.GoalTemplate == "" || !utf8.ValidString(blueprint.GoalTemplate) || utf8.RuneCountInString(blueprint.GoalTemplate) > maxTeamRunGoalLength {
		add("goal_template", "invalid_goal_template", "is required and must be valid text of at most 16384 characters")
	}
	validateBlueprintProfileReference("lead_profile_ref", &blueprint.LeadProfileRef, add)

	if len(blueprint.Members) == 0 || len(blueprint.Members) > maxTeamBlueprintMembers {
		add("members", "invalid_member_count", fmt.Sprintf("must contain between 1 and %d role slots", maxTeamBlueprintMembers))
	}
	memberKeys := make(map[string]struct{}, len(blueprint.Members))
	for index := range blueprint.Members {
		member := &blueprint.Members[index]
		basePath := fmt.Sprintf("members[%d]", index)
		member.MemberKey = strings.TrimSpace(member.MemberKey)
		member.DisplayName = strings.TrimSpace(member.DisplayName)
		member.BindingID = strings.TrimSpace(member.BindingID)
		member.TaskAssignmentMode = strings.TrimSpace(member.TaskAssignmentMode)
		if member.MemberKey == "" || len(member.MemberKey) > 64 || !teamBlueprintKeyPattern.MatchString(member.MemberKey) {
			add(basePath+".member_key", "invalid_member_key", "must be a lowercase kebab-case key of at most 64 bytes")
		} else if _, exists := memberKeys[member.MemberKey]; exists {
			add(basePath+".member_key", "duplicate_member_key", "must be unique within the Blueprint")
		} else {
			memberKeys[member.MemberKey] = struct{}{}
		}
		if !validProfileText(member.DisplayName, 128) || member.DisplayName == "" {
			add(basePath+".display_name", "invalid_display_name", "is required and must be valid text of at most 128 characters")
		}
		validateBlueprintProfileReference(basePath+".profile_ref", &member.ProfileRef, add)
		if len(member.BindingID) > maxTeamResourceKeyLength {
			add(basePath+".binding_id", "invalid_binding_id", fmt.Sprintf("must be at most %d bytes", maxTeamResourceKeyLength))
		}
		if member.Capacity < 0 || member.Capacity > maxTeamBlueprintMembers || (member.Enabled && member.Capacity == 0) {
			add(basePath+".capacity", "invalid_capacity", "enabled slots require capacity between 1 and 128; disabled slots may use 0")
		}
		switch member.TaskAssignmentMode {
		case "", "pinned-or-role-match", "role-match":
		default:
			add(basePath+".task_assignment_mode", "invalid_task_assignment_mode", "must be pinned-or-role-match or role-match")
		}
	}

	if blueprint.WorkflowRef != nil {
		blueprint.WorkflowRef.WorkflowKey = strings.TrimSpace(blueprint.WorkflowRef.WorkflowKey)
		if blueprint.WorkflowRef.WorkflowKey == "" || len(blueprint.WorkflowRef.WorkflowKey) > 64 || !teamBlueprintKeyPattern.MatchString(blueprint.WorkflowRef.WorkflowKey) {
			add("workflow_ref.workflow_key", "invalid_workflow_key", "must be a lowercase kebab-case key of at most 64 bytes")
		}
		if blueprint.WorkflowRef.Version <= 0 {
			add("workflow_ref.version", "invalid_workflow_version", "must be positive")
		}
	}
	if blueprint.Limits.MaxTeammates < 1 || blueprint.Limits.MaxTeammates > maxTeamBlueprintMembers {
		add("limits.max_teammates", "invalid_max_teammates", fmt.Sprintf("must be between 1 and %d", maxTeamBlueprintMembers))
	}
	if blueprint.Limits.MaxTasks < 1 || blueprint.Limits.MaxTasks > maxTeamBlueprintTasks {
		add("limits.max_tasks", "invalid_max_tasks", fmt.Sprintf("must be between 1 and %d", maxTeamBlueprintTasks))
	}
	if blueprint.Limits.MaxReplanCycles < 0 || blueprint.Limits.MaxReplanCycles > maxTeamBlueprintReplans {
		add("limits.max_replan_cycles", "invalid_max_replan_cycles", fmt.Sprintf("must be between 0 and %d", maxTeamBlueprintReplans))
	}
	if blueprint.Limits.MaxTeammates < enabledBlueprintCapacity(blueprint.Members) {
		add("limits.max_teammates", "max_teammates_below_enabled_capacity", "cannot be lower than the combined capacity of enabled role slots")
	}

	if len(blueprint.Policy) > 0 {
		normalized, err := NormalizeTeamPolicyJSON(blueprint.Policy)
		if err != nil {
			addBlueprintSettingsFinding("policy", err, add)
		} else {
			blueprint.Policy = normalized
		}
	}
	if len(blueprint.Preferences) > 0 {
		normalized, err := NormalizeTeamPreferencesJSON(blueprint.Preferences)
		if err != nil {
			addBlueprintSettingsFinding("preferences", err, add)
		} else {
			blueprint.Preferences = normalized
		}
	}
	if blueprint.SkillPolicy != nil || blueprint.ToolPolicy != nil || blueprint.OutputContract != nil {
		profile := TeammateProfile{
			SchemaVersion:  TeammateProfileSchemaVersion,
			ProfileKey:     "blueprint-policy",
			Name:           "Blueprint policy",
			SkillPolicy:    blueprint.SkillPolicy,
			ToolPolicy:     blueprint.ToolPolicy,
			OutputContract: blueprint.OutputContract,
		}
		normalized, err := NormalizeTeammateProfileJSON(mustMarshalTeamBlueprintProfile(profile))
		if err != nil {
			var fieldErr *TeammateProfileValidationError
			if errors.As(err, &fieldErr) {
				add(fieldErr.Field, "invalid_profile_policy", fieldErr.Reason)
			} else {
				add("skill_policy", "invalid_profile_policy", "skill, tool, or output policy is invalid")
			}
		} else {
			var canonical TeammateProfile
			if err := json.Unmarshal(normalized, &canonical); err == nil {
				blueprint.SkillPolicy = canonical.SkillPolicy
				blueprint.ToolPolicy = canonical.ToolPolicy
				blueprint.OutputContract = canonical.OutputContract
			}
		}
	}

	if len(findings) > 0 {
		return nil, blueprint, findings
	}
	canonical, err := json.Marshal(blueprint)
	if err != nil {
		return nil, blueprint, []TeamBlueprintFinding{blueprintFinding("config", "encode_failed", "could not normalize the Blueprint configuration")}
	}
	if len(canonical) > maxTeamDefinitionConfigBytes {
		return nil, blueprint, []TeamBlueprintFinding{blueprintFinding("config", "config_size_invalid", "normalized Blueprint exceeds the configured size limit")}
	}
	return canonical, blueprint, findings
}

func validateBlueprintProfileReference(path string, ref *TeamBlueprintProfileReference, add func(string, string, string)) {
	ref.ProfileKey = strings.TrimSpace(ref.ProfileKey)
	if ref.ProfileKey == "" || len(ref.ProfileKey) > 64 || !teamBlueprintKeyPattern.MatchString(ref.ProfileKey) {
		add(path+".profile_key", "invalid_profile_key", "must be a lowercase kebab-case key of at most 64 bytes")
	}
	if ref.Version < 0 {
		add(path+".version", "invalid_profile_version", "must be zero (unpinned) or positive")
	}
}

func validateStrictBlueprintNestedFields(object map[string]json.RawMessage) []TeamBlueprintFinding {
	type nestedField struct {
		path string
		raw  json.RawMessage
		dst  interface{}
	}
	fields := make([]nestedField, 0, 8)
	if raw, ok := object["lead_profile_ref"]; ok {
		fields = append(fields, nestedField{"lead_profile_ref", raw, &TeamBlueprintProfileReference{}})
	}
	if raw, ok := object["workflow_ref"]; ok {
		fields = append(fields, nestedField{"workflow_ref", raw, &TeamBlueprintWorkflowReference{}})
	}
	if raw, ok := object["skill_policy"]; ok {
		fields = append(fields, nestedField{"skill_policy", raw, &TeammateProfileSkillPolicy{}})
	}
	if raw, ok := object["tool_policy"]; ok {
		fields = append(fields, nestedField{"tool_policy", raw, &TeammateProfileToolPolicy{}})
	}
	if raw, ok := object["output_contract"]; ok {
		fields = append(fields, nestedField{"output_contract", raw, &TeammateProfileOutputContract{}})
	}
	if raw, ok := object["limits"]; ok {
		fields = append(fields, nestedField{"limits", raw, &TeamBlueprintLimits{}})
	}
	if raw, ok := object["members"]; ok {
		var members []json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil {
			return []TeamBlueprintFinding{blueprintFinding("members", "invalid_members", "must be an array of member objects")}
		}
		for index, memberRaw := range members {
			fields = append(fields, nestedField{
				path: fmt.Sprintf("members[%d]", index),
				raw:  memberRaw,
				dst:  &TeamBlueprintMember{},
			})
			var memberObject map[string]json.RawMessage
			if err := json.Unmarshal(memberRaw, &memberObject); err != nil || memberObject == nil {
				return []TeamBlueprintFinding{blueprintFinding(fmt.Sprintf("members[%d]", index), "invalid_member", "must be a JSON object")}
			}
			if profileRaw, ok := memberObject["profile_ref"]; ok {
				fields = append(fields, nestedField{
					path: fmt.Sprintf("members[%d].profile_ref", index),
					raw:  profileRaw,
					dst:  &TeamBlueprintProfileReference{},
				})
			}
		}
	}
	for _, field := range fields {
		if err := decodeStrictBlueprintJSON(field.raw, field.dst); err != nil {
			path := field.path
			code := "invalid_nested_field"
			message := "does not match the Blueprint schema"
			if strings.Contains(err.Error(), "unknown field") {
				code = "unknown_field"
				message = "contains an unknown field"
				if start := strings.Index(err.Error(), `unknown field "`); start >= 0 {
					field := strings.TrimSuffix(err.Error()[start+len(`unknown field "`):], `"`)
					if field != "" {
						path += "." + field
					}
				}
			}
			return []TeamBlueprintFinding{blueprintFinding(path, code, message)}
		}
	}
	return nil
}

func decodeStrictBlueprintJSON(raw json.RawMessage, target interface{}) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON")
		}
		return err
	}
	return nil
}

func enabledBlueprintCapacity(members []TeamBlueprintMember) int {
	capacity := 0
	for _, member := range members {
		if member.Enabled {
			capacity += member.Capacity
		}
	}
	return capacity
}

func blueprintFinding(path, code, message string) TeamBlueprintFinding {
	return TeamBlueprintFinding{Path: path, Code: code, Message: message, Severity: "error"}
}

func addBlueprintSettingsFinding(path string, err error, add func(string, string, string)) {
	var fieldErr *TeamPolicyPreferencesValidationError
	if errors.As(err, &fieldErr) && strings.TrimSpace(fieldErr.Field) != "" {
		add(fieldErr.Field, "invalid_"+path, fieldErr.Reason)
		return
	}
	add(path, "invalid_"+path, "does not match the supported structured schema")
}

func mustMarshalTeamBlueprintProfile(profile TeammateProfile) json.RawMessage {
	raw, err := json.Marshal(profile)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}
