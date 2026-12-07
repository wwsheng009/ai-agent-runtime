package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

type teamRunBudgetQueryer interface {
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

func ensureTeamRunBudgetStateTx(ctx context.Context, tx *sql.Tx, runID, legacyTeamID string, now time.Time) error {
	runID = strings.TrimSpace(runID)
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	if runID == "" || legacyTeamID == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO team_run_budget_state (
			run_id, legacy_team_id, exhausted_at, exhausted_reason, created_at, updated_at
		) VALUES (?, ?, NULL, '', ?, ?)
		ON CONFLICT(run_id) DO NOTHING
	`, runID, legacyTeamID, formatTime(now), formatTime(now)); err != nil {
		return fmt.Errorf("ensure Team Run budget state: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetTeamRunBudget(ctx context.Context, ownerID, workspaceID, runID string) (*TeamRunBudgetStatus, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	runID = strings.TrimSpace(runID)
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
	return loadTeamRunBudgetStatus(ctx, db, run, time.Now().UTC())
}

func (s *SQLiteStore) GetTeamRunBudgetByTeamID(ctx context.Context, legacyTeamID string) (*TeamRunBudgetStatus, error) {
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	if legacyTeamID == "" {
		return nil, nil
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	run, err := loadTeamRunByLegacyTeamID(ctx, db, legacyTeamID)
	if err != nil || run == nil {
		return nil, err
	}
	return loadTeamRunBudgetStatus(ctx, db, run, time.Now().UTC())
}

func (s *SQLiteStore) RecordTeamRunTaskUsage(ctx context.Context, legacyTeamID string, usage TeamRunTaskUsageRecord) (*TeamRunBudgetStatus, error) {
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	usage = normalizeTeamRunTaskUsage(usage)
	if legacyTeamID == "" || usage.TaskID == "" {
		return nil, fmt.Errorf("%w: legacy_team_id and task_id are required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var status *TeamRunBudgetStatus
	err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		run, err := loadTeamRunByLegacyTeamID(ctx, tx, legacyTeamID)
		if err != nil {
			return err
		}
		if run == nil {
			return ErrTeamRunNotFound
		}
		if err := ensureTeamRunBudgetStateTx(ctx, tx, run.ID, legacyTeamID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_run_usage (
				run_id, legacy_team_id, task_id, agent_id, task_attempt,
				token_total, tool_calls, elapsed_ms, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(run_id, task_id, task_attempt) DO UPDATE SET
				agent_id = excluded.agent_id,
				token_total = MAX(team_run_usage.token_total, excluded.token_total),
				tool_calls = MAX(team_run_usage.tool_calls, excluded.tool_calls),
				elapsed_ms = MAX(team_run_usage.elapsed_ms, excluded.elapsed_ms),
				updated_at = excluded.updated_at
		`, run.ID, legacyTeamID, usage.TaskID, usage.AgentID, usage.Attempt,
			usage.Tokens, usage.ToolCalls, usage.ElapsedMS, formatTime(now), formatTime(now)); err != nil {
			return fmt.Errorf("record Team Run task usage: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_run_budget_state SET updated_at = ? WHERE run_id = ?
		`, formatTime(now), run.ID); err != nil {
			return fmt.Errorf("touch Team Run budget state: %w", err)
		}
		status, err = loadTeamRunBudgetStatus(ctx, tx, run, now)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return status, nil
}

func (s *SQLiteStore) MarkTeamRunBudgetExhausted(ctx context.Context, legacyTeamID, reason string) (bool, error) {
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	reason = firstNonEmptyString(strings.TrimSpace(reason), "budget_exhausted")
	if legacyTeamID == "" {
		return false, fmt.Errorf("%w: legacy_team_id is required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return false, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return false, err
	}
	now := time.Now().UTC()
	changed := false
	err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		run, err := loadTeamRunByLegacyTeamID(ctx, tx, legacyTeamID)
		if err != nil {
			return err
		}
		if run == nil {
			return nil
		}
		if err := ensureTeamRunBudgetStateTx(ctx, tx, run.ID, legacyTeamID, now); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_run_budget_state
			SET exhausted_at = ?, exhausted_reason = ?, updated_at = ?
			WHERE run_id = ? AND exhausted_at IS NULL
		`, formatTime(now), reason, formatTime(now), run.ID)
		if err != nil {
			return fmt.Errorf("mark Team Run budget exhausted: %w", err)
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		return nil
	})
	return changed, err
}

