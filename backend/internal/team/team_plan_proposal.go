package team

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// LeadPlanProposalSchemaVersion is the version of the model-facing Lead
	// planning envelope. The embedded plan uses TeamPlanSchemaVersion.
	LeadPlanProposalSchemaVersion = 1

	LeadPlanGoalDrivenWorkflowKey = "goal-driven"
	LeadPlanAdapterLLM            = "llm-lead-plan-v1"

	LeadPlanSessionPermissionModeNone = "none"

	maxLeadPlanProposalBytes      = maxTeamRunSnapshotBytes
	maxLeadPlanProposalTextLength = 4096
	maxLeadPlanProposalItems      = 64
)

var (
	ErrLeadPlanProposalInvalid        = errors.New("invalid Lead Plan proposal")
	ErrLeadPlanSessionContractInvalid = errors.New("invalid Lead Plan session contract")
)

// LeadPlanProvenance records the trusted server-side context used for one
// Lead planning call. Model-provided copies are never accepted.
type LeadPlanProvenance struct {
	RequestID            string `json:"request_id"`
	Adapter              string `json:"adapter"`
	Provider             string `json:"provider"`
	Model                string `json:"model"`
	ReasoningEffort      string `json:"reasoning_effort"`
	BaseRunVersion       int64  `json:"base_run_version"`
	BaseSnapshotChecksum string `json:"base_snapshot_checksum"`
	TemplateKey          string `json:"template_key,omitempty"`
	TemplateRevisionID   string `json:"template_revision_id,omitempty"`
	TemplateContentHash  string `json:"template_content_hash,omitempty"`
	LeadRoleName         string `json:"lead_role_name,omitempty"`
	TraceID              string `json:"trace_id,omitempty"`
}

// LeadPlanProposal is a reviewable, Run-scoped task graph proposed by the
// Team Lead. It is not a TeamRun or an execution instruction.
type LeadPlanProposal struct {
	SchemaVersion int                `json:"schema_version"`
	PlanConfig    TeamPlanConfig     `json:"plan_config"`
	Rationale     []string           `json:"rationale,omitempty"`
	Questions     []string           `json:"questions,omitempty"`
	Findings      []TeamPlanFinding  `json:"findings,omitempty"`
	Valid         bool               `json:"valid"`
	Provenance    LeadPlanProvenance `json:"provenance"`
	ContentHash   string             `json:"content_hash"`
}

// LeadPlanSessionBoundary is the negative capability contract for a planning
// call. A planning call must not create tasks, sessions, or a Run, and it must
// not inherit execution tools/skills.
type LeadPlanSessionBoundary struct {
	PermissionMode string `json:"permission_mode"`
	ToolsEnabled   bool   `json:"tools_enabled"`
	SkillsEnabled  bool   `json:"skills_enabled"`
	CanCreateRun   bool   `json:"can_create_run"`
	CanStartRun    bool   `json:"can_start_run"`
	CanWriteTasks  bool   `json:"can_write_tasks"`
}

// LeadPlanSessionRequest is the only input accepted by a Lead planning
// adapter. The adapter returns raw model text and server-built provenance.
type LeadPlanSessionRequest struct {
	Adapter         string                  `json:"adapter"`
	RequestID       string                  `json:"request_id"`
	Prompt          string                  `json:"prompt"`
	Provider        string                  `json:"provider"`
	Model           string                  `json:"model"`
	ReasoningEffort string                  `json:"reasoning_effort"`
	Boundary        LeadPlanSessionBoundary `json:"boundary"`
	Provenance      LeadPlanProvenance      `json:"provenance"`
}

type LeadPlanSessionResponse struct {
	Text       string             `json:"text"`
	Provenance LeadPlanProvenance `json:"provenance"`
}

// LeadPlanSession is a tool-free planning adapter. It must not be implemented
// by a live execution session or a legacy LeadPlanner SessionClient.
type LeadPlanSession interface {
	Generate(ctx context.Context, request LeadPlanSessionRequest) (*LeadPlanSessionResponse, error)
}

