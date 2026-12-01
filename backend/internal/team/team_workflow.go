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
	TeamWorkflowSchemaVersion = 1

	TeamWorkflowStatusDraft     = "draft"
	TeamWorkflowStatusPublished = "published"
	TeamWorkflowStatusArchived  = "archived"

	maxTeamWorkflowPhases       = 32
	maxTeamWorkflowTasks        = 500
	maxTeamWorkflowFixCycles    = 10
	maxTeamWorkflowDynamicTasks = 1000
)

var (
	ErrTeamWorkflowNotFound        = errors.New("Team Workflow not found")
	ErrTeamWorkflowVersionConflict = errors.New("Team Workflow version conflict")
	ErrTeamWorkflowVersionNotFound = errors.New("Team Workflow version not found")
	ErrTeamWorkflowKeyConflict     = errors.New("Team Workflow key already exists")
	ErrTeamWorkflowArchived        = errors.New("Team Workflow is archived")
	ErrTeamWorkflowInvalid         = errors.New("invalid Team Workflow")
	ErrTeamWorkflowUnresolved      = errors.New("Team Workflow reference is unresolved")
	ErrTeamWorkflowNotPublished    = errors.New("Team Workflow version is not published")

	teamWorkflowReferencePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*\.[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// TeamWorkflow is the mutable owner/workspace-scoped registry entry. Its
// canonical workflow definition is stored in immutable TeamWorkflowVersion
// rows, while this record holds the active draft and published-version pointer.
type TeamWorkflow struct {
	ID               string     `json:"id"`
	OwnerID          string     `json:"owner_id"`
	WorkspaceID      string     `json:"workspace_id"`
	WorkflowKey      string     `json:"workflow_key"`
	Name             string     `json:"name"`
	Description      string     `json:"description,omitempty"`
	Status           string     `json:"status"`
	LatestVersion    int64      `json:"latest_version"`
	PublishedVersion int64      `json:"published_version,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	ArchivedAt       *time.Time `json:"archived_at,omitempty"`
}

type TeamWorkflowVersion struct {
	ID            string          `json:"id"`
	WorkflowID    string          `json:"workflow_id"`
	Version       int64           `json:"version"`
	SchemaVersion int             `json:"schema_version"`
	Config        json.RawMessage `json:"config"`
	ContentHash   string          `json:"content_hash"`
	CreatedBy     string          `json:"created_by"`
	CreatedAt     time.Time       `json:"created_at"`
	Published     bool            `json:"published"`
}

type TeamWorkflowPhase struct {
	PhaseKey      string                     `json:"phase_key"`
	Name          string                     `json:"name"`
	TaskTemplates []TeamWorkflowTaskTemplate `json:"task_templates"`
	Gate          *TeamWorkflowGate          `json:"gate,omitempty"`
}

type TeamWorkflowTaskTemplate struct {
	TaskKey      string   `json:"task_key"`
	Role         string   `json:"role"`
	GoalTemplate string   `json:"goal_template"`
	Deliverables []string `json:"deliverables,omitempty"`
	DependsOn    []string `json:"depends_on,omitempty"`
	Required     bool     `json:"required"`
}

// TeamWorkflowGate is deliberately an enum-like contract. Condition is not
// evaluated as an expression; the validator accepts only the documented fixed
// verdict predicates.
type TeamWorkflowGate struct {
	GateKey      string `json:"gate_key"`
	Condition    string `json:"condition"`
	OnFail       string `json:"on_fail"`
	ReviewerRole string `json:"reviewer_role,omitempty"`
}

type TeamWorkflowLimits struct {
	MaxFixCycles    int `json:"max_fix_cycles"`
	MaxDynamicTasks int `json:"max_dynamic_tasks"`
}

type TeamWorkflowConfig struct {
	SchemaVersion int                 `json:"schema_version"`
	WorkflowKey   string              `json:"workflow_key"`
	Name          string              `json:"name"`
	Description   string              `json:"description,omitempty"`
	Phases        []TeamWorkflowPhase `json:"phases"`
	Limits        TeamWorkflowLimits  `json:"limits"`
}

type TeamWorkflowFinding struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

type TeamWorkflowValidationError struct {
	Findings []TeamWorkflowFinding
}

func (e *TeamWorkflowValidationError) Error() string {
	if e == nil || len(e.Findings) == 0 {
		return ErrTeamWorkflowInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrTeamWorkflowInvalid, e.Findings[0].Path, e.Findings[0].Message)
}

func (e *TeamWorkflowValidationError) Unwrap() error { return ErrTeamWorkflowInvalid }

type TeamWorkflowCreateRequest struct {
	OwnerID     string
	WorkspaceID string
	CreatedBy   string
	Config      json.RawMessage
}

type TeamWorkflowUpdateRequest struct {
	ID              string
	OwnerID         string
	WorkspaceID     string
	ExpectedVersion int64
	CreatedBy       string
	Config          json.RawMessage
}

type TeamWorkflowPublishRequest struct {
	ID              string
	OwnerID         string
	WorkspaceID     string
	ExpectedVersion int64
	Version         int64
}

type TeamWorkflowArchiveRequest struct {
	ID          string
	OwnerID     string
	WorkspaceID string
}

type TeamWorkflowCloneRequest struct {
	ID            string
	OwnerID       string
	WorkspaceID   string
	CreatedBy     string
	WorkflowKey   string
	Name          string
	Description   string
	SourceVersion int64
}

// TeamWorkflowRegistry is additive so compatibility Team stores do not
// implicitly advertise Workflow support.
type TeamWorkflowRegistry interface {
	CreateTeamWorkflow(context.Context, TeamWorkflowCreateRequest) (*TeamWorkflow, error)
	GetTeamWorkflow(context.Context, string, string, string) (*TeamWorkflow, error)
	GetTeamWorkflowByKey(context.Context, string, string, string) (*TeamWorkflow, error)
	ListTeamWorkflows(context.Context, string, string, string, int) ([]TeamWorkflow, error)
	ListTeamWorkflowVersions(context.Context, string, string, string) ([]TeamWorkflowVersion, error)
	GetTeamWorkflowVersion(context.Context, string, string, string, int64) (*TeamWorkflowVersion, error)
	UpdateTeamWorkflow(context.Context, TeamWorkflowUpdateRequest) (*TeamWorkflow, error)
	PublishTeamWorkflow(context.Context, TeamWorkflowPublishRequest) (*TeamWorkflow, error)
	ArchiveTeamWorkflow(context.Context, TeamWorkflowArchiveRequest) error
	CloneTeamWorkflow(context.Context, TeamWorkflowCloneRequest) (*TeamWorkflow, error)
}

type TeamWorkflowResolvedReference struct {
	Path        string          `json:"path"`
	WorkflowKey string          `json:"workflow_key"`
	WorkflowID  string          `json:"workflow_id"`
	VersionID   string          `json:"version_id"`
	Version     int64           `json:"version"`
	ContentHash string          `json:"content_hash"`
	Config      json.RawMessage `json:"config"`
}

func ValidateTeamWorkflowJSON(raw json.RawMessage) (json.RawMessage, TeamWorkflowConfig, []TeamWorkflowFinding) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxTeamDefinitionConfigBytes {
		return nil, TeamWorkflowConfig{}, []TeamWorkflowFinding{workflowFinding("config", "config_size_invalid", "must be a non-empty JSON object within the configured size limit")}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, TeamWorkflowConfig{}, []TeamWorkflowFinding{workflowFinding("config", "invalid_object", "must be exactly one JSON object")}
	}
	var config TeamWorkflowConfig
	if err := decodeStrictTeamWorkflowJSON(raw, &config); err != nil {
		path, code := "config", "invalid_schema"
		if field := unknownJSONField(err); field != "" {
			path, code = "config."+field, "unknown_field"
		}
		return nil, TeamWorkflowConfig{}, []TeamWorkflowFinding{workflowFinding(path, code, "does not match the Team Workflow v1 schema")}
	}
	findings := validateTeamWorkflowConfig(&config)
	if len(findings) > 0 {
		return nil, config, findings
	}
	canonical, err := json.Marshal(config)
	if err != nil {
		return nil, config, []TeamWorkflowFinding{workflowFinding("config", "encode_failed", "could not normalize the Workflow configuration")}
	}
	if len(canonical) > maxTeamDefinitionConfigBytes {
		return nil, config, []TeamWorkflowFinding{workflowFinding("config", "config_size_invalid", "normalized Workflow exceeds the configured size limit")}
	}
	return canonical, config, nil
}

func validateTeamWorkflowConfig(config *TeamWorkflowConfig) []TeamWorkflowFinding {
	findings := make([]TeamWorkflowFinding, 0)
	add := func(path, code, message string) { findings = append(findings, workflowFinding(path, code, message)) }

	config.WorkflowKey = strings.TrimSpace(config.WorkflowKey)
	config.Name = strings.TrimSpace(config.Name)
	config.Description = strings.TrimSpace(config.Description)
	if config.SchemaVersion != TeamWorkflowSchemaVersion {
		add("schema_version", "unsupported_schema_version", "must be 1")
	}
	if !teamBlueprintKeyPattern.MatchString(config.WorkflowKey) || len(config.WorkflowKey) > 64 {
		add("workflow_key", "invalid_workflow_key", "must be a lowercase kebab-case key of at most 64 bytes")
	}
	if config.Name == "" || !validProfileText(config.Name, 128) {
		add("name", "invalid_name", "is required and must be valid text of at most 128 characters")
	}
	if !validProfileText(config.Description, 2048) {
		add("description", "invalid_description", "must be valid text of at most 2048 characters")
	}
	if len(config.Phases) == 0 || len(config.Phases) > maxTeamWorkflowPhases {
		add("phases", "invalid_phase_count", fmt.Sprintf("must contain between 1 and %d phases", maxTeamWorkflowPhases))
	}

	phaseKeys := make(map[string]struct{}, len(config.Phases))
	taskIDs := make(map[string]struct{})
	taskCount := 0
	gateKeys := make(map[string]struct{})
	for phaseIndex := range config.Phases {
		phase := &config.Phases[phaseIndex]
		base := fmt.Sprintf("phases[%d]", phaseIndex)
		phase.PhaseKey = strings.TrimSpace(phase.PhaseKey)
		phase.Name = strings.TrimSpace(phase.Name)
		if !teamBlueprintKeyPattern.MatchString(phase.PhaseKey) || len(phase.PhaseKey) > 64 {
			add(base+".phase_key", "invalid_phase_key", "must be a lowercase kebab-case key of at most 64 bytes")
		} else if _, exists := phaseKeys[phase.PhaseKey]; exists {
			add(base+".phase_key", "duplicate_phase_key", "must be unique within the Workflow")
		} else {
			phaseKeys[phase.PhaseKey] = struct{}{}
		}
		if phase.Name == "" || !validProfileText(phase.Name, 128) {
			add(base+".name", "invalid_phase_name", "is required and must be valid text of at most 128 characters")
		}
		if len(phase.TaskTemplates) == 0 {
			add(base+".task_templates", "empty_task_templates", "each phase must define at least one task template")
		}
		for taskIndex := range phase.TaskTemplates {
			task := &phase.TaskTemplates[taskIndex]
			taskBase := fmt.Sprintf("%s.task_templates[%d]", base, taskIndex)
			task.TaskKey = strings.TrimSpace(task.TaskKey)
			task.Role = strings.TrimSpace(task.Role)
			task.GoalTemplate = strings.TrimSpace(task.GoalTemplate)
			if !teamBlueprintKeyPattern.MatchString(task.TaskKey) || len(task.TaskKey) > 64 {
				add(taskBase+".task_key", "invalid_task_key", "must be a lowercase kebab-case key of at most 64 bytes")
			} else {
				id := phase.PhaseKey + "." + task.TaskKey
				if _, exists := taskIDs[id]; exists {
					add(taskBase+".task_key", "duplicate_task_key", "must be unique within its phase")
				} else {
					taskIDs[id] = struct{}{}
				}
			}
			if task.Role != "lead" && (!teamBlueprintKeyPattern.MatchString(task.Role) || len(task.Role) > 64) {
				add(taskBase+".role", "invalid_role", "must be lead or a lowercase kebab-case role slot key")
			}
			if task.GoalTemplate == "" || !utf8.ValidString(task.GoalTemplate) || utf8.RuneCountInString(task.GoalTemplate) > maxTeamRunGoalLength {
				add(taskBase+".goal_template", "invalid_goal_template", "is required and must be valid text of at most 16384 characters")
			}
			if len(task.Deliverables) > 64 {
				add(taskBase+".deliverables", "too_many_deliverables", "must contain at most 64 entries")
			}
			deliverables := make(map[string]struct{}, len(task.Deliverables))
			for itemIndex, deliverable := range task.Deliverables {
				deliverable = strings.TrimSpace(deliverable)
				task.Deliverables[itemIndex] = deliverable
				if deliverable == "" || !validProfileText(deliverable, 128) {
					add(fmt.Sprintf("%s.deliverables[%d]", taskBase, itemIndex), "invalid_deliverable", "must be valid text of at most 128 characters")
				} else if _, exists := deliverables[deliverable]; exists {
					add(fmt.Sprintf("%s.deliverables[%d]", taskBase, itemIndex), "duplicate_deliverable", "must be unique within a task template")
				} else {
					deliverables[deliverable] = struct{}{}
				}
			}
			if len(task.DependsOn) > maxTeamWorkflowTasks {
				add(taskBase+".depends_on", "too_many_dependencies", "exceeds the supported dependency limit")
			}
			for dependencyIndex, dependency := range task.DependsOn {
				dependency = strings.TrimSpace(dependency)
				task.DependsOn[dependencyIndex] = dependency
				if !teamWorkflowReferencePattern.MatchString(dependency) {
					add(fmt.Sprintf("%s.depends_on[%d]", taskBase, dependencyIndex), "invalid_dependency", "must use phase_key.task_key syntax")
				}
			}
			taskCount++
		}
		if phase.Gate != nil {
			gate := phase.Gate
			gate.GateKey = strings.TrimSpace(gate.GateKey)
			gate.Condition = strings.TrimSpace(gate.Condition)
			gate.OnFail = strings.TrimSpace(gate.OnFail)
			gate.ReviewerRole = strings.TrimSpace(gate.ReviewerRole)
			if !teamBlueprintKeyPattern.MatchString(gate.GateKey) || len(gate.GateKey) > 64 {
				add(base+".gate.gate_key", "invalid_gate_key", "must be a lowercase kebab-case key of at most 64 bytes")
			} else if _, exists := gateKeys[gate.GateKey]; exists {
				add(base+".gate.gate_key", "duplicate_gate_key", "must be unique within the Workflow")
			} else {
				gateKeys[gate.GateKey] = struct{}{}
			}
			switch gate.Condition {
			case "review_verdict == approved", "review_verdict == changes_requested", "review_verdict == blocked":
			default:
				add(base+".gate.condition", "unsupported_gate_condition", "must use a supported review verdict condition")
			}
			if gate.OnFail != "bounded_fix_cycle" {
				add(base+".gate.on_fail", "unsupported_gate_action", "must be bounded_fix_cycle")
			}
			if gate.ReviewerRole != "" && gate.ReviewerRole != "lead" &&
				(!teamBlueprintKeyPattern.MatchString(gate.ReviewerRole) || len(gate.ReviewerRole) > 64) {
				add(base+".gate.reviewer_role", "invalid_reviewer_role", "must be lead or a lowercase kebab-case role slot key")
			}
		}
	}
	if taskCount > maxTeamWorkflowTasks {
		add("phases", "too_many_tasks", fmt.Sprintf("must contain at most %d task templates", maxTeamWorkflowTasks))
	}
	if config.Limits.MaxFixCycles < 0 || config.Limits.MaxFixCycles > maxTeamWorkflowFixCycles {
		add("limits.max_fix_cycles", "invalid_max_fix_cycles", fmt.Sprintf("must be between 0 and %d", maxTeamWorkflowFixCycles))
	}
	if config.Limits.MaxDynamicTasks < 0 || config.Limits.MaxDynamicTasks > maxTeamWorkflowDynamicTasks {
		add("limits.max_dynamic_tasks", "invalid_max_dynamic_tasks", fmt.Sprintf("must be between 0 and %d", maxTeamWorkflowDynamicTasks))
	}
	for phaseIndex, phase := range config.Phases {
		for taskIndex, task := range phase.TaskTemplates {
			taskID := phase.PhaseKey + "." + task.TaskKey
			seen := make(map[string]struct{}, len(task.DependsOn))
			for dependencyIndex, dependency := range task.DependsOn {
				if _, duplicate := seen[dependency]; duplicate {
					add(fmt.Sprintf("phases[%d].task_templates[%d].depends_on[%d]", phaseIndex, taskIndex, dependencyIndex),
						"duplicate_dependency", "must not contain duplicate dependencies")
				}
				seen[dependency] = struct{}{}
				if dependency == taskID {
					add(fmt.Sprintf("phases[%d].task_templates[%d].depends_on[%d]", phaseIndex, taskIndex, dependencyIndex),
						"self_dependency", "a task template cannot depend on itself")
					continue
				}
				if _, exists := taskIDs[dependency]; !exists {
					add(fmt.Sprintf("phases[%d].task_templates[%d].depends_on[%d]", phaseIndex, taskIndex, dependencyIndex),
						"unknown_dependency", "references a task template that does not exist")
				}
			}
		}
	}
	if cycle := teamWorkflowDependencyCycle(config); len(cycle) > 0 {
		add("phases", "dependency_cycle", "task template dependencies must form a directed acyclic graph")
	}
	for _, phase := range config.Phases {
		if phase.Gate != nil && phase.Gate.OnFail == "bounded_fix_cycle" && config.Limits.MaxFixCycles == 0 {
			add("limits.max_fix_cycles", "gate_requires_fix_cycle", "must be positive when a Workflow gate uses bounded_fix_cycle")
			break
		}
	}
	return findings
}

func teamWorkflowDependencyCycle(config *TeamWorkflowConfig) []string {
	graph := make(map[string][]string)
	for _, phase := range config.Phases {
		for _, task := range phase.TaskTemplates {
			id := phase.PhaseKey + "." + task.TaskKey
			for _, dependency := range task.DependsOn {
				if _, exists := graph[dependency]; exists {
					graph[id] = append(graph[id], dependency)
				} else {
					graph[id] = append(graph[id], dependency)
				}
			}
			if _, ok := graph[id]; !ok {
				graph[id] = nil
			}
		}
	}
	state := make(map[string]uint8, len(graph))
	var visit func(string) bool
	visit = func(node string) bool {
		switch state[node] {
		case 1:
			return true
		case 2:
			return false
		}
		state[node] = 1
		for _, dependency := range graph[node] {
			if _, exists := graph[dependency]; !exists {
				continue
			}
			if visit(dependency) {
				return true
			}
		}
		state[node] = 2
		return false
	}
	for node := range graph {
		if visit(node) {
			return []string{node}
		}
	}
	return nil
}

func decodeStrictTeamWorkflowJSON(raw json.RawMessage, target interface{}) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("trailing JSON")
	}
	return nil
}

func unknownJSONField(err error) string {
	if err == nil {
		return ""
	}
	const marker = `unknown field "`
	message := err.Error()
	start := strings.Index(message, marker)
	if start < 0 {
		return ""
	}
	return strings.TrimSuffix(message[start+len(marker):], `"`)
}

func workflowFinding(path, code, message string) TeamWorkflowFinding {
	return TeamWorkflowFinding{Path: path, Code: code, Message: message, Severity: "error"}
}
