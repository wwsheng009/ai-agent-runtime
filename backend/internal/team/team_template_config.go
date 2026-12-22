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

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

const (
	TeamTemplateConfigSchemaVersion = 1
	// TeamTemplatePlanningModeWorkflow keeps the deterministic Workflow
	// compiler as the plan source.
	TeamTemplatePlanningModeWorkflow = "workflow"
	// TeamTemplatePlanningModeGoalDriven lets the Lead propose a Run-scoped
	// task graph from the goal and the frozen member roles.
	TeamTemplatePlanningModeGoalDriven = "goal_driven"
	maxTeamTemplateMembers             = 128
	maxTeamTemplateTasks               = 1000
	maxTeamTemplateReplans             = 10
)

var (
	ErrTeamTemplateConfigInvalid   = errors.New("invalid Team Template config")
	ErrTeamTemplateVersionNotFound = errors.New("Team Template version not found")
	teamTemplateKeyPattern         = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// TeamTemplateConfig is the v1 reusable organization template schema. Its
// members are role slots, not live sessions; each slot embeds its RoleSpec
// directly, while any deterministic Workflow config is embedded directly.
type TeamTemplateConfig struct {
	SchemaVersion  int                              `json:"schema_version"`
	TemplateKey    string                           `json:"template_key"`
	Name           string                           `json:"name"`
	Description    string                           `json:"description,omitempty"`
	GoalTemplate   string                           `json:"goal_template"`
	PlanningMode   string                           `json:"planning_mode,omitempty"`
	Lead           agentdef.RoleSpec                `json:"lead"`
	Members        []TeamTemplateMember             `json:"members"`
	Workflow       *TeamWorkflowConfig              `json:"workflow,omitempty"`
	Policy         json.RawMessage                  `json:"policy,omitempty"`
	Preferences    json.RawMessage                  `json:"preferences,omitempty"`
	SkillPolicy    *agentdef.RoleSpecSkillPolicy    `json:"skill_policy,omitempty"`
	ToolPolicy     *agentdef.RoleSpecToolPolicy     `json:"tool_policy,omitempty"`
	OutputContract *agentdef.RoleSpecOutputContract `json:"output_contract,omitempty"`
	Limits         TeamTemplateLimits               `json:"limits"`
}

type TeamTemplateMember struct {
	MemberKey          string            `json:"member_key"`
	DisplayName        string            `json:"display_name"`
	Role               agentdef.RoleSpec `json:"role"`
	BindingID          string            `json:"binding_id,omitempty"`
	Capacity           int               `json:"capacity"`
	TaskAssignmentMode string            `json:"task_assignment_mode,omitempty"`
	Enabled            bool              `json:"enabled"`
}

type TeamTemplateLimits struct {
	MaxTeammates    int `json:"max_teammates"`
	MaxTasks        int `json:"max_tasks"`
	MaxReplanCycles int `json:"max_replan_cycles"`
}

// TeamTemplateFinding is stable, field-addressable validation output.
type TeamTemplateFinding struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

// TeamTemplateValidationError lets persistence and HTTP adapters preserve
// structured findings while callers can still use errors.Is.
type TeamTemplateValidationError struct {
	Findings []TeamTemplateFinding
}

func (e *TeamTemplateValidationError) Error() string {
	if e == nil || len(e.Findings) == 0 {
		return ErrTeamTemplateConfigInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrTeamTemplateConfigInvalid, e.Findings[0].Path, e.Findings[0].Message)
}

func (e *TeamTemplateValidationError) Unwrap() error {
	return ErrTeamTemplateConfigInvalid
}

// TeamTemplateReferenceError preserves the exact field and reference
// problem found while resolving a Template for publication.
type TeamTemplateReferenceError struct {
	Cause    error
	Findings []TeamTemplateFinding
}

func (e *TeamTemplateReferenceError) Error() string {
	if e == nil || e.Cause == nil {
		return "Team Template reference resolution failed"
	}
	if len(e.Findings) == 0 {
		return e.Cause.Error()
	}
	return fmt.Sprintf("%s: %s: %s", e.Cause, e.Findings[0].Path, e.Findings[0].Message)
}

func (e *TeamTemplateReferenceError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// TeamTemplateValidationReport describes validation of a persisted draft.
type TeamTemplateValidationReport struct {
	TemplateID string                `json:"template_id"`
	Version    int64                 `json:"version"`
	Valid      bool                  `json:"valid"`
	Findings   []TeamTemplateFinding `json:"findings"`
}

// TeamTemplateVersion is an immutable, published Team Template revision.
type TeamTemplateVersion struct {
	ID            string          `json:"id"`
	TemplateID    string          `json:"template_id"`
	Version       int64           `json:"version"`
	SchemaVersion int             `json:"schema_version"`
	Config        json.RawMessage `json:"config"`
	ContentHash   string          `json:"content_hash"`
	CreatedBy     string          `json:"created_by"`
	CreatedAt     time.Time       `json:"created_at"`
	Published     bool            `json:"published"`
}

type TeamTemplateRevisionRequest struct {
	OwnerID         string
	WorkspaceID     string
	TemplateID      string
	ExpectedVersion int64
	CreatedBy       string
}

// TeamTemplateRevisionStore is optional so older/compatibility stores do
// not accidentally advertise template publish or immutable version support.
type TeamTemplateRevisionStore interface {
	ValidateTeamTemplate(ctx context.Context, request TeamTemplateRevisionRequest) (*TeamTemplateValidationReport, error)
	PublishTeamTemplate(ctx context.Context, request TeamTemplateRevisionRequest) (*TeamTemplate, *TeamTemplateVersion, error)
	GetTeamTemplateVersion(ctx context.Context, ownerID, workspaceID, templateID string, version int64) (*TeamTemplateVersion, error)
}

// ValidateTeamTemplateConfig strictly decodes and validates the v1 Template
// contract. It does not resolve external references; callers publishing must
// do that under the authenticated owner/workspace scope.
func ValidateTeamTemplateConfig(raw json.RawMessage) (json.RawMessage, TeamTemplateConfig, []TeamTemplateFinding) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxTeamTemplateConfigBytes {
		return nil, TeamTemplateConfig{}, []TeamTemplateFinding{templateFinding("config", "config_size_invalid", "must be a non-empty JSON object within the configured size limit")}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, TeamTemplateConfig{}, []TeamTemplateFinding{templateFinding("config", "invalid_object", "must be exactly one JSON object")}
	}
	if findings := validateStrictTemplateConfigNestedFields(object); len(findings) > 0 {
		return nil, TeamTemplateConfig{}, findings
	}
	var blueprint TeamTemplateConfig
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
		return nil, TeamTemplateConfig{}, []TeamTemplateFinding{templateFinding(path, code, "does not match the Team Template v1 schema")}
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, TeamTemplateConfig{}, []TeamTemplateFinding{templateFinding("config", "trailing_json", "must contain exactly one JSON object")}
	}
	findings := make([]TeamTemplateFinding, 0)
	add := func(path, code, message string) {
		findings = append(findings, templateFinding(path, code, message))
	}
	blueprint.TemplateKey = strings.TrimSpace(blueprint.TemplateKey)
	blueprint.Name = strings.TrimSpace(blueprint.Name)
	blueprint.Description = strings.TrimSpace(blueprint.Description)
	blueprint.GoalTemplate = strings.TrimSpace(blueprint.GoalTemplate)
	blueprint.PlanningMode = strings.ToLower(strings.TrimSpace(blueprint.PlanningMode))

	if blueprint.SchemaVersion != TeamTemplateConfigSchemaVersion {
		add("schema_version", "unsupported_schema_version", "must be 1")
	}
	if blueprint.TemplateKey == "" || len(blueprint.TemplateKey) > 64 || !teamTemplateKeyPattern.MatchString(blueprint.TemplateKey) {
		add("template_key", "invalid_template_key", "must be a lowercase kebab-case key of at most 64 bytes")
	}
	if !validRoleText(blueprint.Name, 128) || blueprint.Name == "" {
		add("name", "invalid_name", "is required and must be valid text of at most 128 characters")
	}
	if !validRoleText(blueprint.Description, 2048) {
		add("description", "invalid_description", "must be valid text of at most 2048 characters")
	}
	if blueprint.GoalTemplate == "" || !utf8.ValidString(blueprint.GoalTemplate) || utf8.RuneCountInString(blueprint.GoalTemplate) > maxTeamRunGoalLength {
		add("goal_template", "invalid_goal_template", "is required and must be valid text of at most 16384 characters")
	}
	switch blueprint.PlanningMode {
	case "", TeamTemplatePlanningModeWorkflow, TeamTemplatePlanningModeGoalDriven:
	default:
		add("planning_mode", "invalid_planning_mode", "must be workflow or goal_driven")
	}
	if blueprint.PlanningMode == TeamTemplatePlanningModeGoalDriven && blueprint.Workflow != nil {
		add("workflow", "goal_driven_workflow_conflict", "goal_driven templates must omit workflow")
	}
	normalizeTemplateRoleSpec("lead", &blueprint.Lead, add)

	if len(blueprint.Members) == 0 || len(blueprint.Members) > maxTeamTemplateMembers {
		add("members", "invalid_member_count", fmt.Sprintf("must contain between 1 and %d role slots", maxTeamTemplateMembers))
	}
	memberKeys := make(map[string]struct{}, len(blueprint.Members))
	for index := range blueprint.Members {
		member := &blueprint.Members[index]
		basePath := fmt.Sprintf("members[%d]", index)
		member.MemberKey = strings.TrimSpace(member.MemberKey)
		member.DisplayName = strings.TrimSpace(member.DisplayName)
		member.BindingID = strings.TrimSpace(member.BindingID)
		member.TaskAssignmentMode = strings.TrimSpace(member.TaskAssignmentMode)
		if member.MemberKey == "" || len(member.MemberKey) > 64 || !teamTemplateKeyPattern.MatchString(member.MemberKey) {
			add(basePath+".member_key", "invalid_member_key", "must be a lowercase kebab-case key of at most 64 bytes")
		} else if _, exists := memberKeys[member.MemberKey]; exists {
			add(basePath+".member_key", "duplicate_member_key", "must be unique within the Team Template")
		} else {
			memberKeys[member.MemberKey] = struct{}{}
		}
		if !validRoleText(member.DisplayName, 128) || member.DisplayName == "" {
			add(basePath+".display_name", "invalid_display_name", "is required and must be valid text of at most 128 characters")
		}
		normalizeTemplateRoleSpec(basePath+".role", &member.Role, add)
		if len(member.BindingID) > maxTeamResourceKeyLength {
			add(basePath+".binding_id", "invalid_binding_id", fmt.Sprintf("must be at most %d bytes", maxTeamResourceKeyLength))
		}
		if member.Capacity < 0 || member.Capacity > maxTeamTemplateMembers || (member.Enabled && member.Capacity == 0) {
			add(basePath+".capacity", "invalid_capacity", "enabled slots require capacity between 1 and 128; disabled slots may use 0")
		}
		switch member.TaskAssignmentMode {
		case "", "pinned-or-role-match", "role-match":
		default:
			add(basePath+".task_assignment_mode", "invalid_task_assignment_mode", "must be pinned-or-role-match or role-match")
		}
	}

	if blueprint.Workflow != nil {
		rawWorkflow, err := json.Marshal(blueprint.Workflow)
		if err != nil {
			add("workflow", "invalid_workflow", "could not normalize the embedded Workflow configuration")
		} else {
			_, normalizedWorkflow, workflowFindings := ValidateTeamWorkflowJSON(rawWorkflow)
			for _, finding := range workflowFindings {
				add("workflow."+finding.Path, finding.Code, finding.Message)
			}
			if len(workflowFindings) == 0 {
				blueprint.Workflow = &normalizedWorkflow
			}
		}
	}
	if blueprint.Limits.MaxTeammates < 1 || blueprint.Limits.MaxTeammates > maxTeamTemplateMembers {
		add("limits.max_teammates", "invalid_max_teammates", fmt.Sprintf("must be between 1 and %d", maxTeamTemplateMembers))
	}
	if blueprint.Limits.MaxTasks < 1 || blueprint.Limits.MaxTasks > maxTeamTemplateTasks {
		add("limits.max_tasks", "invalid_max_tasks", fmt.Sprintf("must be between 1 and %d", maxTeamTemplateTasks))
	}
	if blueprint.Limits.MaxReplanCycles < 0 || blueprint.Limits.MaxReplanCycles > maxTeamTemplateReplans {
		add("limits.max_replan_cycles", "invalid_max_replan_cycles", fmt.Sprintf("must be between 0 and %d", maxTeamTemplateReplans))
	}
	if blueprint.Limits.MaxTeammates < enabledTemplateCapacity(blueprint.Members) {
		add("limits.max_teammates", "max_teammates_below_enabled_capacity", "cannot be lower than the combined capacity of enabled role slots")
	}

	if len(blueprint.Policy) > 0 {
		normalized, err := NormalizeTeamPolicyJSON(blueprint.Policy)
		if err != nil {
			addTemplateSettingsFinding("policy", err, add)
		} else {
			blueprint.Policy = normalized
		}
	}
	if len(blueprint.Preferences) > 0 {
		normalized, err := NormalizeTeamPreferencesJSON(blueprint.Preferences)
		if err != nil {
			addTemplateSettingsFinding("preferences", err, add)
		} else {
			blueprint.Preferences = normalized
		}
	}
	if blueprint.SkillPolicy != nil || blueprint.ToolPolicy != nil || blueprint.OutputContract != nil {
		policyRole := agentdef.RoleSpec{
			SchemaVersion:  agentdef.RoleSpecSchemaVersion,
			Name:           "Team Template policy",
			SkillPolicy:    blueprint.SkillPolicy,
			ToolPolicy:     blueprint.ToolPolicy,
			OutputContract: blueprint.OutputContract,
		}
		normalized, err := agentdef.NormalizeRoleSpec(policyRole)
		if err != nil {
			var fieldErr *agentdef.RoleSpecValidationError
			if errors.As(err, &fieldErr) {
				add("policy."+fieldErr.Field, "invalid_role_policy", fieldErr.Reason)
			} else {
				add("skill_policy", "invalid_role_policy", "skill, tool, or output policy is invalid")
			}
		} else {
			blueprint.SkillPolicy = normalized.SkillPolicy
			blueprint.ToolPolicy = normalized.ToolPolicy
			blueprint.OutputContract = normalized.OutputContract
		}
	}

	if len(findings) > 0 {
		return nil, blueprint, findings
	}
	canonical, err := json.Marshal(blueprint)
	if err != nil {
		return nil, blueprint, []TeamTemplateFinding{templateFinding("config", "encode_failed", "could not normalize the Template configuration")}
	}
	if len(canonical) > maxTeamTemplateConfigBytes {
		return nil, blueprint, []TeamTemplateFinding{templateFinding("config", "config_size_invalid", "normalized Team Template exceeds the configured size limit")}
	}
	return canonical, blueprint, findings
}

