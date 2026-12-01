package team

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	TeamPlanSchemaVersion  = 1
	TeamPlanStatusCompiled = "compiled"

	maxTeamPlanTasks             = 1000
	maxTeamPlanDynamicTasks      = 1000
	maxTeamPlanFixCycles         = 10
	maxTeamPlanReplanCycles      = 10
	maxTeamPlanRoleAssignments   = maxTeamBlueprintMembers + 1
	maxTeamPlanGates             = maxTeamWorkflowPhases
	maxTeamPlanAcceptanceLength  = 4096
	maxTeamPlanTaskIDLength      = 129
	maxTeamPlanPathLength        = 4096
	maxTeamPlanRevisionListLimit = 500
	maxTeamPlanRequestKeyLength  = maxTeamResourceKeyLength
	maxTeamPlanContentBytes      = maxTeamRunSnapshotBytes
	maxTeamPlanFindings          = 256
)

var (
	ErrTeamPlanNotFound            = errors.New("Team Plan not found")
	ErrTeamPlanRevisionNotFound    = errors.New("Team Plan revision not found")
	ErrTeamPlanVersionConflict     = errors.New("Team Plan version conflict")
	ErrTeamPlanIdempotencyConflict = errors.New("Team Plan idempotency key conflicts with another request")
	ErrTeamPlanInvalid             = errors.New("invalid Team Plan")
	ErrTeamPlanBlueprintNotFound   = errors.New("Team Blueprint revision not found")
	ErrTeamPlanWorkflowUnresolved  = errors.New("Team Workflow revision is unresolved")
	ErrTeamPlanRoleUnavailable     = errors.New("Team Plan role slot is unavailable")
	ErrTeamPlanBlueprintArchived   = errors.New("Team Blueprint is archived")
	teamPlanTaskIDPattern          = teamWorkflowReferencePattern
)

