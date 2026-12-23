package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// The product snapshot intentionally accepts the fields already used by the
// lead planner/task graph contracts. Unknown fields remain available for later
// phases, but Start only materializes the fields represented below into the
// runtime. That keeps the execution boundary explicit instead of silently
// pretending that arbitrary Template JSON is executable.
type teamRunStartConfig struct {
	Strategy      string                  `json:"strategy,omitempty"`
	LeadSessionID string                  `json:"lead_session_id,omitempty"`
	Instructions  string                  `json:"instructions,omitempty"`
	MaxTeammates  int                     `json:"max_teammates,omitempty"`
	MaxWriters    int                     `json:"max_writers,omitempty"`
	Members       []teamRunMemberSpec     `json:"members,omitempty"`
	Teammates     []teamRunMemberSpec     `json:"teammates,omitempty"`
	Tasks         []teamRunTaskSpec       `json:"tasks,omitempty"`
	Dependencies  []teamRunDependencySpec `json:"dependencies,omitempty"`
	// RoutingOverride freezes an explicit provider/model/reasoning route chosen
	// when the Run draft is created. Task route resolution reads it from this
	// immutable snapshot; teammates cannot override it at execution time.
	RoutingOverride *teamRunRoutingOverride `json:"routing_override,omitempty"`
}