// ValidateLeadPlanSessionRequest rejects any attempt to turn planning into
// execution before a provider call is made.
func ValidateLeadPlanSessionRequest(request LeadPlanSessionRequest) error {
	if strings.TrimSpace(request.Adapter) == "" ||
		strings.TrimSpace(request.RequestID) == "" ||
		strings.TrimSpace(request.Prompt) == "" ||
		utf8.RuneCountInString(request.Prompt) > maxLeadPlanProposalTextLength*8 {
		return fmt.Errorf("%w: adapter, request_id, and a bounded prompt are required", ErrLeadPlanSessionContractInvalid)
	}
	if request.Boundary.PermissionMode != LeadPlanSessionPermissionModeNone ||
		request.Boundary.ToolsEnabled || request.Boundary.SkillsEnabled ||
		request.Boundary.CanCreateRun || request.Boundary.CanStartRun ||
		request.Boundary.CanWriteTasks {
		return fmt.Errorf("%w: planning sessions must be tool-free, skill-free, and non-executing", ErrLeadPlanSessionContractInvalid)
	}
	if request.Provenance.BaseRunVersion <= 0 || strings.TrimSpace(request.Provenance.BaseSnapshotChecksum) == "" {
		return fmt.Errorf("%w: a base Run version and snapshot checksum are required", ErrLeadPlanSessionContractInvalid)
	}
	return nil
}

func ValidateLeadPlanSessionResponse(request LeadPlanSessionRequest, response *LeadPlanSessionResponse) error {
	if response == nil || strings.TrimSpace(response.Text) == "" {
		return fmt.Errorf("%w: planning response must contain model text", ErrLeadPlanSessionContractInvalid)
	}
	if response.Provenance.RequestID != request.RequestID ||
		response.Provenance.Adapter != request.Adapter ||
		response.Provenance.BaseRunVersion != request.Provenance.BaseRunVersion ||
		response.Provenance.BaseSnapshotChecksum != request.Provenance.BaseSnapshotChecksum {
		return fmt.Errorf("%w: planning provenance does not match its request", ErrLeadPlanSessionContractInvalid)
	}
	return nil
}