// TeamPlan is the mutable registry projection for a compiled plan. The
// executable graph itself lives in immutable TeamPlanRevision rows.
//
// A Plan is intentionally not a runtime Team or Task record. It contains no
// leases, attempts, sessions, status transitions, or execution results. Those
// remain owned by the existing Team execution kernel.
type TeamPlan struct {
	ID                    string    `json:"id"`
	OwnerID               string    `json:"owner_id"`
	WorkspaceID           string    `json:"workspace_id"`
	BlueprintDefinitionID string    `json:"blueprint_definition_id"`
	BlueprintVersion      int64     `json:"blueprint_version"`
	Goal                  string    `json:"goal"`
	Status                string    `json:"status"`
	LatestRevision        int64     `json:"latest_revision"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// TeamPlanRevision is an immutable compiled Task Graph snapshot. The
// blueprint, profile, and workflow references are copied into the revision so
// a later draft edit cannot change the meaning of an already compiled plan.
type TeamPlanRevision struct {
	ID                    string                                  `json:"id"`
	PlanID                string                                  `json:"plan_id"`
	Revision              int64                                   `json:"revision"`
	SchemaVersion         int                                     `json:"schema_version"`
	BlueprintDefinitionID string                                  `json:"blueprint_definition_id"`
	BlueprintVersion      int64                                   `json:"blueprint_version"`
	BlueprintRevisionID   string                                  `json:"blueprint_revision_id"`
	BlueprintContentHash  string                                  `json:"blueprint_content_hash"`
	ResolvedProfiles      []TeamBlueprintResolvedProfileReference `json:"resolved_profiles"`
	ResolvedWorkflow      *TeamWorkflowResolvedReference          `json:"resolved_workflow"`
	Config                json.RawMessage                         `json:"config"`
	ContentHash           string                                  `json:"content_hash"`
	CreatedBy             string                                  `json:"created_by"`
	CreatedAt             time.Time                               `json:"created_at"`
	Compiled              bool                                    `json:"compiled"`
}

// TeamPlanRoleAssignment records the logical role-slot resolution performed
// by the compiler. It deliberately contains no runtime session identifier.
type TeamPlanRoleAssignment struct {
	Role      string `json:"role"`
	MemberKey string `json:"member_key"`
	Capacity  int    `json:"capacity"`
}

// TeamPlanTask is the normalized, inspectable task input that can later be
// projected to the existing Team Task Graph. Dependencies use stable plan task
// IDs such as "implementation.implement".
type TeamPlanTask struct {
	ID                  string   `json:"id"`
	TaskKey             string   `json:"task_key"`
	PhaseKey            string   `json:"phase_key"`
	PhaseName           string   `json:"phase_name"`
	Kind                string   `json:"kind,omitempty"`
	GateKey             string   `json:"gate_key,omitempty"`
	Role                string   `json:"role"`
	Assignee            string   `json:"assignee"`
	Goal                string   `json:"goal"`
	DependsOn           []string `json:"depends_on,omitempty"`
	Deliverables        []string `json:"deliverables,omitempty"`
	AcceptanceCondition string   `json:"acceptance_condition,omitempty"`
	Required            bool     `json:"required"`
	Priority            int      `json:"priority"`
	ReadPaths           []string `json:"read_paths,omitempty"`
	WritePaths          []string `json:"write_paths,omitempty"`
}

// TeamPlanGate preserves the fixed Workflow gate contract and binds it to a
// generated review task. Condition evaluation remains enum-based; there is no
// arbitrary expression evaluator.
type TeamPlanGate struct {
	PhaseKey     string   `json:"phase_key"`
	GateKey      string   `json:"gate_key"`
	Condition    string   `json:"condition"`
	OnFail       string   `json:"on_fail"`
	TaskIDs      []string `json:"task_ids,omitempty"`
	ReviewerRole string   `json:"reviewer_role,omitempty"`
	ReviewTaskID string   `json:"review_task_id,omitempty"`
}

type TeamPlanLimits struct {
	MaxTasks        int `json:"max_tasks"`
	MaxDynamicTasks int `json:"max_dynamic_tasks"`
	MaxFixCycles    int `json:"max_fix_cycles"`
	MaxReplanCycles int `json:"max_replan_cycles"`
}

// TeamPlanConfig is the canonical compiled Plan/Task Graph v1 payload.
type TeamPlanConfig struct {
	SchemaVersion   int                      `json:"schema_version"`
	Goal            string                   `json:"goal"`
	BlueprintKey    string                   `json:"blueprint_key"`
	WorkflowKey     string                   `json:"workflow_key"`
	RoleAssignments []TeamPlanRoleAssignment `json:"role_assignments"`
	Tasks           []TeamPlanTask           `json:"tasks"`
	Gates           []TeamPlanGate           `json:"gates,omitempty"`
	Limits          TeamPlanLimits           `json:"limits"`
}

type TeamPlanFinding struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

type TeamPlanValidationError struct {
	Findings []TeamPlanFinding
}

func (e *TeamPlanValidationError) Error() string {
	if e == nil || len(e.Findings) == 0 {
		return ErrTeamPlanInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrTeamPlanInvalid, e.Findings[0].Path, e.Findings[0].Message)
}

func (e *TeamPlanValidationError) Unwrap() error {
	return ErrTeamPlanInvalid
}

// TeamPlanCompileRequest is the trusted, owner/workspace-scoped input for a
// deterministic compile. BlueprintVersion must identify an immutable
// TeamDefinitionVersion row. PlanID/ExpectedRevision are used to append a
// newer candidate revision to an existing plan; leaving PlanID empty creates a
// new plan. IdempotencyKey is mandatory so transport retries cannot append
// duplicate graph revisions.
type TeamPlanCompileRequest struct {
	OwnerID          string
	WorkspaceID      string
	BlueprintID      string
	BlueprintVersion int64
	PlanID           string
	ExpectedRevision int64
	Goal             string
	IdempotencyKey   string
	CreatedBy        string
}

type TeamPlanRegistry interface {
	CompileTeamPlan(context.Context, TeamPlanCompileRequest) (*TeamPlan, *TeamPlanRevision, error)
	GetTeamPlan(context.Context, string, string, string) (*TeamPlan, error)
	ListTeamPlans(context.Context, string, string, string, int) ([]TeamPlan, error)
	GetTeamPlanRevision(context.Context, string, string, string, int64) (*TeamPlanRevision, error)
	ListTeamPlanRevisions(context.Context, string, string, string) ([]TeamPlanRevision, error)
}

// TeamPlanCompilation is the pure compiler result used by both tests and the
// SQLite registry. It carries all immutable source references needed by the
// persistence layer but performs no execution-store writes.
type TeamPlanCompilation struct {
	Config                TeamPlanConfig
	Canonical             json.RawMessage
	ContentHash           string
	BlueprintDefinitionID string
	BlueprintVersion      int64
	BlueprintRevisionID   string
	BlueprintContentHash  string
	ResolvedProfiles      []TeamBlueprintResolvedProfileReference
	ResolvedWorkflow      *TeamWorkflowResolvedReference
}

// CompileTeamPlanFromBlueprint compiles a published Blueprint revision and its
// resolved Workflow snapshot into a deterministic, structured Task Graph.
// The function intentionally does not call the mutable Profile or Workflow
// registries and does not create runtime Team/Task rows.
func CompileTeamPlanFromBlueprint(blueprintRevision *TeamDefinitionVersion, goal string) (*TeamPlanCompilation, error) {
	if blueprintRevision == nil {
		return nil, ErrTeamPlanBlueprintNotFound
	}
	goal, err := validateTeamRunGoal(goal)
	if err != nil {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("goal", "invalid_goal", err.Error()),
		}}
	}
	if strings.TrimSpace(blueprintRevision.ID) == "" || blueprintRevision.Version <= 0 {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("blueprint_revision", "invalid_reference", "must identify an immutable Blueprint revision"),
		}}
	}
	if blueprintRevision.SchemaVersion != TeamBlueprintSchemaVersion {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("blueprint_revision.schema_version", "unsupported_schema_version", "must identify a supported published Blueprint schema"),
		}}
	}
	if strings.TrimSpace(blueprintRevision.ContentHash) == "" {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("blueprint_revision.content_hash", "missing_content_hash", "must be present on a published Blueprint revision"),
		}}
	}

	canonicalBlueprint, blueprint, blueprintFindings := ValidateTeamBlueprint(blueprintRevision.Config)
	if len(blueprintFindings) > 0 {
		return nil, teamPlanValidationFromBlueprintFindings(blueprintFindings)
	}
	blueprintEnvelope, err := json.Marshal(struct {
		Config           json.RawMessage                         `json:"config"`
		ResolvedProfiles []TeamBlueprintResolvedProfileReference `json:"resolved_profiles"`
		ResolvedWorkflow *TeamWorkflowResolvedReference          `json:"resolved_workflow,omitempty"`
	}{
		Config:           canonicalBlueprint,
		ResolvedProfiles: cloneTeamBlueprintResolvedProfiles(blueprintRevision.ResolvedProfiles),
		ResolvedWorkflow: cloneTeamWorkflowResolvedReference(blueprintRevision.ResolvedWorkflow),
	})
	if err != nil {
		return nil, fmt.Errorf("encode Team Blueprint snapshot for Plan compile: %w", err)
	}
	if digestTeamResource(blueprintEnvelope) != blueprintRevision.ContentHash {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("blueprint_revision.content_hash", "blueprint_snapshot_hash_mismatch", "Blueprint content hash does not match its immutable snapshots"),
		}}
	}
	if blueprint.WorkflowRef == nil {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("workflow_ref", "workflow_required", "a published Blueprint must resolve a Workflow before planning"),
		}}
	}
	if blueprintRevision.ResolvedWorkflow == nil {
		return nil, ErrTeamPlanWorkflowUnresolved
	}
	workflowRef := cloneTeamWorkflowResolvedReference(blueprintRevision.ResolvedWorkflow)
	if workflowRef == nil ||
		strings.TrimSpace(workflowRef.WorkflowID) == "" ||
		strings.TrimSpace(workflowRef.VersionID) == "" ||
		workflowRef.Version <= 0 ||
		strings.TrimSpace(workflowRef.ContentHash) == "" {
		return nil, ErrTeamPlanWorkflowUnresolved
	}
	if workflowRef.WorkflowKey != blueprint.WorkflowRef.WorkflowKey ||
		workflowRef.Version != blueprint.WorkflowRef.Version {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("workflow_ref", "workflow_revision_mismatch", "resolved Workflow revision does not match the Blueprint reference"),
		}}
	}
	canonicalWorkflow, workflow, workflowFindings := ValidateTeamWorkflowJSON(workflowRef.Config)
	if len(workflowFindings) > 0 {
		return nil, teamPlanValidationFromWorkflowFindings(workflowFindings)
	}
	if workflow.WorkflowKey != workflowRef.WorkflowKey {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("resolved_workflow.workflow_key", "workflow_revision_mismatch", "resolved Workflow metadata does not match its immutable configuration"),
		}}
	}
	if digestTeamResource(canonicalWorkflow) != workflowRef.ContentHash {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("resolved_workflow.content_hash", "workflow_snapshot_hash_mismatch", "resolved Workflow content hash does not match its immutable configuration"),
		}}
	}

	profiles := cloneTeamBlueprintResolvedProfiles(blueprintRevision.ResolvedProfiles)
	if findings := validateResolvedPlanProfiles(profiles); len(findings) > 0 {
		return nil, &TeamPlanValidationError{Findings: findings}
	}
	planGoal := renderTeamPlanGoal(blueprint.GoalTemplate, goal)
	if planGoal == "" || !validProfileText(planGoal, maxTeamRunGoalLength) {
		return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("goal_template", "invalid_rendered_goal", "rendered Blueprint goal must be valid non-empty text"),
		}}
	}

	roleAssignments := make([]TeamPlanRoleAssignment, 0, len(blueprint.Members)+1)
	roleAssignments = append(roleAssignments, TeamPlanRoleAssignment{
		Role:      "lead",
		MemberKey: "lead",
		Capacity:  1,
	})
	roles := map[string]TeamPlanRoleAssignment{
		"lead": roleAssignments[0],
	}
	for _, member := range blueprint.Members {
		if !member.Enabled {
			continue
		}
		assignment := TeamPlanRoleAssignment{
			Role:      member.MemberKey,
			MemberKey: member.MemberKey,
			Capacity:  member.Capacity,
		}
		roles[member.MemberKey] = assignment
		roleAssignments = append(roleAssignments, assignment)
	}

	taskCount := 0
	tasks := make([]TeamPlanTask, 0)
	gates := make([]TeamPlanGate, 0)
	roleKeys := make([]string, 0, len(roles))
	for role := range roles {
		roleKeys = append(roleKeys, role)
	}
	sort.Strings(roleKeys)
	for phaseIndex, phase := range workflow.Phases {
		phaseTaskIDs := make([]string, 0, len(phase.TaskTemplates))
		phaseTaskRoles := make(map[string]struct{}, len(phase.TaskTemplates))
		for taskIndex, template := range phase.TaskTemplates {
			taskCount++
			path := fmt.Sprintf("workflow.phases[%d].task_templates[%d]", phaseIndex, taskIndex)
			if taskCount > blueprint.Limits.MaxTasks {
				return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
					teamPlanFinding("tasks", "task_limit_exceeded", "compiled tasks exceed the Blueprint max_tasks limit"),
				}}
			}
			role := strings.TrimSpace(template.Role)
			assignment, ok := roles[role]
			if !ok {
				return nil, ErrTeamPlanRoleUnavailable
			}
			taskID := phase.PhaseKey + "." + template.TaskKey
			goalText := renderTeamPlanGoal(template.GoalTemplate, planGoal)
			if goalText == "" || !utf8.ValidString(goalText) {
				return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
					teamPlanFinding(path+".goal_template", "invalid_rendered_goal", "rendered task goal must be valid non-empty text"),
				}}
			}
			tasks = append(tasks, TeamPlanTask{
				ID:           taskID,
				TaskKey:      template.TaskKey,
				PhaseKey:     phase.PhaseKey,
				PhaseName:    phase.Name,
				Role:         role,
				Assignee:     assignment.MemberKey,
				Goal:         goalText,
				DependsOn:    append([]string(nil), template.DependsOn...),
				Deliverables: append([]string(nil), template.Deliverables...),
				Required:     template.Required,
				Priority:     len(workflow.Phases) - phaseIndex,
			})
			phaseTaskRoles[role] = struct{}{}
			phaseTaskIDs = append(phaseTaskIDs, taskID)
		}
		if phase.Gate != nil {
			reviewerRole, ok := selectGateReviewerRole(phase.Gate.ReviewerRole, roleKeys, roles, phaseTaskRoles)
			if !ok {
				return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
					teamPlanFinding(
						fmt.Sprintf("workflow.phases[%d].gate.reviewer_role", phaseIndex),
						"reviewer_role_unavailable",
						"gate reviewer must resolve to an enabled role that is not assigned work in the gated phase",
					),
				}}
			}
			reviewTaskKey := "review"
			reviewTaskID := phase.PhaseKey + "." + reviewTaskKey
			for suffix := 2; containsStringValue(phaseTaskIDs, reviewTaskID); suffix++ {
				reviewTaskKey = fmt.Sprintf("review-%d", suffix)
				reviewTaskID = phase.PhaseKey + "." + reviewTaskKey
			}
			taskCount++
			if taskCount > blueprint.Limits.MaxTasks {
				return nil, &TeamPlanValidationError{Findings: []TeamPlanFinding{
					teamPlanFinding("tasks", "task_limit_exceeded", "compiled tasks including review gates exceed the Blueprint max_tasks limit"),
				}}
			}
			reviewGoal := fmt.Sprintf(
				"Review the outputs of phase %q for gate %q and report review_verdict as approved, changes_requested, or blocked. Include actionable findings and evidence.",
				phase.Name,
				phase.Gate.GateKey,
			)
			tasks = append(tasks, TeamPlanTask{
				ID:           reviewTaskID,
				TaskKey:      reviewTaskKey,
				PhaseKey:     phase.PhaseKey,
				PhaseName:    phase.Name,
				Kind:         "review_gate",
				GateKey:      phase.Gate.GateKey,
				Role:         reviewerRole,
				Assignee:     roles[reviewerRole].MemberKey,
				Goal:         reviewGoal,
				DependsOn:    append([]string(nil), phaseTaskIDs...),
				Deliverables: []string{"review_verdict", "review_findings"},
				Required:     true,
				Priority:     len(workflow.Phases) - phaseIndex,
			})
			gates = append(gates, TeamPlanGate{
				PhaseKey:     phase.PhaseKey,
				GateKey:      phase.Gate.GateKey,
				Condition:    phase.Gate.Condition,
				OnFail:       phase.Gate.OnFail,
				TaskIDs:      phaseTaskIDs,
				ReviewerRole: reviewerRole,
				ReviewTaskID: reviewTaskID,
			})
		}
	}

	config := TeamPlanConfig{
		SchemaVersion:   TeamPlanSchemaVersion,
		Goal:            planGoal,
		BlueprintKey:    blueprint.BlueprintKey,
		WorkflowKey:     workflow.WorkflowKey,
		RoleAssignments: roleAssignments,
		Tasks:           tasks,
		Gates:           gates,
		Limits: TeamPlanLimits{
			MaxTasks:        blueprint.Limits.MaxTasks,
			MaxDynamicTasks: workflow.Limits.MaxDynamicTasks,
			MaxFixCycles:    workflow.Limits.MaxFixCycles,
			MaxReplanCycles: blueprint.Limits.MaxReplanCycles,
		},
	}
	canonicalPlan, normalizedPlan, planFindings := ValidateTeamPlanJSON(mustMarshalTeamPlan(config))
	if len(planFindings) > 0 {
		return nil, &TeamPlanValidationError{Findings: planFindings}
	}
	envelope, err := json.Marshal(struct {
		SchemaVersion        int                                     `json:"schema_version"`
		BlueprintRevisionID  string                                  `json:"blueprint_revision_id"`
		BlueprintContentHash string                                  `json:"blueprint_content_hash"`
		Workflow             *TeamWorkflowResolvedReference          `json:"workflow"`
		ResolvedProfiles     []TeamBlueprintResolvedProfileReference `json:"resolved_profiles"`
		Config               json.RawMessage                         `json:"config"`
	}{
		SchemaVersion:        TeamPlanSchemaVersion,
		BlueprintRevisionID:  blueprintRevision.ID,
		BlueprintContentHash: blueprintRevision.ContentHash,
		Workflow:             workflowRef,
		ResolvedProfiles:     profiles,
		Config:               canonicalPlan,
	})
	if err != nil {
		return nil, fmt.Errorf("encode Team Plan content envelope: %w", err)
	}
	return &TeamPlanCompilation{
		Config:                normalizedPlan,
		Canonical:             canonicalPlan,
		ContentHash:           digestTeamResource(envelope),
		BlueprintDefinitionID: blueprintRevision.DefinitionID,
		BlueprintVersion:      blueprintRevision.Version,
		BlueprintRevisionID:   blueprintRevision.ID,
		BlueprintContentHash:  blueprintRevision.ContentHash,
		ResolvedProfiles:      profiles,
		ResolvedWorkflow:      workflowRef,
	}, nil
}

// ValidateTeamPlanJSON strictly decodes and canonicalizes a plan payload. It
// is also used as a defense-in-depth check before immutable persistence.
func ValidateTeamPlanJSON(raw json.RawMessage) (json.RawMessage, TeamPlanConfig, []TeamPlanFinding) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxTeamPlanContentBytes {
		return nil, TeamPlanConfig{}, []TeamPlanFinding{
			teamPlanFinding("config", "config_size_invalid", "must be a non-empty JSON object within the configured size limit"),
		}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, TeamPlanConfig{}, []TeamPlanFinding{
			teamPlanFinding("config", "invalid_object", "must be exactly one JSON object"),
		}
	}
	if findings := validateStrictTeamPlanNestedFields(object); len(findings) > 0 {
		return nil, TeamPlanConfig{}, findings
	}
	var config TeamPlanConfig
	if err := decodeStrictTeamWorkflowJSON(raw, &config); err != nil {
		path, code := "config", "invalid_schema"
		if field := unknownJSONField(err); field != "" {
			path, code = "config."+field, "unknown_field"
		}
		return nil, TeamPlanConfig{}, []TeamPlanFinding{
			teamPlanFinding(path, code, "does not match the Team Plan v1 schema"),
		}
	}
	findings := validateTeamPlanConfig(&config)
	if len(findings) > 0 {
		return nil, config, findings
	}
	canonical, err := json.Marshal(config)
	if err != nil {
		return nil, config, []TeamPlanFinding{
			teamPlanFinding("config", "encode_failed", "could not normalize the Team Plan configuration"),
		}
	}
	if len(canonical) > maxTeamPlanContentBytes {
		return nil, config, []TeamPlanFinding{
			teamPlanFinding("config", "config_size_invalid", "normalized Team Plan exceeds the configured size limit"),
		}
	}
	return canonical, config, nil
}

func validateStrictTeamPlanNestedFields(object map[string]json.RawMessage) []TeamPlanFinding {
	type nestedField struct {
		path        string
		raw         json.RawMessage
		dst         interface{}
		arrayLimits map[string]int
	}
	fields := make([]nestedField, 0, 4)
	appendArray := func(name string, maxCount int, invalidCode, overLimitCode string, factory func(int) nestedField) *TeamPlanFinding {
		raw, ok := object[name]
		if !ok {
			return nil
		}
		overLimit, err := teamPlanJSONArrayExceedsLimit(raw, maxCount)
		if err != nil {
			finding := teamPlanFinding(name, invalidCode, "must be an array of objects")
			return &finding
		}
		if overLimit {
			finding := teamPlanFinding(name, overLimitCode, fmt.Sprintf("must contain at most %d entries", maxCount))
			return &finding
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			finding := teamPlanFinding(name, invalidCode, "must be an array of objects")
			return &finding
		}
		for index, item := range items {
			field := factory(index)
			field.raw = item
			fields = append(fields, field)
		}
		return nil
	}

	if raw, ok := object["limits"]; ok {
		fields = append(fields, nestedField{path: "limits", raw: raw, dst: &TeamPlanLimits{}})
	}
	if finding := appendArray("role_assignments", maxTeamPlanRoleAssignments,
		"invalid_role_assignments", "too_many_role_assignments", func(index int) nestedField {
			return nestedField{
				path: fmt.Sprintf("role_assignments[%d]", index),
				dst:  &TeamPlanRoleAssignment{},
			}
		}); finding != nil {
		return []TeamPlanFinding{*finding}
	}
	if finding := appendArray("tasks", maxTeamPlanTasks,
		"invalid_tasks", "invalid_task_count", func(index int) nestedField {
			return nestedField{
				path:        fmt.Sprintf("tasks[%d]", index),
				dst:         &TeamPlanTask{},
				arrayLimits: map[string]int{"depends_on": maxTeamPlanTasks, "deliverables": 64, "read_paths": 64, "write_paths": 64},
			}
		}); finding != nil {
		return []TeamPlanFinding{*finding}
	}
	if finding := appendArray("gates", maxTeamPlanGates,
		"invalid_gates", "too_many_gates", func(index int) nestedField {
			return nestedField{
				path:        fmt.Sprintf("gates[%d]", index),
				dst:         &TeamPlanGate{},
				arrayLimits: map[string]int{"task_ids": maxTeamPlanTasks},
			}
		}); finding != nil {
		return []TeamPlanFinding{*finding}
	}
	for _, field := range fields {
		if finding := validateTeamPlanNestedArrayLimits(field.path, field.raw, field.arrayLimits); finding != nil {
			return []TeamPlanFinding{*finding}
		}
		if err := decodeStrictTeamWorkflowJSON(field.raw, field.dst); err != nil {
			path := field.path
			code := "invalid_nested_field"
			message := "does not match the Team Plan schema"
			if fieldName := unknownJSONField(err); fieldName != "" {
				path += "." + fieldName
				code = "unknown_field"
				message = "contains an unknown field"
			}
			return []TeamPlanFinding{teamPlanFinding(path, code, message)}
		}
	}
	return nil
}

func teamPlanJSONArrayExceedsLimit(raw json.RawMessage, maxCount int) (bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return false, err
	}
	delim, ok := token.(json.Delim)
	if !ok || delim != '[' {
		return false, fmt.Errorf("value is not an array")
	}
	count := 0
	for decoder.More() {
		if count >= maxCount {
			return true, nil
		}
		var item json.RawMessage
		if err := decoder.Decode(&item); err != nil {
			return false, err
		}
		count++
	}
	if _, err := decoder.Token(); err != nil {
		return false, err
	}
	return false, nil
}

func validateTeamPlanNestedArrayLimits(path string, raw json.RawMessage, arrayLimits map[string]int) *TeamPlanFinding {
	if len(arrayLimits) == 0 {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil
	}
	for _, name := range []string{"depends_on", "deliverables", "read_paths", "write_paths", "task_ids"} {
		maxCount, ok := arrayLimits[name]
		if !ok {
			continue
		}
		raw, ok := object[name]
		if !ok {
			continue
		}
		overLimit, err := teamPlanJSONArrayExceedsLimit(raw, maxCount)
		if err != nil {
			continue
		}
		if overLimit {
			finding := teamPlanFinding(path+"."+name, "too_many_items",
				fmt.Sprintf("must contain at most %d entries", maxCount))
			return &finding
		}
	}
	return nil
}

func validateTeamPlanConfig(config *TeamPlanConfig) []TeamPlanFinding {
	findings := make([]TeamPlanFinding, 0, maxTeamPlanFindings+1)
	add := func(path, code, message string) {
		if len(findings) < maxTeamPlanFindings {
			findings = append(findings, teamPlanFinding(path, code, message))
			return
		}
		if len(findings) == maxTeamPlanFindings {
			findings = append(findings, teamPlanFinding(
				"config", "validation_findings_truncated",
				fmt.Sprintf("additional validation findings were omitted after %d errors", maxTeamPlanFindings),
			))
		}
	}
	config.Goal = strings.TrimSpace(config.Goal)
	config.BlueprintKey = strings.TrimSpace(config.BlueprintKey)
	config.WorkflowKey = strings.TrimSpace(config.WorkflowKey)
	if config.SchemaVersion != TeamPlanSchemaVersion {
		add("schema_version", "unsupported_schema_version", "must be 1")
	}
	if config.Goal == "" || !validProfileText(config.Goal, maxTeamRunGoalLength) {
		add("goal", "invalid_goal", "is required and must be valid text of at most 16384 characters")
	}
	if !teamBlueprintKeyPattern.MatchString(config.BlueprintKey) || len(config.BlueprintKey) > 64 {
		add("blueprint_key", "invalid_blueprint_key", "must be a lowercase kebab-case key of at most 64 bytes")
	}
	if !teamBlueprintKeyPattern.MatchString(config.WorkflowKey) || len(config.WorkflowKey) > 64 {
		add("workflow_key", "invalid_workflow_key", "must be a lowercase kebab-case key of at most 64 bytes")
	}
	if len(config.Tasks) == 0 || len(config.Tasks) > maxTeamPlanTasks {
		add("tasks", "invalid_task_count", fmt.Sprintf("must contain between 1 and %d tasks", maxTeamPlanTasks))
	}
	if len(config.RoleAssignments) == 0 {
		add("role_assignments", "missing_role_assignments", "must contain at least the lead role assignment")
	}
	if len(config.RoleAssignments) > maxTeamPlanRoleAssignments {
		add("role_assignments", "too_many_role_assignments", fmt.Sprintf("must contain at most %d role assignments", maxTeamPlanRoleAssignments))
	}
	assignmentRoles := make(map[string]struct{}, len(config.RoleAssignments))
	assignmentMembers := make(map[string]struct{}, len(config.RoleAssignments))
	for index := range config.RoleAssignments {
		assignment := &config.RoleAssignments[index]
		base := fmt.Sprintf("role_assignments[%d]", index)
		assignment.Role = strings.TrimSpace(assignment.Role)
		assignment.MemberKey = strings.TrimSpace(assignment.MemberKey)
		if assignment.Role != "lead" && (!teamBlueprintKeyPattern.MatchString(assignment.Role) || len(assignment.Role) > 64) {
			add(base+".role", "invalid_role", "must be lead or a lowercase kebab-case role slot key")
		}
		if !teamBlueprintKeyPattern.MatchString(assignment.MemberKey) || len(assignment.MemberKey) > 64 {
			add(base+".member_key", "invalid_member_key", "must be a lowercase kebab-case key of at most 64 bytes")
		}
		if assignment.Capacity < 1 || assignment.Capacity > maxTeamBlueprintMembers {
			add(base+".capacity", "invalid_capacity", "must be between 1 and 128")
		}
		if _, exists := assignmentRoles[assignment.Role]; exists {
			add(base+".role", "duplicate_role", "must be unique within the Plan")
		}
		assignmentRoles[assignment.Role] = struct{}{}
		if _, exists := assignmentMembers[assignment.MemberKey]; exists {
			add(base+".member_key", "duplicate_member_key", "must be unique within the Plan")
		}
		assignmentMembers[assignment.MemberKey] = struct{}{}
		if assignment.Role == "lead" && (assignment.MemberKey != "lead" || assignment.Capacity != 1) {
			add(base, "invalid_lead_assignment", "lead must resolve to the lead member key with capacity 1")
		}
		if assignment.Role != "lead" && assignment.MemberKey == "lead" {
			add(base+".member_key", "reserved_member_key", "lead is reserved for the lead role assignment")
		}
	}
	if _, exists := assignmentRoles["lead"]; !exists {
		add("role_assignments", "missing_lead_assignment", "must include the lead role assignment")
	}
	taskIDs := make(map[string]int, len(config.Tasks))
	for index := range config.Tasks {
		task := &config.Tasks[index]
		base := fmt.Sprintf("tasks[%d]", index)
		task.ID = strings.TrimSpace(task.ID)
		task.TaskKey = strings.TrimSpace(task.TaskKey)
		task.PhaseKey = strings.TrimSpace(task.PhaseKey)
		task.PhaseName = strings.TrimSpace(task.PhaseName)
		task.Kind = strings.TrimSpace(task.Kind)
		task.GateKey = strings.TrimSpace(task.GateKey)
		task.Role = strings.TrimSpace(task.Role)
		task.Assignee = strings.TrimSpace(task.Assignee)
		task.Goal = strings.TrimSpace(task.Goal)
		if !teamPlanTaskIDPattern.MatchString(task.ID) || len(task.ID) > maxTeamPlanTaskIDLength {
			add(base+".id", "invalid_task_id", "must use phase_key.task_key syntax")
		}
		if task.ID != task.PhaseKey+"."+task.TaskKey {
			add(base+".id", "task_id_mismatch", "must match phase_key and task_key")
		}
		if !teamBlueprintKeyPattern.MatchString(task.TaskKey) || len(task.TaskKey) > 64 {
			add(base+".task_key", "invalid_task_key", "must be a lowercase kebab-case key")
		}
		if !teamBlueprintKeyPattern.MatchString(task.PhaseKey) || len(task.PhaseKey) > 64 {
			add(base+".phase_key", "invalid_phase_key", "must be a lowercase kebab-case key")
		}
		if task.PhaseName == "" || !validProfileText(task.PhaseName, 128) {
			add(base+".phase_name", "invalid_phase_name", "is required and must be valid text")
		}
		switch task.Kind {
		case "", "task":
			if task.GateKey != "" {
				add(base+".gate_key", "gate_key_not_allowed", "is only valid for review_gate tasks")
			}
		case "review_gate":
			if task.GateKey == "" || !teamBlueprintKeyPattern.MatchString(task.GateKey) || len(task.GateKey) > 64 {
				add(base+".gate_key", "invalid_gate_key", "review_gate tasks require a lowercase kebab-case gate_key")
			}
			if !containsStringValue(task.Deliverables, "review_verdict") {
				add(base+".deliverables", "missing_review_verdict", "review_gate tasks must deliver review_verdict")
			}
		default:
			add(base+".kind", "unsupported_task_kind", "must be task or review_gate")
		}
		if task.Role != "lead" && (!teamBlueprintKeyPattern.MatchString(task.Role) || len(task.Role) > 64) {
			add(base+".role", "invalid_role", "must be lead or a lowercase kebab-case role slot key")
		}
		if !teamBlueprintKeyPattern.MatchString(task.Assignee) || len(task.Assignee) > 64 {
			add(base+".assignee", "invalid_assignee", "must resolve to a configured role slot")
		}
		if task.Goal == "" || !validProfileText(task.Goal, maxTeamRunGoalLength) {
			add(base+".goal", "invalid_goal", "is required and must be valid text")
		}
		if !validProfileText(task.AcceptanceCondition, maxTeamPlanAcceptanceLength) {
			add(base+".acceptance_condition", "invalid_acceptance_condition", "must be valid text")
		}
		if task.Priority < -1000000 || task.Priority > 1000000 {
			add(base+".priority", "invalid_priority", "is outside the supported range")
		}
		if _, exists := taskIDs[task.ID]; exists {
			add(base+".id", "duplicate_task_id", "must be unique within the Plan")
		} else {
			taskIDs[task.ID] = index
		}
		task.DependsOn = normalizePlanStringSlice(task.DependsOn)
		task.Deliverables = normalizePlanStringSlice(task.Deliverables)
		task.ReadPaths = normalizePlanStringSlice(task.ReadPaths)
		task.WritePaths = normalizePlanStringSlice(task.WritePaths)
		validatePlanStringItems(task.DependsOn, base+".depends_on", maxTeamPlanTasks, maxTeamPlanTaskIDLength, add)
		validatePlanStringItems(task.Deliverables, base+".deliverables", 64, 128, add)
		validatePlanStringItems(task.ReadPaths, base+".read_paths", 64, maxTeamPlanPathLength, add)
		validatePlanStringItems(task.WritePaths, base+".write_paths", 64, maxTeamPlanPathLength, add)
		for itemIndex, dependency := range task.DependsOn {
			path := fmt.Sprintf("%s.depends_on[%d]", base, itemIndex)
			if !teamPlanTaskIDPattern.MatchString(dependency) {
				add(path, "invalid_dependency", "must use phase_key.task_key syntax")
				continue
			}
			if dependency == task.ID {
				add(path, "self_dependency", "a task cannot depend on itself")
				continue
			}
			if _, exists := taskIDs[dependency]; !exists {
				// A later task may be the dependency; defer the unknown check
				// until all task IDs have been collected.
				continue
			}
		}
		for itemIndex, pathValue := range task.ReadPaths {
			if pathValue == "" || !validProfileText(pathValue, maxTeamPlanPathLength) {
				add(fmt.Sprintf("%s.read_paths[%d]", base, itemIndex), "invalid_read_path", "must be valid non-empty text")
			}
		}
		for itemIndex, pathValue := range task.WritePaths {
			if pathValue == "" || !validProfileText(pathValue, maxTeamPlanPathLength) {
				add(fmt.Sprintf("%s.write_paths[%d]", base, itemIndex), "invalid_write_path", "must be valid non-empty text")
			}
		}
	}
	for index := range config.Tasks {
		task := &config.Tasks[index]
		for dependencyIndex, dependency := range task.DependsOn {
			if _, exists := taskIDs[dependency]; !exists {
				add(fmt.Sprintf("tasks[%d].depends_on[%d]", index, dependencyIndex), "unknown_dependency", "references a task that does not exist")
			}
		}
		if _, ok := assignmentRoles[task.Role]; !ok {
			add(fmt.Sprintf("tasks[%d].role", index), "role_slot_unavailable", "must resolve to a role assignment")
		}
		if _, ok := assignmentRoles[task.Assignee]; !ok {
			add(fmt.Sprintf("tasks[%d].assignee", index), "assignee_unavailable", "must resolve to a role assignment")
		}
	}
	if cycle := teamPlanDependencyCycle(config.Tasks); len(cycle) > 0 {
		add("tasks", "dependency_cycle", "task dependencies must form a directed acyclic graph: "+strings.Join(cycle, " -> "))
	}

	gateKeys := make(map[string]struct{}, len(config.Gates))
	if len(config.Gates) > maxTeamPlanGates {
		add("gates", "too_many_gates", fmt.Sprintf("must contain at most %d gates", maxTeamPlanGates))
	}
	for index := range config.Gates {
		gate := &config.Gates[index]
		base := fmt.Sprintf("gates[%d]", index)
		gate.PhaseKey = strings.TrimSpace(gate.PhaseKey)
		gate.GateKey = strings.TrimSpace(gate.GateKey)
		gate.Condition = strings.TrimSpace(gate.Condition)
		gate.OnFail = strings.TrimSpace(gate.OnFail)
		gate.ReviewerRole = strings.TrimSpace(gate.ReviewerRole)
		gate.ReviewTaskID = strings.TrimSpace(gate.ReviewTaskID)
		if !teamBlueprintKeyPattern.MatchString(gate.PhaseKey) || len(gate.PhaseKey) > 64 {
			add(base+".phase_key", "invalid_phase_key", "must be a lowercase kebab-case key")
		}
		if !teamBlueprintKeyPattern.MatchString(gate.GateKey) || len(gate.GateKey) > 64 {
			add(base+".gate_key", "invalid_gate_key", "must be a lowercase kebab-case key")
		}
		if _, exists := gateKeys[gate.GateKey]; exists {
			add(base+".gate_key", "duplicate_gate_key", "must be unique within the Plan")
		}
		gateKeys[gate.GateKey] = struct{}{}
		switch gate.Condition {
		case "review_verdict == approved", "review_verdict == changes_requested", "review_verdict == blocked":
		default:
			add(base+".condition", "unsupported_gate_condition", "must use a supported review verdict condition")
		}
		if gate.OnFail != "bounded_fix_cycle" {
			add(base+".on_fail", "unsupported_gate_action", "must be bounded_fix_cycle")
		}
		if gate.ReviewerRole != "" && gate.ReviewerRole != "lead" &&
			(!teamBlueprintKeyPattern.MatchString(gate.ReviewerRole) || len(gate.ReviewerRole) > 64) {
			add(base+".reviewer_role", "invalid_reviewer_role", "must be lead or a lowercase kebab-case role slot key")
		}
		if gate.ReviewerRole == "" {
			add(base+".reviewer_role", "reviewer_role_required", "must bind the gate to an independent reviewer role")
		} else if _, exists := assignmentRoles[gate.ReviewerRole]; !exists {
			add(base+".reviewer_role", "reviewer_role_unavailable", "must resolve to a role assignment")
		}
		if gate.ReviewTaskID == "" {
			add(base+".review_task_id", "review_task_required", "must reference the generated review_gate task")
		} else {
			reviewTaskIndex, exists := taskIDs[gate.ReviewTaskID]
			if !exists {
				add(base+".review_task_id", "unknown_review_task", "references a task that does not exist")
			} else {
				reviewTask := config.Tasks[reviewTaskIndex]
				if reviewTask.Kind != "review_gate" {
					add(base+".review_task_id", "review_task_kind_mismatch", "must reference a review_gate task")
				}
				if reviewTask.PhaseKey != gate.PhaseKey {
					add(base+".review_task_id", "review_task_phase_mismatch", "must reference a task in the gate phase")
				}
				if reviewTask.GateKey != gate.GateKey {
					add(base+".review_task_id", "review_task_gate_mismatch", "review task gate_key must match the gate")
				}
				if gate.ReviewerRole != "" && reviewTask.Role != gate.ReviewerRole {
					add(base+".review_task_id", "reviewer_role_mismatch", "review task role must match the gate reviewer role")
				}
				for taskIndexInPlan, taskID := range gate.TaskIDs {
					reviewedIndex, exists := taskIDs[taskID]
					if !exists {
						continue
					}
					reviewedTask := config.Tasks[reviewedIndex]
					if reviewedTask.Assignee == reviewTask.Assignee || reviewedTask.Role == reviewTask.Role {
						add(fmt.Sprintf("%s.task_ids[%d]", base, taskIndexInPlan), "reviewer_not_independent",
							"gate reviewer must not be assigned to the reviewed task")
					}
				}
			}
		}
		gate.TaskIDs = normalizePlanStringSlice(gate.TaskIDs)
		validatePlanStringItems(gate.TaskIDs, base+".task_ids", maxTeamPlanTasks, maxTeamPlanTaskIDLength, add)
		for taskIndex, taskID := range gate.TaskIDs {
			taskIndexInPlan, exists := taskIDs[taskID]
			if !exists {
				add(fmt.Sprintf("%s.task_ids[%d]", base, taskIndex), "unknown_task", "references a task that does not exist")
			} else if config.Tasks[taskIndexInPlan].PhaseKey != gate.PhaseKey {
				add(fmt.Sprintf("%s.task_ids[%d]", base, taskIndex), "task_phase_mismatch", "gate task references must belong to the gate phase")
			}
		}
	}
	if len(config.Gates) > 0 && config.Limits.MaxFixCycles == 0 {
		add("limits.max_fix_cycles", "gate_requires_fix_cycle", "must be positive when a Plan gate uses bounded_fix_cycle")
	}

	if config.Limits.MaxTasks <= 0 || config.Limits.MaxTasks > maxTeamPlanTasks {
		add("limits.max_tasks", "invalid_max_tasks", fmt.Sprintf("must be between 1 and %d", maxTeamPlanTasks))
	}
	if len(config.Tasks) > 0 && config.Limits.MaxTasks < len(config.Tasks) {
		add("limits.max_tasks", "task_limit_below_plan", "cannot be lower than the number of compiled tasks")
	}
	if config.Limits.MaxDynamicTasks < 0 || config.Limits.MaxDynamicTasks > maxTeamPlanDynamicTasks {
		add("limits.max_dynamic_tasks", "invalid_max_dynamic_tasks", fmt.Sprintf("must be between 0 and %d", maxTeamPlanDynamicTasks))
	}
	if config.Limits.MaxFixCycles < 0 || config.Limits.MaxFixCycles > maxTeamPlanFixCycles {
		add("limits.max_fix_cycles", "invalid_max_fix_cycles", fmt.Sprintf("must be between 0 and %d", maxTeamPlanFixCycles))
	}
	if config.Limits.MaxReplanCycles < 0 || config.Limits.MaxReplanCycles > maxTeamPlanReplanCycles {
		add("limits.max_replan_cycles", "invalid_max_replan_cycles", fmt.Sprintf("must be between 0 and %d", maxTeamPlanReplanCycles))
	}
	if len(findings) == 0 {
		sort.SliceStable(config.RoleAssignments, func(i, j int) bool {
			return config.RoleAssignments[i].Role < config.RoleAssignments[j].Role
		})
		sort.SliceStable(config.Gates, func(i, j int) bool {
			if config.Gates[i].PhaseKey != config.Gates[j].PhaseKey {
				return config.Gates[i].PhaseKey < config.Gates[j].PhaseKey
			}
			return config.Gates[i].GateKey < config.Gates[j].GateKey
		})
		sort.SliceStable(config.Tasks, func(i, j int) bool {
			return config.Tasks[i].ID < config.Tasks[j].ID
		})
	}
	return findings
}

func teamPlanDependencyCycle(tasks []TeamPlanTask) []string {
	graph := make(map[string][]string, len(tasks))
	for _, task := range tasks {
		graph[task.ID] = append([]string(nil), task.DependsOn...)
	}
	state := make(map[string]uint8, len(graph))
	stack := make([]string, 0, len(graph))
	var visit func(string) []string
	visit = func(node string) []string {
		switch state[node] {
		case 1:
			for index := range stack {
				if stack[index] == node {
					return append(append([]string(nil), stack[index:]...), node)
				}
			}
			return []string{node, node}
		case 2:
			return nil
		}
		state[node] = 1
		stack = append(stack, node)
		for _, dependency := range graph[node] {
			if _, exists := graph[dependency]; !exists {
				continue
			}
			if cycle := visit(dependency); len(cycle) > 0 {
				return cycle
			}
		}
		stack = stack[:len(stack)-1]
		state[node] = 2
		return nil
	}
	for _, task := range tasks {
		if cycle := visit(task.ID); len(cycle) > 0 {
			return cycle
		}
	}
	return nil
}

func containsStringValue(values []string, target string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}

func selectGateReviewerRole(
	explicit string,
	roleKeys []string,
	roles map[string]TeamPlanRoleAssignment,
	phaseTaskRoles map[string]struct{},
) (string, bool) {
	explicit = strings.TrimSpace(explicit)
	eligible := func(role string) bool {
		if role == "" {
			return false
		}
		if _, exists := roles[role]; !exists {
			return false
		}
		_, assigned := phaseTaskRoles[role]
		return !assigned
	}
	if explicit != "" {
		return explicit, eligible(explicit)
	}
	for _, preferred := range []string{"reviewer", "qa", "lead"} {
		if eligible(preferred) {
			return preferred, true
		}
	}
	for _, role := range roleKeys {
		if eligible(role) {
			return role, true
		}
	}
	return "", false
}

func validateResolvedPlanProfiles(profiles []TeamBlueprintResolvedProfileReference) []TeamPlanFinding {
	findings := make([]TeamPlanFinding, 0)
	if len(profiles) == 0 {
		return []TeamPlanFinding{teamPlanFinding("resolved_profiles", "profiles_unresolved", "published Blueprint revision must contain resolved Profile snapshots")}
	}
	seenPaths := make(map[string]struct{}, len(profiles))
	seenMemberKeys := make(map[string]struct{}, len(profiles))
	memberKeyCount := 0
	for index, profile := range profiles {
		base := fmt.Sprintf("resolved_profiles[%d]", index)
		if strings.TrimSpace(profile.Path) == "" {
			findings = append(findings, teamPlanFinding(base+".path", "missing_profile_path", "must identify the Blueprint Profile reference"))
		}
		if _, exists := seenPaths[profile.Path]; exists {
			findings = append(findings, teamPlanFinding(base+".path", "duplicate_profile_path", "must be unique"))
		}
		seenPaths[profile.Path] = struct{}{}
		if memberKey := strings.TrimSpace(profile.MemberKey); memberKey != "" {
			memberKeyCount++
			if !teamBlueprintKeyPattern.MatchString(memberKey) {
				findings = append(findings, teamPlanFinding(base+".member_key", "invalid_profile_member_key", "must identify a stable Blueprint role-slot key"))
			}
			if _, exists := seenMemberKeys[memberKey]; exists {
				findings = append(findings, teamPlanFinding(base+".member_key", "duplicate_profile_member_key", "must be unique within the resolved Profiles"))
			}
			seenMemberKeys[memberKey] = struct{}{}
		}
		if strings.TrimSpace(profile.ProfileKey) == "" || strings.TrimSpace(profile.ProfileID) == "" ||
			strings.TrimSpace(profile.VersionID) == "" || profile.Version <= 0 ||
			strings.TrimSpace(profile.ContentHash) == "" {
			findings = append(findings, teamPlanFinding(base, "profile_snapshot_incomplete", "must contain a fixed published Profile revision reference"))
		}
		if len(bytes.TrimSpace(profile.Config)) == 0 || !json.Valid(profile.Config) {
			findings = append(findings, teamPlanFinding(base+".config", "profile_snapshot_invalid", "must contain valid JSON"))
			continue
		}
		canonical, err := NormalizeTeammateProfileJSON(profile.Config)
		if err != nil {
			findings = append(findings, teamPlanFinding(base+".config", "profile_snapshot_invalid", "does not match the Teammate Profile schema"))
			continue
		}
		if digestTeamResource(canonical) != profile.ContentHash {
			findings = append(findings, teamPlanFinding(base+".content_hash", "profile_snapshot_hash_mismatch", "Profile content hash does not match its immutable configuration"))
		}
	}
	if memberKeyCount > 0 && memberKeyCount != len(profiles) {
		findings = append(findings, teamPlanFinding("resolved_profiles", "incomplete_profile_member_mapping", "must either omit all legacy member keys or identify every frozen Profile by a stable role-slot key"))
	}
	return findings
}

func renderTeamPlanGoal(template, goal string) string {
	return strings.TrimSpace(strings.NewReplacer(
		"{{user_goal}}", goal,
		"{{goal}}", goal,
	).Replace(strings.TrimSpace(template)))
}

func normalizePlanStringSlice(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		normalized = append(normalized, strings.TrimSpace(value))
	}
	sort.Strings(normalized)
	return normalized
}

func validatePlanStringItems(values []string, base string, maxCount, maxLength int, add func(string, string, string)) {
	if len(values) > maxCount {
		add(base, "too_many_items", fmt.Sprintf("must contain at most %d entries", maxCount))
	}
	seen := make(map[string]struct{}, len(values))
	for index, value := range values {
		path := fmt.Sprintf("%s[%d]", base, index)
		if value == "" || !validProfileText(value, maxLength) {
			add(path, "invalid_item", fmt.Sprintf("must be non-empty valid text of at most %d characters", maxLength))
			continue
		}
		if _, exists := seen[value]; exists {
			add(path, "duplicate_item", "must be unique")
			continue
		}
		seen[value] = struct{}{}
	}
}

func teamPlanFinding(path, code, message string) TeamPlanFinding {
	return TeamPlanFinding{Path: path, Code: code, Message: message, Severity: "error"}
}

func teamPlanValidationFromBlueprintFindings(findings []TeamBlueprintFinding) error {
	converted := make([]TeamPlanFinding, 0, len(findings))
	for _, finding := range findings {
		converted = append(converted, TeamPlanFinding{
			Path: finding.Path, Code: finding.Code, Message: finding.Message, Severity: finding.Severity,
		})
	}
	return &TeamPlanValidationError{Findings: converted}
}

func teamPlanValidationFromWorkflowFindings(findings []TeamWorkflowFinding) error {
	converted := make([]TeamPlanFinding, 0, len(findings))
	for _, finding := range findings {
		converted = append(converted, TeamPlanFinding{
			Path: "workflow." + finding.Path,
			Code: finding.Code, Message: finding.Message, Severity: finding.Severity,
		})
	}
	return &TeamPlanValidationError{Findings: converted}
}

func mustMarshalTeamPlan(config TeamPlanConfig) json.RawMessage {
	raw, err := json.Marshal(config)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

func cloneTeamBlueprintResolvedProfiles(values []TeamBlueprintResolvedProfileReference) []TeamBlueprintResolvedProfileReference {
	cloned := make([]TeamBlueprintResolvedProfileReference, 0, len(values))
	for _, value := range values {
		value.Config = append(json.RawMessage(nil), value.Config...)
		cloned = append(cloned, value)
	}
	return cloned
}

func cloneTeamWorkflowResolvedReference(value *TeamWorkflowResolvedReference) *TeamWorkflowResolvedReference {
	if value == nil {
		return nil
	}
	cloned := *value
	cloned.Config = append(json.RawMessage(nil), value.Config...)
	return &cloned
}

func cloneTeamPlanTask(task TeamPlanTask) TeamPlanTask {
	task.DependsOn = append([]string(nil), task.DependsOn...)
	task.Deliverables = append([]string(nil), task.Deliverables...)
	task.ReadPaths = append([]string(nil), task.ReadPaths...)
	task.WritePaths = append([]string(nil), task.WritePaths...)
	return task
}

func cloneTeamPlanConfig(config TeamPlanConfig) TeamPlanConfig {
	cloned := config
	cloned.RoleAssignments = append([]TeamPlanRoleAssignment(nil), config.RoleAssignments...)
	cloned.Tasks = make([]TeamPlanTask, 0, len(config.Tasks))
	for _, task := range config.Tasks {
		cloned.Tasks = append(cloned.Tasks, cloneTeamPlanTask(task))
	}
	cloned.Gates = make([]TeamPlanGate, 0, len(config.Gates))
	for _, gate := range config.Gates {
		gate.TaskIDs = append([]string(nil), gate.TaskIDs...)
		cloned.Gates = append(cloned.Gates, gate)
	}
	return cloned
}