// teamRunRoutingOverride carries the Run-scoped routing override frozen into
// the snapshot. Empty fields leave the corresponding resolver input at its
// configured default.
type teamRunRoutingOverride struct {
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type teamRunMemberSpec struct {
	ID           string   `json:"id,omitempty"`
	Name         string   `json:"name,omitempty"`
	Role         string   `json:"role,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
	State        string   `json:"state,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

type teamRunTaskSpec struct {
	ID                  string   `json:"id,omitempty"`
	ParentTaskID        string   `json:"parent_task_id,omitempty"`
	Title               string   `json:"title,omitempty"`
	Goal                string   `json:"goal,omitempty"`
	Constraints         []string `json:"constraints,omitempty"`
	Difficulty          string   `json:"difficulty,omitempty"`
	DifficultyRationale string   `json:"difficulty_rationale,omitempty"`
	TaskType            string   `json:"task_type,omitempty"`
	TaskSubject         string   `json:"task_subject,omitempty"`
	Inputs              []string `json:"inputs,omitempty"`
	ReadPaths           []string `json:"read_paths,omitempty"`
	WritePaths          []string `json:"write_paths,omitempty"`
	Deliverables        []string `json:"deliverables,omitempty"`
	Verification        []string `json:"verification,omitempty"`
	Priority            int      `json:"priority,omitempty"`
	Assignee            string   `json:"assignee,omitempty"`
	Status              string   `json:"status,omitempty"`
}

type teamRunDependencySpec struct {
	Task        string `json:"task,omitempty"`
	TaskID      string `json:"task_id,omitempty"`
	DependsOn   string `json:"depends_on,omitempty"`
	DependsOnID string `json:"depends_on_id,omitempty"`
}

type teamRunProjection struct {
	Run          RunRecord
	Workers      []RunWorker
	Tasks        []Task
	Dependencies []teamRunProjectionDependency
	Findings     []PreflightFinding
}

type teamRunProjectionDependency struct {
	TaskID      string
	DependsOnID string
}

func deterministicTeamRunProjectionID(prefix, runID, reference string, index int) string {
	seed := fmt.Sprintf("team-run-projection\x00%s\x00%s\x00%d", strings.TrimSpace(runID), strings.TrimSpace(reference), index)
	return prefix + digestTeamResource([]byte(seed))[:32]
}

// deterministicTeamRunStartOperationID derives a stable, non-secret
// operation identifier from the owner/run-scoped idempotency digest. Start is
// synchronous today, so the operation is completed before the store returns;
// persisting this ID lets a replay recover the same completed action without
// pretending that the Run itself is terminal.
func deterministicTeamRunStartOperationID(startKeyHash string) string {
	return "op_" + strings.TrimSpace(startKeyHash)
}

// recoverTeamRunStartOperationRequestIDTx repairs the additive correlation
// column for a Run that was started before that column was introduced. The
// durable Start event is the source of truth; a replay must never substitute
// the current request ID for the original operation request ID.
func recoverTeamRunStartOperationRequestIDTx(ctx context.Context, tx *sql.Tx, run *TeamRun) error {
	if run == nil ||
		strings.TrimSpace(run.StartOperationID) == "" ||
		strings.TrimSpace(run.StartOperationRequestID) != "" {
		return nil
	}

	var eventsTableExists bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM sqlite_master
			WHERE type = 'table' AND name = 'team_run_events'
		)
	`).Scan(&eventsTableExists); err != nil {
		return fmt.Errorf("check Team Run Start event table: %w", err)
	}
	if !eventsTableExists {
		return nil
	}

	var payloadJSON string
	err := tx.QueryRowContext(ctx, `
		SELECT payload_json
		FROM team_run_events
		WHERE run_id = ? AND type = 'team.run.started'
		ORDER BY seq DESC
		LIMIT 1
	`, run.ID).Scan(&payloadJSON)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return fmt.Errorf("load Team Run Start operation event: %w", err)
	}

	var payload struct {
		OperationID string `json:"operation_id"`
		RequestID   string `json:"request_id"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return fmt.Errorf("decode Team Run Start operation event: %w", err)
	}
	if strings.TrimSpace(payload.OperationID) != strings.TrimSpace(run.StartOperationID) ||
		strings.TrimSpace(payload.RequestID) == "" {
		return nil
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE team_runs
		SET start_operation_request_id = ?
		WHERE id = ? AND owner_id = ? AND workspace_id = ? AND start_operation_request_id = ''
	`, strings.TrimSpace(payload.RequestID), run.ID, run.OwnerID, run.WorkspaceID); err != nil {
		return fmt.Errorf("backfill Team Run Start operation request id: %w", err)
	}
	run.StartOperationRequestID = strings.TrimSpace(payload.RequestID)
	return nil
}

func buildTeamRunProjection(run TeamRun, envelope teamRunSnapshotEnvelope, now time.Time, previewProvisioning bool) (*teamRunProjection, error) {
	var config teamRunStartConfig
	if err := json.Unmarshal(envelope.Config, &config); err != nil {
		return nil, fmt.Errorf("%w: decode executable Team Run config: %v", ErrTeamResourceInvalid, err)
	}
	// Use only the verified Plan, never a runtime binding or legacy task field.
	// The executable JSON stays byte-compatible with earlier snapshots.
	var bestEffort map[string]bool
	if envelope.SchemaVersion >= 4 && len(envelope.PlanConfig) > 0 {
		var plan TeamPlanConfig
		if err := json.Unmarshal(envelope.PlanConfig, &plan); err != nil {
			return nil, fmt.Errorf("%w: decode task policy: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		bestEffort = make(map[string]bool)
		for _, task := range plan.Tasks {
			if task.bestEffort() {
				bestEffort[task.ID] = true
			}
		}
	}

	projection := &teamRunProjection{
		Run: RunRecord{
			ID:                      strings.TrimSpace(run.ID),
			WorkspaceID:             strings.TrimSpace(run.WorkspaceID),
			LeadSessionID:           strings.TrimSpace(config.LeadSessionID),
			Status:                  RunStatusActive,
			Strategy:                strings.TrimSpace(config.Strategy),
			MaxTeammates:            config.MaxTeammates,
			MaxWriters:              config.MaxWriters,
			CreatedAt:               now,
			UpdatedAt:               now,
			ExecutionPromptSnapshot: append(json.RawMessage(nil), run.Snapshot...),
			ExecutionPromptChecksum: run.SnapshotChecksum,
		},
		Workers:      make([]RunWorker, 0),
		Tasks:        make([]Task, 0),
		Dependencies: make([]teamRunProjectionDependency, 0),
		Findings:     make([]PreflightFinding, 0),
	}
	if projection.Run.Strategy == "" {
		projection.Run.Strategy = "manual"
	}
	ApplyTeamRunEffectiveSettingsLimits(&projection.Run, envelope.EffectiveSettings)
	add := func(finding PreflightFinding) {
		finding.RunID = projection.Run.ID
		projection.Findings = append(projection.Findings, finding)
	}
	if config.MaxTeammates < 0 || config.MaxWriters < 0 {
		add(PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        "team_run_invalid_limit",
			Message:     "Team limits cannot be negative.",
			Remediation: "Set max_teammates and max_writers to zero or a positive limit.",
		})
	}

	var memberSpecs []teamRunMemberSpec
	if previewProvisioning {
		var err error
		memberSpecs, _, err = teamRunPreviewMemberSpecs(config, envelope)
		if err != nil {
			return nil, err
		}
	} else {
		memberSpecs = teamRunMemberSpecs(config, envelope)
	}
	if len(memberSpecs) == 0 {
		add(PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        PreflightCodeRunWorkersEmpty,
			Message:     "The Run snapshot contains no workers.",
			Remediation: "Add at least one worker with a bound runtime session before starting the Run.",
		})
	}

	memberRefs := make(map[string]string, len(memberSpecs))
	memberByID := make(map[string]RunWorker, len(memberSpecs))
	sessionOwners := make(map[string]string, len(memberSpecs))
	readyMembers := 0
	activeMembers := 0
	for index, spec := range memberSpecs {
		rawID := strings.TrimSpace(spec.ID)
		if rawID == "" {
			rawID = fmt.Sprintf("member-%d", index+1)
		}
		if _, exists := memberRefs[rawID]; exists {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        PreflightCodeWorkerDuplicateID,
				WorkerID:    rawID,
				Message:     "More than one snapshot member uses the same ID.",
				Remediation: "Give each teammate in the Run snapshot a unique id.",
			})
			continue
		}
		// Keep the established opaque member ID prefix stable across the Run/Worker
		// terminology migration; persisted task assignees and gate mappings use it.
		memberID := deterministicTeamRunProjectionID("mate_", run.ID, rawID, index)
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			name = strings.TrimSpace(spec.Role)
		}
		if name == "" {
			name = rawID
		}
		memberKey := rawID
		state := RunWorkerState(strings.ToLower(strings.TrimSpace(spec.State)))
		if state == "" {
			state = RunWorkerStateIdle
		}
		if !knownRunWorkerState(state) {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        PreflightCodeWorkerStateUnknown,
				WorkerID:    rawID,
				Message:     "The snapshot member has an unrecognized availability state.",
				Remediation: "Set state to idle, busy, blocked, or offline.",
			})
		}
		sessionID := strings.TrimSpace(spec.SessionID)
		if sessionID != "" {
			sessionKey := strings.ToLower(sessionID)
			if owner, exists := sessionOwners[sessionKey]; exists {
				add(PreflightFinding{
					Severity:        PreflightSeverityBlocker,
					Code:            PreflightCodeWorkerDuplicateSession,
					WorkerID:        rawID,
					RelatedWorkerID: owner,
					Message:         "Two snapshot workers are bound to the same runtime session.",
					Remediation:     "Bind each worker to its own runtime session.",
				})
			} else {
				sessionOwners[sessionKey] = rawID
			}
		}
		mate := RunWorker{
			ID:           memberID,
			TeamID:       projection.Run.ID,
			Name:         name,
			MemberKey:    memberKey,
			SessionID:    sessionID,
			State:        state,
			Capabilities: append([]string(nil), spec.Capabilities...),
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		projection.Workers = append(projection.Workers, mate)
		memberRefs[rawID] = memberID
		memberRefs[memberID] = memberID
		memberByID[memberID] = mate
		if (sessionID != "" || previewProvisioning) && state == RunWorkerStateIdle {
			readyMembers++
		} else if state == RunWorkerStateBusy || state == RunWorkerStateBlocked {
			activeMembers++
		}
		if sessionID == "" {
			remediation := "Bind the worker to a valid runtime session before assigning work."
			if previewProvisioning {
				remediation = "Start will attempt to provision this session. Route preview uses the currently available defaults."
			}
			add(PreflightFinding{
				Severity:    PreflightSeverityWarning,
				Code:        PreflightCodeWorkerSessionMissing,
				WorkerID:    rawID,
				Message:     "The snapshot worker has no bound runtime session.",
				Remediation: remediation,
			})
		}
	}
	hasReadyCapacity := readyMembers > 0 &&
		(projection.Run.MaxTeammates <= 0 || activeMembers < projection.Run.MaxTeammates)
	if len(projection.Workers) > 0 && !hasReadyCapacity {
		add(PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        "team_run_no_ready_worker",
			Message:     "The Run has no idle worker with available concurrency to receive work.",
			Remediation: "Bind an idle worker with a runtime session and free an active worker slot before starting the Run.",
		})
	}

	if len(config.Tasks) == 0 {
		add(PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        PreflightCodeRunTasksEmpty,
			Message:     "The Team Run snapshot contains no tasks.",
			Remediation: "Add at least one task before starting the Run.",
		})
	}

	taskRefs := make(map[string]string, len(config.Tasks))
	rawTaskIDs := make(map[string]struct{}, len(config.Tasks))
	for index, spec := range config.Tasks {
		rawID := strings.TrimSpace(spec.ID)
		if rawID == "" {
			rawID = fmt.Sprintf("task-%d", index+1)
		}
		if _, exists := rawTaskIDs[rawID]; exists {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        PreflightCodeTaskDuplicateID,
				TaskID:      rawID,
				Message:     "More than one snapshot task uses the same ID.",
				Remediation: "Give each task in the Run snapshot a unique id.",
			})
			continue
		}
		rawTaskIDs[rawID] = struct{}{}
		taskID := deterministicTeamRunProjectionID("task_", run.ID, rawID, index)
		title := strings.TrimSpace(spec.Title)
		goal := strings.TrimSpace(spec.Goal)
		if title == "" {
			title = goal
		}
		if goal == "" {
			goal = title
		}
		if title == "" || goal == "" {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        "task_goal_missing",
				TaskID:      rawID,
				Message:     "A snapshot task must have a title or goal.",
				Remediation: "Provide title and/or goal for every task.",
			})
		}
		difficulty, validDifficulty := NormalizeTaskDifficulty(spec.Difficulty)
		if !validDifficulty {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        "task_difficulty_invalid",
				TaskID:      rawID,
				Message:     "The snapshot task has an unsupported difficulty.",
				Remediation: "Use easy, normal, hard, or expert.",
			})
		}
		assignee := strings.TrimSpace(spec.Assignee)
		var assigneeID *string
		if assignee != "" {
			mapped, exists := memberRefs[assignee]
			if !exists {
				add(PreflightFinding{
					Severity:    PreflightSeverityBlocker,
					Code:        PreflightCodeTaskAssigneeUnknown,
					TaskID:      rawID,
					WorkerID:    assignee,
					Message:     "The snapshot task assignee does not identify a teammate.",
					Remediation: "Assign the task to a member id in this Run snapshot.",
				})
			} else {
				assigneeID = &mapped
				mate := memberByID[mapped]
				if strings.TrimSpace(mate.SessionID) == "" && !previewProvisioning {
					add(PreflightFinding{
						Severity:    PreflightSeverityBlocker,
						Code:        PreflightCodeTaskAssigneeSessionMissing,
						TaskID:      rawID,
						WorkerID:    assignee,
						Message:     "The assigned snapshot teammate has no runtime session.",
						Remediation: "Bind the assigned teammate to a valid runtime session.",
					})
				} else if mate.State == RunWorkerStateOffline {
					add(PreflightFinding{
						Severity:    PreflightSeverityBlocker,
						Code:        PreflightCodeTaskAssigneeOffline,
						TaskID:      rawID,
						WorkerID:    assignee,
						Message:     "The assigned snapshot teammate is offline.",
						Remediation: "Bring the teammate online or assign another teammate.",
					})
				} else if mate.State == RunWorkerStateBlocked {
					add(PreflightFinding{
						Severity:    PreflightSeverityBlocker,
						Code:        PreflightCodeTaskAssigneeBlocked,
						TaskID:      rawID,
						WorkerID:    assignee,
						Message:     "The assigned snapshot teammate is blocked and cannot receive this task.",
						Remediation: "Unblock the teammate or assign another teammate.",
					})
				} else if mate.State == RunWorkerStateBusy {
					add(PreflightFinding{
						Severity:    PreflightSeverityBlocker,
						Code:        PreflightCodeTaskAssigneeBusy,
						TaskID:      rawID,
						WorkerID:    assignee,
						Message:     "The assigned snapshot teammate is already busy and cannot receive this task.",
						Remediation: "Wait for the teammate to become idle or assign another teammate.",
					})
				}
			}
		}
		status := TaskStatusPending
		if rawStatus := strings.ToLower(strings.TrimSpace(spec.Status)); rawStatus != "" && rawStatus != string(TaskStatusPending) {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        "task_status_invalid_for_start",
				TaskID:      rawID,
				Message:     "A new Team Run task must start in pending state.",
				Remediation: "Remove status or set it to pending in the Run snapshot.",
			})
		}
		task := Task{
			ID:                  taskID,
			TeamID:              projection.Run.ID,
			Title:               title,
			Goal:                goal,
			Difficulty:          difficulty,
			DifficultyRationale: strings.TrimSpace(spec.DifficultyRationale),
			TaskType:            strings.TrimSpace(spec.TaskType),
			TaskSubject:         strings.TrimSpace(spec.TaskSubject),
			BestEffort:          bestEffort[rawID],
			Inputs:              append([]string(nil), spec.Inputs...),
			ReadPaths:           append([]string(nil), spec.ReadPaths...),
			WritePaths:          append([]string(nil), spec.WritePaths...),
			Deliverables:        append([]string(nil), spec.Deliverables...),
			Status:              status,
			Priority:            spec.Priority,
			Assignee:            assigneeID,
			Version:             1,
			Attempt:             0,
			CreatedAt:           now,
			UpdatedAt:           now,
		}
		projection.Tasks = append(projection.Tasks, task)
		taskRefs[rawID] = taskID
		taskRefs[taskID] = taskID
	}

	for index, spec := range config.Tasks {
		rawID := strings.TrimSpace(spec.ID)
		if rawID == "" {
			rawID = fmt.Sprintf("task-%d", index+1)
		}
		task := projectionTaskByRawID(projection.Tasks, taskRefs[rawID])
		if task == nil {
			continue
		}
		if parent := strings.TrimSpace(spec.ParentTaskID); parent != "" {
			mapped, exists := taskRefs[parent]
			if !exists {
				add(PreflightFinding{
					Severity:    PreflightSeverityBlocker,
					Code:        PreflightCodeDependencyTaskMissing,
					TaskID:      rawID,
					DependsOnID: parent,
					Message:     "The snapshot parent task does not exist.",
					Remediation: "Reference an existing task in the Run snapshot.",
				})
			} else {
				parentID := mapped
				task.ParentTaskID = &parentID
			}
		}
	}

	graph := make(map[string][]string, len(projection.Tasks))
	for _, task := range projection.Tasks {
		graph[task.ID] = nil
	}
	for _, spec := range config.Dependencies {
		rawTask := firstNonEmptyString(spec.TaskID, spec.Task)
		rawDependency := firstNonEmptyString(spec.DependsOnID, spec.DependsOn)
		taskID, taskExists := taskRefs[strings.TrimSpace(rawTask)]
		dependencyID, dependencyExists := taskRefs[strings.TrimSpace(rawDependency)]
		if !taskExists || !dependencyExists {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        PreflightCodeDependencyTaskMissing,
				TaskID:      rawTask,
				DependsOnID: rawDependency,
				Message:     "A snapshot dependency references a task that does not exist.",
				Remediation: "Reference existing task ids in the Run snapshot.",
			})
			continue
		}
		if taskID == dependencyID {
			add(PreflightFinding{
				Severity:    PreflightSeverityBlocker,
				Code:        PreflightCodeDependencySelf,
				TaskID:      taskID,
				DependsOnID: dependencyID,
				Message:     "A task cannot depend on itself.",
				Remediation: "Remove the self-dependency.",
			})
			continue
		}
		graph[taskID] = append(graph[taskID], dependencyID)
		projection.Dependencies = append(projection.Dependencies, teamRunProjectionDependency{TaskID: taskID, DependsOnID: dependencyID})
	}
	for taskID := range graph {
		graph[taskID] = uniqueTrimmedSorted(graph[taskID])
	}
	checkPreflightDependencyCycles(graph, add)
	checkPreflightPathConflicts(projection.Tasks, graph, nil, "", now, add)

	sort.SliceStable(projection.Findings, func(i, j int) bool {
		left, right := projection.Findings[i], projection.Findings[j]
		if left.Code != right.Code {
			return left.Code < right.Code
		}
		if left.TaskID != right.TaskID {
			return left.TaskID < right.TaskID
		}
		return left.WorkerID < right.WorkerID
	})
	return projection, nil
}

// Preflight and Plan validation can consult pending slots without creating
// sessions. A pending lead is a valid role even when it has no assigned task
// and hence no projected teammate. Start rechecks the actual bound snapshot.
func teamRunPreviewMemberSpecs(config teamRunStartConfig, envelope teamRunSnapshotEnvelope) ([]teamRunMemberSpec, bool, error) {
	blueprint, err := templateConfigFromSnapshot(envelope.TemplateConfig)
	if err != nil {
		return nil, false, err
	}
	return teamRunPreviewMembersForTemplateConfig(config, envelope, blueprint)
}

func teamRunPreviewMembersForTemplateConfig(config teamRunStartConfig, envelope teamRunSnapshotEnvelope, blueprint *TeamTemplateConfig) ([]teamRunMemberSpec, bool, error) {
	if blueprint == nil {
		return teamRunMemberSpecs(config, envelope), false, nil
	}
	// Start only merges Blueprint defaults when a binding is written.
	slots, err := teamRunSessionSlotsForTemplateConfig(envelope, blueprint)
	if err != nil {
		return nil, false, err
	}
	pending, pendingLead := false, false
	for _, slot := range slots {
		if strings.TrimSpace(slot.SessionID) == "" {
			pending = true
			if slot.Path == "lead_session_id" {
				pendingLead = true
			}
		}
	}
	if !pending {
		return teamRunMemberSpecs(config, envelope), false, nil
	}
	object, err := teamRunBindingConfig(envelope.Config, blueprint)
	if err != nil {
		return nil, false, err
	}
	if raw := object["members"]; len(raw) != 0 {
		var members []teamRunMemberSpec
		if err := json.Unmarshal(raw, &members); err != nil {
			return nil, false, fmt.Errorf("%w: decode Team Template members: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		config.Members = members
	}
	return teamRunMemberSpecsWithLead(config, envelope, pendingLead), pendingLead, nil
}

// The member index participates in projected IDs. Start, previews, dispatch
// and gate rework must all append an implicit lead in the same position.
func teamRunMemberSpecs(config teamRunStartConfig, envelope teamRunSnapshotEnvelope) []teamRunMemberSpec {
	return teamRunMemberSpecsWithLead(config, envelope, false)
}

func teamRunMemberSpecsWithLead(config teamRunStartConfig, envelope teamRunSnapshotEnvelope, pendingLead bool) []teamRunMemberSpec {
	members := make([]teamRunMemberSpec, 0, len(config.Members)+len(config.Teammates)+1)
	members = append(members, config.Members...)
	members = append(members, config.Teammates...)
	if (pendingLead || strings.TrimSpace(config.LeadSessionID) != "") && teamRunNeedsLeadTeammate(members, config) {
		members = append(members, teamRunMemberSpec{
			ID: "lead", Name: "Lead", Role: "lead",
			SessionID: strings.TrimSpace(config.LeadSessionID), State: string(RunWorkerStateIdle),
		})
	}
	return members
}

// teamRunNeedsLeadTeammate reports whether the Run assigns work to the lead
// role without an explicit lead member. The lead session lives in
// lead_session_id, but task assignees still need a projected teammate.
func teamRunNeedsLeadTeammate(memberSpecs []teamRunMemberSpec, config teamRunStartConfig) bool {
	for _, spec := range memberSpecs {
		if strings.EqualFold(strings.TrimSpace(spec.ID), "lead") {
			return false
		}
	}
	for _, task := range config.Tasks {
		if strings.EqualFold(strings.TrimSpace(task.Assignee), "lead") {
			return true
		}
	}
	return false
}

func projectionTaskByRawID(tasks []Task, id string) *Task {
	for index := range tasks {
		if tasks[index].ID == id {
			return &tasks[index]
		}
	}
	return nil
}

func (s *SQLiteStore) StartTeamRun(ctx context.Context, request TeamRunStartRequest) (*TeamRun, error) {
	if s != nil {
		s.teamRunSessionBindMu.Lock()
		defer s.teamRunSessionBindMu.Unlock()
	}
	// Goal-driven drafts are inert until a reviewed Plan has been applied.
	// Check this before provisioning Sessions so an invalid Start attempt has
	// no execution-container side effects.
	if s != nil {
		if current, err := s.GetTeamRun(ctx, request.OwnerID, request.RunID); err == nil &&
			teamRunIsDraft(current) {
			if mode, modeErr := TeamRunPlanningMode(*current); modeErr == nil &&
				mode == TeamTemplatePlanningModeGoalDriven {
				var envelope teamRunSnapshotEnvelope
				if json.Unmarshal(current.Snapshot, &envelope) == nil &&
					len(bytes.TrimSpace(envelope.PlanConfig)) == 0 {
					return nil, &TeamRunPreflightBlockedError{Findings: []PreflightFinding{{
						Severity:    PreflightSeverityBlocker,
						Code:        "team_plan_required",
						Message:     "The goal-driven Run has no applied Lead Plan yet.",
						Remediation: "Generate, review, and apply a Lead Plan before starting the Run.",
					}}}
				}
			}
		}
	}
	requestedVersion := request.ExpectedVersion
	preparedVersion, prepareErr := s.prepareTeamRunSessionBindings(ctx, request)
	if prepareErr != nil {
		return nil, prepareErr
	}
	request.ExpectedVersion = preparedVersion

	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return nil, err
	}
	runID := strings.TrimSpace(request.RunID)
	if runID == "" {
		return nil, fmt.Errorf("%w: run_id is required", ErrTeamResourceInvalid)
	}
	if request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: expected_version must be positive", ErrTeamResourceInvalid)
	}
	idempotencyKey := strings.TrimSpace(request.IdempotencyKey)
	if idempotencyKey == "" || len(idempotencyKey) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: idempotency_key is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	requestID := strings.TrimSpace(request.RequestID)
	if len(requestID) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: request_id must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	startKeyHash := digestTeamResource([]byte("start_team_run\x00" + ownerID + "\x00" + runID + "\x00" + idempotencyKey))
	requestBody := struct {
		Action          string `json:"action"`
		OwnerID         string `json:"owner_id"`
		WorkspaceID     string `json:"workspace_id"`
		RunID           string `json:"run_id"`
		ExpectedVersion int64  `json:"expected_version"`
	}{
		Action:          "start_team_run",
		OwnerID:         ownerID,
		WorkspaceID:     workspaceID,
		RunID:           runID,
		ExpectedVersion: requestedVersion,
	}
	requestBytes, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("encode Team Run Start request digest: %w", err)
	}
	requestDigest := digestTeamResource(requestBytes)
	operationID := deterministicTeamRunStartOperationID(startKeyHash)

	var started *TeamRun
	wakeEvents := make([]agentcontrol.WakeEvent, 0, 8)
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamRunTx(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if current == nil || current.WorkspaceID != workspaceID {
			return ErrTeamRunNotFound
		}

		// Idempotency is checked before the optimistic version so a client that
		// timed out after commit can safely replay with the original request.
		if current.StartIdempotencyKeyHash != "" {
			if current.StartIdempotencyKeyHash != startKeyHash {
				return ErrTeamRunInvalidTransition
			}
			if current.StartRequestDigest != requestDigest {
				return ErrTeamRunStartIdempotencyConflict
			}
			if strings.TrimSpace(current.StartOperationID) == "" {
				if _, err := tx.ExecContext(ctx, `
					UPDATE team_runs
					SET start_operation_id = ?
					WHERE id = ? AND owner_id = ? AND workspace_id = ?
				`, operationID, current.ID, ownerID, workspaceID); err != nil {
					return fmt.Errorf("backfill Team Run Start operation id: %w", err)
				}
				current.StartOperationID = operationID
			}
			if err := recoverTeamRunStartOperationRequestIDTx(ctx, tx, current); err != nil {
				return err
			}
			started = current
			return nil
		}
		if !teamRunIsDraft(current) {
			return ErrTeamRunInvalidTransition
		}
		if current.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, current.Version)
		}

		// Start freezes the Run by moving it out of draft. The Run snapshot is
		// already the single authoritative configuration and Plan record.
		if len(current.Snapshot) == 0 || digestTeamResource(current.Snapshot) != current.SnapshotChecksum {
			return ErrTeamRunSnapshotCorrupt
		}
		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(current.Snapshot, &envelope); err != nil {
			return fmt.Errorf("%w: decode snapshot for Start: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		projection, err := buildTeamRunProjection(*current, envelope, time.Now().UTC(), false)
		if err != nil {
			return err
		}
		if err := ensureTeamRunBudgetStateTx(ctx, tx, current.ID, projection.Run.UpdatedAt); err != nil {
			return err
		}
		// Verify bound sessions still exist before any write: otherwise Start
		// consumes the draft and only then fails each task with SESSION_NOT_FOUND.
		s.applySessionLivenessFindings(ctx, projection)
		if blockers := teamRunProjectionBlockers(projection.Findings); len(blockers) > 0 {
			return &TeamRunPreflightBlockedError{Findings: blockers}
		}

		matesByID := make(map[string]RunWorker, len(projection.Workers))
		for _, mate := range projection.Workers {
			if err := insertTeamRunWorkerTx(ctx, tx, mate); err != nil {
				return err
			}
			matesByID[mate.ID] = mate
		}
		for _, task := range projection.Tasks {
			var mate *RunWorker
			if assignee := taskAssigneeID(task); assignee != "" {
				candidate, exists := matesByID[assignee]
				if exists {
					mate = &candidate
				}
			}
			record := AgentControlTaskRecord(task, mate)
			if err := s.insertProjectedTaskRecordTx(ctx, tx, task, record, true); err != nil {
				return err
			}
		}
		for _, dependency := range projection.Dependencies {
			dependencyID := deterministicTeamRunProjectionID("dep_", current.ID, dependency.TaskID+"\x00"+dependency.DependsOnID, 0)
			result, err := tx.ExecContext(ctx, `
				INSERT INTO agent_control_task_dependencies (
					workflow, dependency_id, team_id, task_id, depends_on_id, created_at
				) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(workflow, task_id, depends_on_id) DO NOTHING
			`, agentcontrol.WorkflowSpawnTeam, dependencyID, projection.Run.ID, dependency.TaskID, dependency.DependsOnID, formatTime(projection.Run.UpdatedAt))
			if err != nil {
				return fmt.Errorf("insert Team Run dependency projection: %w", err)
			}
			affected, _ := result.RowsAffected()
			if affected == 0 {
				continue
			}
			seq, wake, err := appendTeamRunEventTx(ctx, tx, TeamEvent{
				Type:   TaskDependencyCreatedEvent,
				TeamID: projection.Run.ID,
				Payload: map[string]interface{}{
					"dependency_id": dependencyID,
					"task_id":       dependency.TaskID,
					"depends_on_id": dependency.DependsOnID,
					"team_id":       projection.Run.ID,
				},
				Timestamp: projection.Run.UpdatedAt,
			})
			if err != nil {
				return err
			}
			_ = seq
			wakeEvents = append(wakeEvents, wake)
		}
		if err := createTeamRunGatesTx(ctx, tx, *current, envelope, projection, projection.Run.UpdatedAt); err != nil {
			return err
		}

		startSeq, wake, err := appendTeamRunEventTx(ctx, tx, TeamEvent{
			Type:   "team.run.started",
			TeamID: projection.Run.ID,
			Payload: map[string]interface{}{
				"run_id":           current.ID,
				"operation_id":     operationID,
				"request_id":       requestID,
				"previous_version": current.Version,
				"version":          current.Version + 1,
				"status":           "active",
				"phase":            "running",
			},
			Timestamp: projection.Run.UpdatedAt,
		})
		if err != nil {
			return err
		}
		wakeEvents = append(wakeEvents, wake)

		result, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET status = ?, phase = ?, version = version + 1,
				event_seq = ?, summary_state = ?, start_idempotency_key_hash = ?, start_request_digest = ?,
				start_operation_id = ?, start_operation_request_id = ?,
				started_at = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND version = ?
			`, "active", "running", startSeq,
			TeamRunSummaryPending, startKeyHash, requestDigest, operationID, requestID,
			formatTime(projection.Run.UpdatedAt), formatTime(projection.Run.UpdatedAt),
			current.ID, ownerID, workspaceID, request.ExpectedVersion)
		if err != nil {
			return fmt.Errorf("update Team Run Start state: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected != 1 {
			return fmt.Errorf("%w: expected %d", ErrTeamRunVersionConflict, request.ExpectedVersion)
		}
		started, err = loadTeamRunTx(ctx, tx, ownerID, current.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, wake := range wakeEvents {
		s.notifyAgentControlWakeWatchers(wake)
	}
	return started, nil
}

// PreflightTeamRun evaluates the immutable Run snapshot without mutating the
// Run or creating execution state. Start repeats the same validation inside
// its write transaction; this method is an explanatory read surface, not a
// client-controlled readiness override.
func (s *SQLiteStore) PreflightTeamRun(ctx context.Context, request TeamRunPreflightRequest) (*TeamRunPreflightReport, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return nil, err
	}
	runID := strings.TrimSpace(request.RunID)
	if runID == "" {
		return nil, fmt.Errorf("%w: run_id is required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamRunNotFound
	}

	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	run, err := loadTeamRun(ctx, db, ownerID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, ErrTeamRunNotFound
	}

	report := &TeamRunPreflightReport{
		RunID:                  run.ID,
		Version:                run.Version,
		Status:                 run.Status,
		Phase:                  run.Phase,
		SnapshotSchema:         run.SnapshotSchema,
		RoutePreviewCapability: PreflightRouteCapabilityDisabled,
	}
	add := func(finding PreflightFinding) {
		if finding.RunID == "" {
			finding.RunID = run.ID
		}
		report.Findings = append(report.Findings, finding)
	}

	if !teamRunIsDraft(run) {
		add(PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        "team_run_not_draft",
			Message:     "Only a draft Team Run can be preflighted for Start.",
			Remediation: "Create a new Team Run draft for another execution.",
		})
		finalizeTeamRunPreflightReport(report)
		return report, nil
	}

	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(run.Snapshot, &envelope); err != nil {
		add(PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        "team_run_snapshot_invalid",
			Message:     "The Team Run snapshot cannot be decoded for Start.",
			Remediation: "Create a new Run from a valid Team Template/configuration.",
		})
		finalizeTeamRunPreflightReport(report)
		return report, nil
	}
	previewProvisioning := s.teamRunSessionProvisioner() != nil
	projection, err := buildTeamRunProjection(*run, envelope, time.Now().UTC(), previewProvisioning)
	if err != nil {
		add(PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        "team_run_snapshot_invalid",
			Message:     "The Team Run snapshot cannot be projected into the Runtime.",
			Remediation: "Repair the Team Template/configuration and create a new Run draft.",
		})
		finalizeTeamRunPreflightReport(report)
		return report, nil
	}
	// Report dead session bindings here so the UI can block Start instead of
	// letting the operator discover them through a failed terminal Run.
	s.applySessionLivenessFindings(ctx, projection)
	for _, finding := range projection.Findings {
		add(finding)
	}
	if resolver := s.teamRunRouteResolver(); resolver != nil {
		workersByID := make(map[string]RunWorker, len(projection.Workers))
		for _, mate := range projection.Workers {
			workersByID[mate.ID] = mate
		}
		routePreviewService := PreflightService{RouteResolver: resolver}
		report.RoutePreviews, report.RoutePreviewCapability =
			routePreviewService.previewTaskRoutes(
				ctx,
				projection.Run,
				projection.Tasks,
				workersByID,
				previewProvisioning,
				func(finding PreflightFinding) {
					if strings.TrimSpace(finding.RunID) == "" {
						finding.RunID = projection.Run.ID
					}
					add(finding)
				},
			)
	}
	finalizeTeamRunPreflightReport(report)
	return report, nil
}