func normalizeTemplateRoleSpec(path string, role *agentdef.RoleSpec, add func(string, string, string)) {
	normalized, err := agentdef.NormalizeRoleSpec(*role)
	if err != nil {
		var fieldErr *agentdef.RoleSpecValidationError
		if errors.As(err, &fieldErr) && strings.TrimSpace(fieldErr.Field) != "" {
			add(path+"."+fieldErr.Field, "invalid_role", fieldErr.Reason)
		} else {
			add(path, "invalid_role", "does not match the embedded RoleSpec schema")
		}
		return
	}
	*role = normalized
}

func validateStrictTemplateConfigNestedFields(object map[string]json.RawMessage) []TeamTemplateFinding {
	type nestedField struct {
		path string
		raw  json.RawMessage
		dst  interface{}
	}
	fields := make([]nestedField, 0, 9)
	if raw, ok := object["lead"]; ok {
		fields = append(fields, nestedField{"lead", raw, &agentdef.RoleSpec{}})
	}
	if raw, ok := object["workflow"]; ok {
		fields = append(fields, nestedField{"workflow", raw, &TeamWorkflowConfig{}})
	}
	if raw, ok := object["skill_policy"]; ok {
		fields = append(fields, nestedField{"skill_policy", raw, &agentdef.RoleSpecSkillPolicy{}})
	}
	if raw, ok := object["tool_policy"]; ok {
		fields = append(fields, nestedField{"tool_policy", raw, &agentdef.RoleSpecToolPolicy{}})
	}
	if raw, ok := object["output_contract"]; ok {
		fields = append(fields, nestedField{"output_contract", raw, &agentdef.RoleSpecOutputContract{}})
	}
	if raw, ok := object["limits"]; ok {
		fields = append(fields, nestedField{"limits", raw, &TeamTemplateLimits{}})
	}
	if raw, ok := object["members"]; ok {
		var members []json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil {
			return []TeamTemplateFinding{templateFinding("members", "invalid_members", "must be an array of member objects")}
		}
		for index, memberRaw := range members {
			fields = append(fields, nestedField{
				path: fmt.Sprintf("members[%d]", index),
				raw:  memberRaw,
				dst:  &TeamTemplateMember{},
			})
			var memberObject map[string]json.RawMessage
			if err := json.Unmarshal(memberRaw, &memberObject); err != nil || memberObject == nil {
				return []TeamTemplateFinding{templateFinding(fmt.Sprintf("members[%d]", index), "invalid_member", "must be a JSON object")}
			}
			if roleRaw, ok := memberObject["role"]; ok {
				fields = append(fields, nestedField{
					path: fmt.Sprintf("members[%d].role", index),
					raw:  roleRaw,
					dst:  &agentdef.RoleSpec{},
				})
			}
		}
	}
	for _, field := range fields {
		if err := decodeStrictTemplateConfigJSON(field.raw, field.dst); err != nil {
			path := field.path
			code := "invalid_nested_field"
			message := "does not match the Template schema"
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
			return []TeamTemplateFinding{templateFinding(path, code, message)}
		}
	}
	return nil
}

func decodeStrictTemplateConfigJSON(raw json.RawMessage, target interface{}) error {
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

func enabledTemplateCapacity(members []TeamTemplateMember) int {
	capacity := 0
	for _, member := range members {
		if member.Enabled {
			capacity += member.Capacity
		}
	}
	return capacity
}

func templateFinding(path, code, message string) TeamTemplateFinding {
	return TeamTemplateFinding{Path: path, Code: code, Message: message, Severity: "error"}
}

func addTemplateSettingsFinding(path string, err error, add func(string, string, string)) {
	var fieldErr *TeamPolicyPreferencesValidationError
	if errors.As(err, &fieldErr) && strings.TrimSpace(fieldErr.Field) != "" {
		add(fieldErr.Field, "invalid_"+path, fieldErr.Reason)
		return
	}
	add(path, "invalid_"+path, "does not match the supported structured schema")
}
