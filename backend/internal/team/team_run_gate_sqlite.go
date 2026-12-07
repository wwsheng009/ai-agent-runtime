package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

var errGateReworkCapacity = errors.New("gate rework capacity exhausted")

func createTeamRunGatesTx(
	ctx context.Context,
	tx *sql.Tx,
	run TeamRun,
	envelope teamRunSnapshotEnvelope,
	projection *teamRunProjection,
	now time.Time,
) error {
	if len(envelope.PlanConfig) == 0 {
		return nil
	}
	_, planConfig, findings := ValidateTeamPlanJSON(envelope.PlanConfig)
	if len(findings) > 0 {
		return &TeamPlanValidationError{Findings: findings}
	}
	if len(planConfig.Gates) == 0 {
		return nil
	}
	var config teamRunStartConfig
	if err := json.Unmarshal(envelope.Config, &config); err != nil {
		return fmt.Errorf("%w: decode Run config for gates: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	taskIDs := teamRunProjectedTaskIDs(run.ID, config.Tasks)
	roleMembers := make(map[string]string, len(planConfig.RoleAssignments))
	for _, assignment := range planConfig.RoleAssignments {
		roleMembers[strings.TrimSpace(assignment.Role)] = strings.TrimSpace(assignment.MemberKey)
	}
	for _, gate := range planConfig.Gates {
		reviewTaskID := ""
		if raw := strings.TrimSpace(gate.ReviewTaskID); raw != "" {
			projected, exists := taskIDs[raw]
			if !exists {
				return fmt.Errorf("%w: gate review task %q is missing from the executable snapshot", ErrTeamRunSnapshotCorrupt, raw)
			}
			reviewTaskID = projected
		}
		if reviewTaskID == "" {
			return fmt.Errorf("%w: gate %q has no review task", ErrTeamRunSnapshotCorrupt, gate.GateKey)
		}
		reviewerMemberKey := strings.TrimSpace(roleMembers[gate.ReviewerRole])
		if reviewerMemberKey == "" {
			return fmt.Errorf("%w: gate %q reviewer role %q has no role assignment", ErrTeamRunSnapshotCorrupt, gate.GateKey, gate.ReviewerRole)
		}
		phaseTaskIDs := make([]string, 0, len(gate.TaskIDs))
		for _, rawID := range gate.TaskIDs {
			if projected, exists := taskIDs[rawID]; exists {
				phaseTaskIDs = append(phaseTaskIDs, projected)
			}
		}

		row := TeamRunGate{
			ID:                "gate_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			RunID:             run.ID,
			LegacyTeamID:      projection.Team.ID,
			GateKey:           gate.GateKey,
			PhaseKey:          gate.PhaseKey,
			Condition:         gate.Condition,
			OnFail:            gate.OnFail,
			ReviewerMemberKey: reviewerMemberKey,
			ReviewTaskID:      reviewTaskID,
			PhaseTaskIDs:      phaseTaskIDs,
			Status:            TeamRunGateStatusPending,
			MaxFixCycles:      planConfig.Limits.MaxFixCycles,
			Version:           1,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		phaseJSON, err := json.Marshal(row.PhaseTaskIDs)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_run_gates (
				id, run_id, legacy_team_id, gate_key, phase_key, condition, on_fail,
				reviewer_member_key, review_task_id, phase_task_ids_json, status,
				verdict, fix_cycle, max_fix_cycles, findings_json, version, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, ?, '[]', 1, ?, ?)
			ON CONFLICT(run_id, gate_key) DO NOTHING
		`, row.ID, row.RunID, row.LegacyTeamID, row.GateKey, row.PhaseKey, row.Condition,
			row.OnFail, row.ReviewerMemberKey, row.ReviewTaskID, string(phaseJSON),
			row.Status, row.MaxFixCycles, formatTime(now), formatTime(now)); err != nil {
			return fmt.Errorf("insert Team Run gate: %w", err)
		}
	}
	return nil
}

func (s *SQLiteStore) ListTeamRunGates(ctx context.Context, ownerID, workspaceID, runID string) ([]TeamRunGate, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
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
	run, err := loadTeamRun(ctx, db, ownerID, strings.TrimSpace(runID))
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, ErrTeamRunNotFound
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, run_id, legacy_team_id, gate_key, phase_key, condition, on_fail,
			reviewer_member_key, review_task_id, phase_task_ids_json, status, verdict,
			fix_cycle, max_fix_cycles, findings_json, version, created_at, updated_at
		FROM team_run_gates WHERE run_id = ? ORDER BY phase_key, gate_key
	`, run.ID)
	if err != nil {
		return nil, fmt.Errorf("list Team Run gates: %w", err)
	}
	defer rows.Close()
	gates := make([]TeamRunGate, 0)
	for rows.Next() {
		gate, err := scanTeamRunGate(rows)
		if err != nil {
			return nil, err
		}
		gates = append(gates, *gate)
	}
	return gates, rows.Err()
}

func (s *SQLiteStore) ApplyReviewGateOutcome(
	ctx context.Context,
	legacyTeamID, reviewTaskID string,
	outcome TaskOutcomeContract,
) error {
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	reviewTaskID = strings.TrimSpace(reviewTaskID)
	if legacyTeamID == "" || reviewTaskID == "" || strings.TrimSpace(outcome.ReviewVerdict) == "" {
		return nil
	}
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		gate, err := loadTeamRunGateByReviewTaskTx(ctx, tx, legacyTeamID, reviewTaskID)
		if err != nil {
			return err
		}
		if gate == nil {
			return nil
		}
		if gate.Status == TeamRunGateStatusApproved || gate.Status == TeamRunGateStatusFailed {
			return nil
		}
		now := time.Now().UTC()
		findingsJSON := string(encodeTaskReviewFindings(outcome.ReviewFindings))
		switch outcome.ReviewVerdict {
		case "approved":
			if _, err := tx.ExecContext(ctx, `
				UPDATE team_run_gates
				SET status = ?, verdict = ?, findings_json = ?, version = version + 1, updated_at = ?
				WHERE id = ? AND version = ?
			`, TeamRunGateStatusApproved, outcome.ReviewVerdict, findingsJSON, formatTime(now), gate.ID, gate.Version); err != nil {
				return fmt.Errorf("approve Team Run gate: %w", err)
			}
			return appendGateEventTx(ctx, tx, gate, "team.gate.approved", outcome, now)
		case "blocked":
			if _, err := tx.ExecContext(ctx, `
				UPDATE team_run_gates
				SET status = ?, verdict = ?, findings_json = ?, version = version + 1, updated_at = ?
				WHERE id = ? AND version = ?
			`, TeamRunGateStatusFailed, outcome.ReviewVerdict, findingsJSON, formatTime(now), gate.ID, gate.Version); err != nil {
				return fmt.Errorf("fail blocked Team Run gate: %w", err)
			}
			return appendGateEventTx(ctx, tx, gate, "team.gate.failed", outcome, now)
		case "changes_requested":
			if gate.FixCycle >= gate.MaxFixCycles {
				if _, err := tx.ExecContext(ctx, `
					UPDATE team_run_gates
					SET status = ?, verdict = ?, findings_json = ?, version = version + 1, updated_at = ?
					WHERE id = ? AND version = ?
				`, TeamRunGateStatusFailed, outcome.ReviewVerdict, findingsJSON, formatTime(now), gate.ID, gate.Version); err != nil {
					return fmt.Errorf("fail exhausted Team Run gate: %w", err)
				}
				return appendGateEventTx(ctx, tx, gate, "team.gate.exhausted", outcome, now)
			}
			nextReviewTaskID, err := s.createGateReworkTx(ctx, tx, *gate, outcome, now)
			if err != nil {
				if errors.Is(err, errGateReworkCapacity) {
					if _, updateErr := tx.ExecContext(ctx, `
						UPDATE team_run_gates
						SET status = ?, verdict = ?, findings_json = ?, version = version + 1, updated_at = ?
						WHERE id = ? AND version = ?
					`, TeamRunGateStatusFailed, outcome.ReviewVerdict, findingsJSON,
						formatTime(now), gate.ID, gate.Version); updateErr != nil {
						return fmt.Errorf("fail capacity-exhausted Team Run gate: %w", updateErr)
					}
					return appendGateEventTx(ctx, tx, gate, "team.gate.capacity_exhausted", outcome, now)
				}
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE team_run_gates
				SET status = ?, verdict = ?, findings_json = ?, fix_cycle = fix_cycle + 1,
					review_task_id = ?, version = version + 1, updated_at = ?
				WHERE id = ? AND version = ?
			`, TeamRunGateStatusFixRequired, outcome.ReviewVerdict, findingsJSON, nextReviewTaskID,
				formatTime(now), gate.ID, gate.Version); err != nil {
				return fmt.Errorf("schedule Team Run gate rework: %w", err)
			}
			return appendGateEventTx(ctx, tx, gate, "team.gate.fix_required", outcome, now)
		default:
			return nil
		}
	})
}

func (s *SQLiteStore) FailReviewGate(ctx context.Context, legacyTeamID, reviewTaskID, reason string) error {
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	reviewTaskID = strings.TrimSpace(reviewTaskID)
	if legacyTeamID == "" || reviewTaskID == "" {
		return nil
	}
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		gate, err := loadTeamRunGateByReviewTaskTx(ctx, tx, legacyTeamID, reviewTaskID)
		if err != nil {
			return err
		}
		if gate == nil || gate.Status == TeamRunGateStatusApproved || gate.Status == TeamRunGateStatusFailed {
			return nil
		}
		now := time.Now().UTC()
		findings := []TaskReviewFinding{{
			Severity: "high",
			Summary:  truncateLine(firstNonEmptyString(strings.TrimSpace(reason), "Review task failed before submitting a verdict"), 4096),
		}}
		findingsJSON := string(encodeTaskReviewFindings(findings))
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_run_gates
			SET status = ?, verdict = '', findings_json = ?, version = version + 1, updated_at = ?
			WHERE id = ? AND version = ?
		`, TeamRunGateStatusFailed, findingsJSON, formatTime(now), gate.ID, gate.Version); err != nil {
			return fmt.Errorf("fail Team Run gate after review failure: %w", err)
		}
		_, _, err = appendTeamRunEventTx(ctx, tx, TeamEvent{
			Type:   "team.gate.review_failed",
			TeamID: gate.LegacyTeamID,
			Payload: map[string]interface{}{
				"run_id":         gate.RunID,
				"gate_key":       gate.GateKey,
				"review_task_id": gate.ReviewTaskID,
				"fix_cycle":      gate.FixCycle,
				"reason":         truncateLine(strings.TrimSpace(reason), 512),
			},
			Timestamp: now,
		})
		return err
	})
}

func appendGateEventTx(ctx context.Context, tx *sql.Tx, gate *TeamRunGate, eventType string, outcome TaskOutcomeContract, now time.Time) error {
	if gate == nil {
		return nil
	}
	_, _, err := appendTeamRunEventTx(ctx, tx, TeamEvent{
		Type:   eventType,
		TeamID: gate.LegacyTeamID,
		Payload: map[string]interface{}{
			"run_id":         gate.RunID,
			"gate_key":       gate.GateKey,
			"review_task_id": gate.ReviewTaskID,
			"verdict":        outcome.ReviewVerdict,
			"fix_cycle":      gate.FixCycle,
		},
		Timestamp: now,
	})
	return err
}

func (s *SQLiteStore) createGateReworkTx(
	ctx context.Context,
	tx *sql.Tx,
	gate TeamRunGate,
	outcome TaskOutcomeContract,
	now time.Time,
) (string, error) {
	run, config, planConfig, err := loadGateRunContextTx(ctx, tx, gate.RunID)
	if err != nil {
		return "", err
	}
	if run.LegacyTeamID != gate.LegacyTeamID {
		return "", fmt.Errorf("%w: gate legacy team does not match Run", ErrTeamRunSnapshotCorrupt)
	}
	taskCount, err := countTeamTasksTx(ctx, tx, gate.LegacyTeamID)
	if err != nil {
		return "", err
	}
	dynamicTaskCount := taskCount - len(planConfig.Tasks)
	if dynamicTaskCount < 0 {
		dynamicTaskCount = 0
	}
	dynamicLimit := planConfig.Limits.MaxDynamicTasks
	if taskCount+2 > planConfig.Limits.MaxTasks {
		return "", fmt.Errorf("%w: gate rework exceeds max_tasks", errGateReworkCapacity)
	}
	if dynamicTaskCount+2 > dynamicLimit {
		return "", fmt.Errorf("%w: gate rework exceeds max_dynamic_tasks", errGateReworkCapacity)
	}

	var phaseTasks []TeamPlanTask
	phaseTaskSet := make(map[string]struct{}, len(gate.PhaseTaskIDs))
	for _, id := range gate.PhaseTaskIDs {
		phaseTaskSet[id] = struct{}{}
	}
	for _, task := range planConfig.Tasks {
		projected := teamRunProjectedTaskIDs(run.ID, config.Tasks)[task.ID]
		if _, exists := phaseTaskSet[projected]; exists {
			phaseTasks = append(phaseTasks, task)
		}
	}
	if len(phaseTasks) == 0 {
		return "", fmt.Errorf("gate rework has no phase tasks")
	}
	fixAssignee := ""
	for _, task := range phaseTasks {
		assignee := strings.TrimSpace(task.Assignee)
		if assignee != "" && assignee != gate.ReviewerMemberKey {
			fixAssignee = assignee
			break
		}
	}
	if fixAssignee == "" {
		fixAssignee = strings.TrimSpace(phaseTasks[0].Assignee)
	}
	reviewerAssignee := strings.TrimSpace(gate.ReviewerMemberKey)
	fixMemberID, fixExists := teamRunProjectedMemberIDs(run.ID, config)[fixAssignee]
	reviewerMemberID, reviewerExists := teamRunProjectedMemberIDs(run.ID, config)[reviewerAssignee]
	if !fixExists || !reviewerExists {
		return "", fmt.Errorf("gate rework assignee is missing from runtime members")
	}

	fixRawID := fmt.Sprintf("%s.fix-%d", gate.PhaseKey, gate.FixCycle+1)
	reviewRawID := fmt.Sprintf("%s.review-%d", gate.PhaseKey, gate.FixCycle+2)
	modelTaskCount := len(config.Tasks)
	fixTaskID := deterministicTeamRunProjectionID("task_", run.ID, fixRawID, modelTaskCount+gate.FixCycle*2)
	reviewTaskID := deterministicTeamRunProjectionID("task_", run.ID, reviewRawID, modelTaskCount+gate.FixCycle*2+1)

	readPaths := make([]string, 0)
	writePaths := make([]string, 0)
	readSeen := make(map[string]struct{})
	writeSeen := make(map[string]struct{})
	for _, task := range phaseTasks {
		for _, value := range task.ReadPaths {
			if _, exists := readSeen[value]; !exists {
				readSeen[value] = struct{}{}
				readPaths = append(readPaths, value)
			}
		}
		for _, value := range task.WritePaths {
			if _, exists := writeSeen[value]; !exists {
				writeSeen[value] = struct{}{}
				writePaths = append(writePaths, value)
			}
		}
	}
	findingLines := make([]string, 0, len(outcome.ReviewFindings))
	for _, finding := range outcome.ReviewFindings {
		line := strings.TrimSpace(finding.Summary)
		if finding.File != "" {
			line = finding.File + ": " + line
		}
		if line != "" {
			findingLines = append(findingLines, line)
		}
	}
	sort.Strings(findingLines)
	fixGoal := "Address the review findings for gate " + gate.GateKey + " and report completion with evidence."
	if len(findingLines) > 0 {
		fixGoal += " Findings: " + strings.Join(findingLines, "; ")
	}
	fixTask := Task{
		ID:           fixTaskID,
		TeamID:       gate.LegacyTeamID,
		Title:        "Fix review findings",
		Goal:         truncateLine(fixGoal, maxTeamRunGoalLength),
		TaskType:     "gate_fix",
		TaskSubject:  gate.GateKey,
		Status:       TaskStatusPending,
		Priority:     1000,
		ReadPaths:    readPaths,
		WritePaths:   writePaths,
		Deliverables: []string{"fix"},
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	reviewTask := Task{
		ID:           reviewTaskID,
		TeamID:       gate.LegacyTeamID,
		Title:        "Re-review gate findings",
		Goal:         "Review the bounded fix for gate " + gate.GateKey + " and report review_verdict with findings and evidence.",
		TaskType:     "review_gate",
		TaskSubject:  gate.GateKey,
		Status:       TaskStatusPending,
		Priority:     1001,
		ReadPaths:    readPaths,
		WritePaths:   nil,
		Deliverables: []string{"review_verdict", "review_findings"},
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	assignee := fixMemberID
	fixTask.Assignee = &assignee
	reviewAssignee := reviewerMemberID
	reviewTask.Assignee = &reviewAssignee

	fixMate, err := loadTeamRunTeammateTx(ctx, tx, gate.LegacyTeamID, fixMemberID)
	if err != nil {
		return "", err
	}
	reviewMate, err := loadTeamRunTeammateTx(ctx, tx, gate.LegacyTeamID, reviewerMemberID)
	if err != nil {
		return "", err
	}
	if err := s.insertAgentControlTaskRecordTx(ctx, tx, fixTask, AgentControlTaskRecord(fixTask, fixMate), true); err != nil {
		return "", err
	}
	if err := s.insertAgentControlTaskRecordTx(ctx, tx, reviewTask, AgentControlTaskRecord(reviewTask, reviewMate), true); err != nil {
		return "", err
	}
	for _, dependency := range []struct {
		taskID      string
		dependsOnID string
	}{
		{fixTaskID, gate.ReviewTaskID},
		{reviewTaskID, fixTaskID},
	} {
		dependencyID := deterministicTeamRunProjectionID("dep_", run.ID, dependency.taskID+"\x00"+dependency.dependsOnID, 0)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_control_task_dependencies (
				workflow, dependency_id, team_id, task_id, depends_on_id, created_at
			) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(workflow, task_id, depends_on_id) DO NOTHING
		`, agentcontrol.WorkflowSpawnTeam, dependencyID, gate.LegacyTeamID,
			dependency.taskID, dependency.dependsOnID, formatTime(now)); err != nil {
			return "", fmt.Errorf("insert gate rework dependency: %w", err)
		}
	}

	return reviewTaskID, nil
}

func loadGateRunContextTx(ctx context.Context, tx *sql.Tx, runID string) (*TeamRun, teamRunStartConfig, TeamPlanConfig, error) {
	run, err := loadTeamRunByIDTx(ctx, tx, runID)
	if err != nil {
		return nil, teamRunStartConfig{}, TeamPlanConfig{}, err
	}
	if run == nil {
		return nil, teamRunStartConfig{}, TeamPlanConfig{}, ErrTeamRunNotFound
	}
	snapshot := append([]byte(nil), run.Snapshot...)
	if strings.TrimSpace(run.ExecutionSnapshotID) != "" {
		executionSnapshot, err := loadTeamRunExecutionSnapshotTx(ctx, tx, run.ID)
		if err != nil {
			return nil, teamRunStartConfig{}, TeamPlanConfig{}, err
		}
		if executionSnapshot != nil {
			if digestTeamResource(executionSnapshot.Snapshot) != executionSnapshot.Checksum {
				return nil, teamRunStartConfig{}, TeamPlanConfig{}, ErrTeamRunSnapshotCorrupt
			}
			snapshot = append([]byte(nil), executionSnapshot.Snapshot...)
		}
	}
	if len(snapshot) == 0 {
		return nil, teamRunStartConfig{}, TeamPlanConfig{}, ErrTeamRunSnapshotCorrupt
	}
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(snapshot, &envelope); err != nil {
		return nil, teamRunStartConfig{}, TeamPlanConfig{}, fmt.Errorf("%w: decode frozen snapshot for gate rework: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	var config teamRunStartConfig
	if err := json.Unmarshal(envelope.Config, &config); err != nil {
		return nil, teamRunStartConfig{}, TeamPlanConfig{}, fmt.Errorf("%w: decode frozen config for gate rework: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if len(envelope.PlanConfig) == 0 {
		return nil, teamRunStartConfig{}, TeamPlanConfig{}, fmt.Errorf("%w: frozen snapshot has no Plan config", ErrTeamRunSnapshotCorrupt)
	}
	_, planConfig, findings := ValidateTeamPlanJSON(envelope.PlanConfig)
	if len(findings) > 0 {
		return nil, teamRunStartConfig{}, TeamPlanConfig{}, &TeamPlanValidationError{Findings: findings}
	}
	return run, config, planConfig, nil
}

func loadTeamRunByIDTx(ctx context.Context, tx *sql.Tx, runID string) (*TeamRun, error) {
	return scanTeamRun(tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, COALESCE(source_session_id, ''), COALESCE(requested_by, ''),
			COALESCE(definition_id, ''), definition_version,
			COALESCE(legacy_team_id, ''), goal, status, phase, compatibility_mode,
			snapshot_schema_version, config_snapshot_json, snapshot_checksum, version,
			event_seq, summary_state, idempotency_key_hash, request_digest,
			COALESCE(request_id, ''), created_at, started_at, terminal_at,
			COALESCE(start_idempotency_key_hash, ''), COALESCE(start_request_digest, ''),
			COALESCE(start_operation_id, ''), COALESCE(start_operation_request_id, ''),
			COALESCE(plan_edit_revision, 0), COALESCE(execution_snapshot_id, ''),
			COALESCE(execution_snapshot_checksum, ''), COALESCE(retry_of_run_id, ''),
			COALESCE(attempt_number, 1), COALESCE(last_operation_id, '')
		FROM team_runs WHERE id = ?
	`, runID))
}

func loadTeamRunGateByReviewTaskTx(ctx context.Context, tx *sql.Tx, legacyTeamID, reviewTaskID string) (*TeamRunGate, error) {
	return scanTeamRunGate(tx.QueryRowContext(ctx, `
		SELECT id, run_id, legacy_team_id, gate_key, phase_key, condition, on_fail,
			reviewer_member_key, review_task_id, phase_task_ids_json, status, verdict,
			fix_cycle, max_fix_cycles, findings_json, version, created_at, updated_at
		FROM team_run_gates
		WHERE legacy_team_id = ? AND review_task_id = ?
		LIMIT 1
	`, legacyTeamID, reviewTaskID))
}

func countFailedTeamRunGatesTx(ctx context.Context, tx *sql.Tx, legacyTeamID string) (int, error) {
	var count int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM team_run_gates WHERE legacy_team_id = ? AND status = ?
	`, legacyTeamID, TeamRunGateStatusFailed).Scan(&count); err != nil {
		return 0, fmt.Errorf("count failed Team Run gates: %w", err)
	}
	return count, nil
}

type teamRunGateScanner interface {
	Scan(dest ...interface{}) error
}

func scanTeamRunGate(row teamRunGateScanner) (*TeamRunGate, error) {
	var (
		gate         TeamRunGate
		phaseJSON    string
		findingsJSON string
		createdAt    string
		updatedAt    string
	)
	if err := row.Scan(
		&gate.ID, &gate.RunID, &gate.LegacyTeamID, &gate.GateKey, &gate.PhaseKey,
		&gate.Condition, &gate.OnFail, &gate.ReviewerMemberKey, &gate.ReviewTaskID,
		&phaseJSON, &gate.Status, &gate.Verdict, &gate.FixCycle, &gate.MaxFixCycles,
		&findingsJSON, &gate.Version, &createdAt, &updatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("scan Team Run gate: %w", err)
	}
	_ = json.Unmarshal([]byte(phaseJSON), &gate.PhaseTaskIDs)
	_ = json.Unmarshal([]byte(findingsJSON), &gate.Findings)
	gate.CreatedAt = parseTime(createdAt)
	gate.UpdatedAt = parseTime(updatedAt)
	return &gate, nil
}

func teamRunProjectedTaskIDs(runID string, tasks []teamRunTaskSpec) map[string]string {
	result := make(map[string]string, len(tasks))
	for index, task := range tasks {
		rawID := strings.TrimSpace(task.ID)
		if rawID == "" {
			rawID = fmt.Sprintf("task-%d", index+1)
		}
		result[rawID] = deterministicTeamRunProjectionID("task_", runID, rawID, index)
	}
	return result
}

func teamRunProjectedMemberIDs(runID string, config teamRunStartConfig) map[string]string {
	members := append([]teamRunMemberSpec(nil), config.Members...)
	members = append(members, config.Teammates...)
	result := make(map[string]string, len(members))
	for index, member := range members {
		rawID := strings.TrimSpace(member.ID)
		if rawID == "" {
			rawID = fmt.Sprintf("member-%d", index+1)
		}
		result[rawID] = deterministicTeamRunProjectionID("mate_", runID, rawID, index)
	}
	return result
}

func loadTeamRunTeammateTx(ctx context.Context, tx *sql.Tx, teamID, teammateID string) (*Teammate, error) {
	var (
		mate          Teammate
		state         string
		lastHeartbeat string
		capabilities  string
		createdAt     string
		updatedAt     string
	)
	err := tx.QueryRowContext(ctx, `
		SELECT id, team_id, name, profile, session_id, state, last_heartbeat, capabilities_json, created_at, updated_at
		FROM teammates WHERE team_id = ? AND id = ?
	`, teamID, teammateID).Scan(
		&mate.ID, &mate.TeamID, &mate.Name, &mate.Profile, &mate.SessionID,
		&state, &lastHeartbeat, &capabilities, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("load gate rework teammate: %w", err)
	}
	mate.State = TeammateState(state)
	mate.LastHeartbeat = parseTime(lastHeartbeat)
	mate.Capabilities = decodeStringSlice(capabilities)
	mate.CreatedAt = parseTime(createdAt)
	mate.UpdatedAt = parseTime(updatedAt)
	return &mate, nil
}

var _ TeamReviewGateApplier = (*SQLiteStore)(nil)
var _ TeamReviewGateFailureApplier = (*SQLiteStore)(nil)
var _ TeamRunGateReader = (*SQLiteStore)(nil)