// LeadPlanProposalContentHash binds the normalized plan to its Run base and
// trusted planning provenance. The model never supplies this hash.
func LeadPlanProposalContentHash(proposal LeadPlanProposal) string {
	proposal.ContentHash = ""
	raw, err := json.Marshal(struct {
		SchemaVersion int                `json:"schema_version"`
		PlanConfig    TeamPlanConfig     `json:"plan_config"`
		Rationale     []string           `json:"rationale,omitempty"`
		Questions     []string           `json:"questions,omitempty"`
		Provenance    LeadPlanProvenance `json:"provenance"`
	}{
		SchemaVersion: proposal.SchemaVersion,
		PlanConfig:    proposal.PlanConfig,
		Rationale:     proposal.Rationale,
		Questions:     proposal.Questions,
		Provenance:    proposal.Provenance,
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ParseLeadPlanProposalText parses model text into a reviewable proposal.
// The server owns schema_version, provenance, server-normalized Plan fields,
// and content_hash; model copies are discarded.
func ParseLeadPlanProposalText(
	text string,
	provenance LeadPlanProvenance,
	blueprint *TeamTemplateConfig,
	goal string,
) (json.RawMessage, LeadPlanProposal, []TeamPlanFinding) {
	raw, invalid := extractComposerProposalObject(text)
	if invalid != nil {
		return nil, LeadPlanProposal{}, []TeamPlanFinding{leadPlanFinding("proposal", invalid.Code, invalid.Message, "error")}
	}
	if err := validateNoDuplicateComposerJSONKeys(raw); err != nil {
		code := "invalid_object"
		if errors.Is(err, errComposerDuplicateJSONKey) {
			code = "duplicate_field"
		}
		return nil, LeadPlanProposal{}, []TeamPlanFinding{leadPlanFinding("proposal", code, "must contain one JSON object without duplicate fields", "error")}
	}
	var envelope struct {
		SchemaVersion int             `json:"schema_version"`
		PlanConfig    json.RawMessage `json:"plan_config"`
		Rationale     []string        `json:"rationale,omitempty"`
		Questions     []string        `json:"questions,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		path, code := "proposal", "invalid_schema"
		if field := unknownJSONField(err); field != "" {
			path, code = "proposal."+field, "unknown_field"
		}
		return nil, LeadPlanProposal{}, []TeamPlanFinding{leadPlanFinding(path, code, "must match the Lead plan proposal schema", "error")}
	}
	if envelope.SchemaVersion != 0 && envelope.SchemaVersion != LeadPlanProposalSchemaVersion {
		return nil, LeadPlanProposal{}, []TeamPlanFinding{leadPlanFinding("proposal.schema_version", "unsupported_schema_version", "must be 1", "error")}
	}
	if len(bytes.TrimSpace(envelope.PlanConfig)) == 0 || string(bytes.TrimSpace(envelope.PlanConfig)) == "null" {
		return nil, LeadPlanProposal{}, []TeamPlanFinding{leadPlanFinding("proposal.plan_config", "plan_required", "must be a JSON object", "error")}
	}
	if len(envelope.Rationale) > maxLeadPlanProposalItems || len(envelope.Questions) > maxLeadPlanProposalItems {
		return nil, LeadPlanProposal{}, []TeamPlanFinding{leadPlanFinding("proposal", "too_many_items", "rationale and questions are bounded lists", "error")}
	}

	_, planConfig, findings := normalizeLeadPlanConfig(envelope.PlanConfig, blueprint, goal)
	if len(findings) > 0 {
		return nil, LeadPlanProposal{
			SchemaVersion: LeadPlanProposalSchemaVersion,
			Rationale:     append([]string(nil), envelope.Rationale...),
			Questions:     append([]string(nil), envelope.Questions...),
			Provenance:    provenance,
		}, findings
	}
	proposal := LeadPlanProposal{
		SchemaVersion: LeadPlanProposalSchemaVersion,
		PlanConfig:    planConfig,
		Rationale:     append([]string(nil), envelope.Rationale...),
		Questions:     append([]string(nil), envelope.Questions...),
		Valid:         true,
		Provenance:    provenance,
	}
	proposal.ContentHash = LeadPlanProposalContentHash(proposal)
	proposal.Findings = ValidateLeadPlanForTemplate(planConfig, blueprint)
	for _, finding := range proposal.Findings {
		if strings.EqualFold(finding.Severity, "error") {
			proposal.Valid = false
			break
		}
	}
	// The canonical envelope is only returned when the normalized plan is
	// structurally valid and no Blueprint-level blocker was found.
	canonical, err := json.Marshal(proposal)
	if err != nil || !proposal.Valid {
		return nil, proposal, append(findings, proposal.Findings...)
	}
	return canonical, proposal, append(findings, proposal.Findings...)
}

func normalizeLeadPlanConfig(raw json.RawMessage, blueprint *TeamTemplateConfig, goal string) (json.RawMessage, TeamPlanConfig, []TeamPlanFinding) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, TeamPlanConfig{}, []TeamPlanFinding{leadPlanFinding("proposal.plan_config", "invalid_object", "must be a JSON object", "error")}
	}
	// The server owns the identity and goal fields. Model-supplied values for
	// these fields cannot redirect the proposal to another Blueprint or goal.
	object["schema_version"] = json.RawMessage(`1`)
	object["goal"] = json.RawMessage(mustJSONQuote(strings.TrimSpace(goal)))
	if blueprint != nil {
		object["template_key"] = json.RawMessage(mustJSONQuote(blueprint.TemplateKey))
	}
	object["workflow_key"] = json.RawMessage(mustJSONQuote(LeadPlanGoalDrivenWorkflowKey))
	if _, ok := object["role_assignments"]; !ok && blueprint != nil {
		object["role_assignments"] = mustJSONRaw(leadPlanRoleAssignments(blueprint))
	}
	if _, ok := object["limits"]; !ok && blueprint != nil {
		object["limits"] = mustJSONRaw(TeamPlanLimits{
			MaxTasks:        blueprint.Limits.MaxTasks,
			MaxDynamicTasks: 0,
			MaxFixCycles:    0,
			MaxReplanCycles: blueprint.Limits.MaxReplanCycles,
		})
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, TeamPlanConfig{}, []TeamPlanFinding{leadPlanFinding("proposal.plan_config", "encode_failed", "could not encode plan_config", "error")}
	}
	canonical, config, findings := ValidateTeamPlanJSON(encoded)
	if len(findings) > 0 {
		return nil, config, findings
	}
	return canonical, config, nil
}

func leadPlanRoleAssignments(blueprint *TeamTemplateConfig) []TeamPlanRoleAssignment {
	assignments := []TeamPlanRoleAssignment{{Role: "lead", MemberKey: "lead", Capacity: 1}}
	if blueprint == nil {
		return assignments
	}
	for _, member := range blueprint.Members {
		if !member.Enabled {
			continue
		}
		capacity := member.Capacity
		if capacity <= 0 {
			capacity = 1
		}
		assignments = append(assignments, TeamPlanRoleAssignment{
			Role:      member.MemberKey,
			MemberKey: member.MemberKey,
			Capacity:  capacity,
		})
	}
	return assignments
}

// ValidateLeadPlanForTemplate checks the proposal against the frozen Team
// Template roster and limits. The generic Plan schema validation has already
// run; this layer prevents a model from inventing members or exceeding limits.
func ValidateLeadPlanForTemplate(config TeamPlanConfig, blueprint *TeamTemplateConfig) []TeamPlanFinding {
	findings := make([]TeamPlanFinding, 0)
	add := func(path, code, message, severity string) {
		if len(findings) < maxTeamPlanFindings {
			findings = append(findings, leadPlanFinding(path, code, message, severity))
		}
	}
	if blueprint == nil {
		add("template", "template_unavailable", "the Run snapshot has no Team Template roster", "error")
		return findings
	}
	members := make(map[string]TeamTemplateMember, len(blueprint.Members))
	for _, member := range blueprint.Members {
		if member.Enabled {
			members[member.MemberKey] = member
		}
	}
	for index, assignment := range config.RoleAssignments {
		path := fmt.Sprintf("plan_config.role_assignments[%d]", index)
		if assignment.Role == "lead" {
			if assignment.MemberKey != "lead" || assignment.Capacity != 1 {
				add(path, "invalid_lead_assignment", "lead must map to the lead member with capacity 1", "error")
			}
			continue
		}
		member, ok := members[assignment.Role]
		if !ok {
			add(path+".role", "role_not_in_template", "role must be an enabled Team Template member", "error")
			continue
		}
		if assignment.MemberKey != assignment.Role {
			add(path+".member_key", "member_key_mismatch", "member key must match the Team Template role slot", "error")
		}
		if member.Capacity > 0 && assignment.Capacity > member.Capacity {
			add(path+".capacity", "capacity_exceeds_template", "capacity exceeds the Team Template member limit", "error")
		}
	}
	if blueprint.Limits.MaxTasks > 0 && config.Limits.MaxTasks > blueprint.Limits.MaxTasks {
		add("plan_config.limits.max_tasks", "max_tasks_exceeds_template", "max_tasks exceeds the Team Template limit", "error")
	}
	if config.Limits.MaxReplanCycles > blueprint.Limits.MaxReplanCycles {
		add("plan_config.limits.max_replan_cycles", "max_replan_cycles_exceeds_template", "max_replan_cycles exceeds the Team Template limit", "error")
	}
	hasLeadTask := false
	for _, task := range config.Tasks {
		if task.Role == "lead" || task.Assignee == "lead" {
			hasLeadTask = true
			break
		}
	}
	if !hasLeadTask {
		add("plan_config.tasks", "lead_integration_missing", "the Lead should own at least one review or integration task", "warning")
	}
	return findings
}

func leadPlanFinding(path, code, message, severity string) TeamPlanFinding {
	if strings.TrimSpace(severity) == "" {
		severity = "error"
	}
	return TeamPlanFinding{Path: path, Code: code, Message: message, Severity: severity}
}

func mustJSONQuote(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func mustJSONRaw(value interface{}) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}