func finalizeTeamRunPreflightReport(report *TeamRunPreflightReport) {
	if report == nil {
		return
	}
	sort.SliceStable(report.Findings, func(i, j int) bool {
		return preflightFindingLess(report.Findings[i], report.Findings[j])
	})
	unique := report.Findings[:0]
	seen := make(map[string]struct{}, len(report.Findings))
	for _, finding := range report.Findings {
		key := preflightFindingKey(finding)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, finding)
	}
	report.Findings = append([]PreflightFinding(nil), unique...)
	report.Blockers = make([]PreflightFinding, 0)
	report.Warnings = make([]PreflightFinding, 0)
	report.Infos = make([]PreflightFinding, 0)
	for _, finding := range report.Findings {
		switch finding.Severity {
		case PreflightSeverityBlocker:
			report.Blockers = append(report.Blockers, finding)
		case PreflightSeverityWarning:
			report.Warnings = append(report.Warnings, finding)
		case PreflightSeverityInfo:
			report.Infos = append(report.Infos, finding)
		}
	}
	report.BlockerCount = len(report.Blockers)
	report.WarningCount = len(report.Warnings)
	report.InfoCount = len(report.Infos)
	report.Ready = report.Status == TeamRunStatusDraft &&
		report.Phase == TeamRunPhaseDraft &&
		report.BlockerCount == 0
}