func (s *SQLiteStore) FailUnstartedTasksForBudget(ctx context.Context, legacyTeamID, reason string) ([]Task, error) {
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	reason = firstNonEmptyString(strings.TrimSpace(reason), "budget_exhausted")
	if legacyTeamID == "" {
		return nil, fmt.Errorf("%w: legacy_team_id is required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	summary := "Team Run budget exhausted before task started: " + reason
	if err := s.ensure(); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	failed := make([]Task, 0)
	err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT task_id, team_id, parent_task_id, title, goal, difficulty, difficulty_rationale, task_type, task_subject, status, priority, assignee, lease_until, retry_count,
				inputs_json, read_paths_json, write_paths_json, deliverables_json, summary, result_ref, version, attempt, fencing_token, created_at, updated_at
			FROM agent_control_task_records
			WHERE workflow = ? AND team_id = ? AND status IN (?, ?, ?) AND COALESCE(fencing_token, '') = ''
			ORDER BY priority DESC, created_at ASC
		`, agentcontrol.WorkflowSpawnTeam, legacyTeamID,
			string(TaskStatusPending), string(TaskStatusReady), string(TaskStatusBlocked))
		if err != nil {
			return fmt.Errorf("list unstarted tasks for budget exhaustion: %w", err)
		}
		candidates := make([]Task, 0)
		for rows.Next() {
			task, err := scanTaskRow(rows)
			if err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, *task)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, task := range candidates {
			result, err := tx.ExecContext(ctx, `
				UPDATE agent_control_task_records
				SET status = ?, summary = ?, version = version + 1, updated_at = ?
				WHERE workflow = ? AND task_id = ? AND status IN (?, ?, ?) AND COALESCE(fencing_token, '') = ''
			`, string(TaskStatusFailed), summary, formatTime(now), agentcontrol.WorkflowSpawnTeam, task.ID,
				string(TaskStatusPending), string(TaskStatusReady), string(TaskStatusBlocked))
			if err != nil {
				return fmt.Errorf("fail unstarted task for budget exhaustion: %w", err)
			}
			affected, _ := result.RowsAffected()
			if affected == 0 {
				continue
			}
			task.Status = TaskStatusFailed
			task.Summary = summary
			task.UpdatedAt = now
			failed = append(failed, task)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return failed, nil
}

func loadTeamRunByLegacyTeamID(ctx context.Context, queryer teamRunBudgetQueryer, legacyTeamID string) (*TeamRun, error) {
	return scanTeamRun(queryer.QueryRowContext(ctx, `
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
		FROM team_runs
		WHERE legacy_team_id = ?
		ORDER BY created_at ASC, id ASC
		LIMIT 1
	`, strings.TrimSpace(legacyTeamID)))
}

func loadTeamRunBudgetStatus(ctx context.Context, queryer teamRunBudgetQueryer, run *TeamRun, now time.Time) (*TeamRunBudgetStatus, error) {
	if run == nil {
		return nil, ErrTeamRunNotFound
	}
	limits, err := loadTeamRunBudgetLimits(ctx, queryer, run)
	if err != nil {
		return nil, err
	}
	used, err := loadTeamRunUsageTotals(ctx, queryer, run.ID, run.StartedAt, run.TerminalAt, now)
	if err != nil {
		return nil, err
	}
	var (
		exhaustedAtRaw    sql.NullString
		exhaustedReason   string
		stateUpdatedAtRaw string
	)
	err = queryer.QueryRowContext(ctx, `
		SELECT exhausted_at, exhausted_reason, updated_at
		FROM team_run_budget_state WHERE run_id = ?
	`, run.ID).Scan(&exhaustedAtRaw, &exhaustedReason, &stateUpdatedAtRaw)
	if err != nil {
		if err != sql.ErrNoRows && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return nil, fmt.Errorf("load Team Run budget state: %w", err)
		}
	}
	var exhaustedAt *time.Time
	if exhaustedAtRaw.Valid && strings.TrimSpace(exhaustedAtRaw.String) != "" {
		parsed := parseTime(exhaustedAtRaw.String)
		exhaustedAt = &parsed
	}
	stateUpdatedAt := parseTime(stateUpdatedAtRaw)
	reason := teamRunBudgetExhaustedReason(limits, used)
	if strings.TrimSpace(exhaustedReason) != "" {
		reason = strings.TrimSpace(exhaustedReason)
	}
	exhausted := exhaustedAt != nil || reason != ""
	status := &TeamRunBudgetStatus{
		RunID:           run.ID,
		LegacyTeamID:    strings.TrimSpace(run.LegacyTeamID),
		Active:          run.StartedAt != nil,
		Configured:      limits.Configured(),
		Limits:          limits,
		Used:            used,
		Remaining:       teamRunBudgetRemaining(limits, used),
		Exhausted:       exhausted,
		ExhaustedReason: reason,
		ExhaustedAt:     exhaustedAt,
		StartedAt:       cloneTimePointer(run.StartedAt),
		TerminalAt:      cloneTimePointer(run.TerminalAt),
		UpdatedAt:       stateUpdatedAt,
	}
	if status.UpdatedAt.IsZero() {
		status.UpdatedAt = now
	}
	return status, nil
}

func loadTeamRunBudgetLimits(ctx context.Context, queryer teamRunBudgetQueryer, run *TeamRun) (TeamRunBudgetLimits, error) {
	raw := []byte(run.Snapshot)
	checksum := strings.TrimSpace(run.SnapshotChecksum)
	if strings.TrimSpace(run.ExecutionSnapshotID) != "" {
		var snapshotRaw, snapshotChecksum string
		err := queryer.QueryRowContext(ctx, `
			SELECT snapshot_json, checksum
			FROM team_run_execution_snapshots WHERE run_id = ?
		`, run.ID).Scan(&snapshotRaw, &snapshotChecksum)
		if err != nil && err != sql.ErrNoRows {
			return TeamRunBudgetLimits{}, fmt.Errorf("load Team Run execution snapshot for budget: %w", err)
		}
		if err == nil {
			raw = []byte(snapshotRaw)
			checksum = strings.TrimSpace(snapshotChecksum)
		}
	}
	if len(raw) == 0 || digestTeamResource(raw) != checksum {
		return TeamRunBudgetLimits{}, ErrTeamRunSnapshotCorrupt
	}
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return TeamRunBudgetLimits{}, fmt.Errorf("%w: decode budget snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	return TeamRunBudgetLimitsFromSettings(envelope.EffectiveSettings), nil
}

func loadTeamRunUsageTotals(ctx context.Context, queryer teamRunBudgetQueryer, runID string, startedAt, terminalAt *time.Time, now time.Time) (TeamRunBudgetUsage, error) {
	var used TeamRunBudgetUsage
	err := queryer.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(token_total), 0), COALESCE(SUM(tool_calls), 0)
		FROM team_run_usage WHERE run_id = ?
	`, runID).Scan(&used.Tokens, &used.ToolCalls)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
		return TeamRunBudgetUsage{}, fmt.Errorf("sum Team Run usage: %w", err)
	}
	if startedAt != nil {
		end := now
		if terminalAt != nil {
			end = *terminalAt
		}
		if end.After(*startedAt) {
			used.ElapsedMS = end.Sub(*startedAt).Milliseconds()
		}
	}
	return used, nil
}

func cloneTimePointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

var _ TeamRunBudgetStore = (*SQLiteStore)(nil)