func teamRunProjectionBlockers(findings []PreflightFinding) []PreflightFinding {
	blockers := make([]PreflightFinding, 0)
	for _, finding := range findings {
		if finding.Severity == PreflightSeverityBlocker {
			blockers = append(blockers, finding)
		}
	}
	return blockers
}

func insertTeamRunWorkerTx(ctx context.Context, tx *sql.Tx, mate RunWorker) error {
	capabilitiesJSON, err := encodeStringSlice(mate.Capabilities)
	if err != nil {
		return err
	}
	if mate.CreatedAt.IsZero() {
		mate.CreatedAt = time.Now().UTC()
	}
	if mate.UpdatedAt.IsZero() {
		mate.UpdatedAt = mate.CreatedAt
	}
	if mate.State == "" {
		mate.State = RunWorkerStateIdle
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO team_run_workers (
			id, run_id, name, member_key, session_id, state, last_heartbeat, capabilities_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			member_key = excluded.member_key,
			session_id = excluded.session_id,
			state = excluded.state,
			last_heartbeat = excluded.last_heartbeat,
			capabilities_json = excluded.capabilities_json,
			updated_at = excluded.updated_at
	`, mate.ID, mate.TeamID, mate.Name, mate.MemberKey, mate.SessionID, string(mate.State),
		formatTime(mate.LastHeartbeat), capabilitiesJSON, formatTime(mate.CreatedAt), formatTime(mate.UpdatedAt))
	if err != nil {
		return fmt.Errorf("insert Team Run worker: %w", err)
	}
	return nil
}

func appendTeamRunEventTx(ctx context.Context, tx *sql.Tx, event TeamEvent) (int64, agentcontrol.WakeEvent, error) {
	teamID := strings.TrimSpace(event.TeamID)
	eventType := strings.TrimSpace(event.Type)
	if teamID == "" || eventType == "" {
		return 0, agentcontrol.WakeEvent{}, fmt.Errorf("Team Run event team id and type are required")
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	payloadJSON, err := encodeMetadata(event.Payload)
	if err != nil {
		return 0, agentcontrol.WakeEvent{}, err
	}
	createdAt := formatTime(event.Timestamp)
	var seq int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(seq), 0) + 1 FROM team_run_events WHERE run_id = ?
	`, teamID).Scan(&seq); err != nil {
		return 0, agentcontrol.WakeEvent{}, fmt.Errorf("next Team Run event seq: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO team_run_events (run_id, seq, type, payload_json, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, teamID, seq, eventType, payloadJSON, createdAt); err != nil {
		return 0, agentcontrol.WakeEvent{}, fmt.Errorf("insert Team Run event: %w", err)
	}
	if strings.HasPrefix(eventType, "task.") {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO agent_control_task_graph_events (
				workflow, team_id, team_seq, type, payload_json, created_at
			) VALUES (?, ?, ?, ?, ?, ?)
		`, agentcontrol.WorkflowSpawnTeam, teamID, seq, eventType, payloadJSON, createdAt); err != nil {
			return 0, agentcontrol.WakeEvent{}, fmt.Errorf("insert Team Run graph event: %w", err)
		}
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO agent_control_wake_events (
			workflow, kind, team_id, team_seq, event_kind, status, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
	`, agentcontrol.WorkflowSpawnTeam, agentcontrol.WakeKindTeam, teamID, seq, eventType, "", createdAt)
	if err != nil {
		return 0, agentcontrol.WakeEvent{}, fmt.Errorf("insert Team Run wake event: %w", err)
	}
	wakeSeq, err := result.LastInsertId()
	if err != nil {
		return 0, agentcontrol.WakeEvent{}, fmt.Errorf("Team Run wake event id: %w", err)
	}
	return seq, agentcontrol.WakeEvent{
		Seq:       wakeSeq,
		Workflow:  agentcontrol.WorkflowSpawnTeam,
		Kind:      agentcontrol.WakeKindTeam,
		TeamID:    teamID,
		TeamSeq:   seq,
		EventKind: eventType,
		CreatedAt: event.Timestamp,
	}.Normalize(), nil
}

var _ TeamRunStarter = (*SQLiteStore)(nil)
var _ TeamRunPreflighter = (*SQLiteStore)(nil)
