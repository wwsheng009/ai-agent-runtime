package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (s *SQLiteStore) PauseTeamRun(ctx context.Context, request TeamRunLifecycleRequest) (*TeamRun, *TeamRunOperation, error) {
	return s.controlTeamRunLifecycle(ctx, request, TeamRunOperationKindPause)
}

func (s *SQLiteStore) ResumeTeamRun(ctx context.Context, request TeamRunLifecycleRequest) (*TeamRun, *TeamRunOperation, error) {
	return s.controlTeamRunLifecycle(ctx, request, TeamRunOperationKindResume)
}

func (s *SQLiteStore) CancelTeamRun(ctx context.Context, request TeamRunLifecycleRequest) (*TeamRun, *TeamRunOperation, error) {
	return s.controlTeamRunLifecycle(ctx, request, TeamRunOperationKindCancel)
}

func (s *SQLiteStore) controlTeamRunLifecycle(ctx context.Context, request TeamRunLifecycleRequest, kind string) (*TeamRun, *TeamRunOperation, error) {
	ownerID, workspaceID, runID, keyHash, requestDigest, err := validateTeamRunOperationRequest(
		request.OwnerID, request.WorkspaceID, request.RunID, request.ExpectedVersion,
		request.IdempotencyKey, kind, request.Reason, request.Summary,
	)
	if err != nil {
		return nil, nil, err
	}
	if s == nil {
		return nil, nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, nil, err
	}

	var (
		run       *TeamRun
		operation *TeamRunOperation
	)
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		existing, err := loadTeamRunOperationTx(ctx, tx, runID, kind, keyHash)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.RequestDigest != requestDigest {
				return ErrTeamRunOperationIdempotencyConflict
			}
			run, err = loadTeamRunTx(ctx, tx, ownerID, runID)
			operation = existing
			return err
		}

		current, err := loadTeamRunTx(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if current == nil || current.WorkspaceID != workspaceID {
			return ErrTeamRunNotFound
		}
		if current.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, current.Version)
		}
		if strings.TrimSpace(current.LegacyTeamID) == "" {
			return ErrTeamRunInvalidTransition
		}

		now := time.Now().UTC()
		operation = newTeamRunOperation(runID, ownerID, workspaceID, kind, keyHash, requestDigest, request.RequestID, now)
		var eventSeq int64
		var eventType string
		switch kind {
		case TeamRunOperationKindPause:
			if current.Status != TeamRunStatusActive || current.Phase != TeamRunPhaseRunning {
				return ErrTeamRunInvalidTransition
			}
			if err := setLegacyTeamStatusTx(ctx, tx, current.LegacyTeamID, TeamStatusPaused, now); err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `
				UPDATE team_runs
				SET status = ?, phase = ?, version = version + 1, last_operation_id = ?
				WHERE owner_id = ? AND workspace_id = ? AND id = ? AND version = ?
			`, "paused", "paused", operation.ID, ownerID, workspaceID, runID, request.ExpectedVersion)
			if err != nil {
				return fmt.Errorf("pause Team Run: %w", err)
			}
			if affected, _ := result.RowsAffected(); affected != 1 {
				return ErrTeamRunVersionConflict
			}
			eventType = "team.run.paused"
		case TeamRunOperationKindResume:
			if current.Status != "paused" || current.Phase != "paused" {
				return ErrTeamRunInvalidTransition
			}
			if err := setLegacyTeamStatusTx(ctx, tx, current.LegacyTeamID, TeamStatusActive, now); err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `
				UPDATE team_runs
				SET status = ?, phase = ?, version = version + 1, last_operation_id = ?
				WHERE owner_id = ? AND workspace_id = ? AND id = ? AND version = ?
			`, TeamRunStatusActive, TeamRunPhaseRunning, operation.ID, ownerID, workspaceID, runID, request.ExpectedVersion)
			if err != nil {
				return fmt.Errorf("resume Team Run: %w", err)
			}
			if affected, _ := result.RowsAffected(); affected != 1 {
				return ErrTeamRunVersionConflict
			}
			eventType = "team.run.resumed"
		case TeamRunOperationKindCancel:
			if current.Status != TeamRunStatusActive && current.Status != "paused" {
				return ErrTeamRunInvalidTransition
			}
			if err := setLegacyTeamStatusTx(ctx, tx, current.LegacyTeamID, TeamStatusCanceled, now); err != nil {
				return err
			}
			summary := strings.TrimSpace(request.Summary)
			if summary == "" {
				summary = "run canceled"
			}
			result, err := tx.ExecContext(ctx, `
				UPDATE team_runs
				SET status = ?, phase = ?, version = version + 1, last_operation_id = ?,
					terminal_at = COALESCE(terminal_at, ?), summary_state = ?
				WHERE owner_id = ? AND workspace_id = ? AND id = ? AND version = ?
			`, string(TeamStatusCanceled), TeamRunPhaseTerminal, operation.ID, formatTime(now),
				TeamRunSummaryPending, ownerID, workspaceID, runID, request.ExpectedVersion)
			if err != nil {
				return fmt.Errorf("cancel Team Run: %w", err)
			}
			if affected, _ := result.RowsAffected(); affected != 1 {
				return ErrTeamRunVersionConflict
			}
			eventType = "team.run.canceled"
		default:
			return ErrTeamRunInvalidTransition
		}

		eventSeq, _, err = appendTeamRunEventTx(ctx, tx, TeamEvent{
			Type:   eventType,
			TeamID: current.LegacyTeamID,
			Payload: map[string]interface{}{
				"run_id":         runID,
				"legacy_team_id": current.LegacyTeamID,
				"operation_id":   operation.ID,
				"request_id":     strings.TrimSpace(request.RequestID),
				"reason":         strings.TrimSpace(request.Reason),
				"version":        current.Version + 1,
			},
			Timestamp: now,
		})
		if err != nil {
			return err
		}
		operation.EventSeq = eventSeq
		operation.Status = TeamRunOperationStatusCompleted
		operation.CompletedAt = &now
		if err := insertTeamRunOperationTx(ctx, tx, operation); err != nil {
			return err
		}
		run, err = loadTeamRunTx(ctx, tx, ownerID, runID)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return run, operation, nil
}

func (s *SQLiteStore) RetryTeamRun(ctx context.Context, request TeamRunAttemptRequest) (*TeamRun, *TeamRunOperation, error) {
	return s.createTeamRunAttempt(ctx, request, TeamRunOperationKindRetry)
}

func (s *SQLiteStore) ReplanTeamRun(ctx context.Context, request TeamRunAttemptRequest) (*TeamRun, *TeamRunOperation, error) {
	return s.createTeamRunAttempt(ctx, request, TeamRunOperationKindReplan)
}

func (s *SQLiteStore) createTeamRunAttempt(ctx context.Context, request TeamRunAttemptRequest, kind string) (*TeamRun, *TeamRunOperation, error) {
	ownerID, workspaceID, runID, keyHash, requestDigest, err := validateTeamRunOperationRequest(
		request.OwnerID, request.WorkspaceID, request.RunID, request.ExpectedVersion,
		request.IdempotencyKey, kind, request.Reason, request.Goal,
	)
	if err != nil {
		return nil, nil, err
	}
	if s == nil {
		return nil, nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, nil, err
	}

	var (
		child     *TeamRun
		operation *TeamRunOperation
	)
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		existing, err := loadTeamRunOperationTx(ctx, tx, runID, kind, keyHash)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.RequestDigest != requestDigest {
				return ErrTeamRunOperationIdempotencyConflict
			}
			if existing.ResultRunID == "" {
				return ErrTeamRunNotFound
			}
			child, err = loadTeamRunTx(ctx, tx, ownerID, existing.ResultRunID)
			operation = existing
			return err
		}
		source, err := loadTeamRunTx(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if source == nil || source.WorkspaceID != workspaceID {
			return ErrTeamRunNotFound
		}
		if source.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, source.Version)
		}
		switch kind {
		case TeamRunOperationKindRetry:
			if !isTerminalProductRunStatus(source.Status) {
				return ErrTeamRunInvalidTransition
			}
		case TeamRunOperationKindReplan:
			if !isTerminalProductRunStatus(source.Status) && source.Status != "paused" {
				return ErrTeamRunInvalidTransition
			}
		}
		sourceSnapshot := source.Snapshot
		if strings.TrimSpace(source.ExecutionSnapshotID) != "" {
			snapshot, err := loadTeamRunExecutionSnapshotTx(ctx, tx, source.ID)
			if err != nil {
				return err
			}
			if snapshot != nil {
				sourceSnapshot = snapshot.Snapshot
			}
		}
		if len(sourceSnapshot) == 0 || digestTeamResource(sourceSnapshot) != source.SnapshotChecksum {
			return ErrTeamRunSnapshotCorrupt
		}
		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(sourceSnapshot, &envelope); err != nil {
			return fmt.Errorf("%w: decode source Run snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		now := time.Now().UTC()
		childID := "trun_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		requestID := strings.TrimSpace(request.RequestID)
		idempotencyHash := digestTeamResource([]byte("team_run_attempt\x00" + ownerID + "\x00" + runID + "\x00" + kind + "\x00" + strings.TrimSpace(request.IdempotencyKey)))
		childGoal := strings.TrimSpace(request.Goal)
		if childGoal == "" {
			childGoal = source.Goal
		}
		sourceSessionID := strings.TrimSpace(source.SourceSessionID)
		requestedBy := strings.TrimSpace(source.RequestedBy)
		if requestedBy == "" {
			requestedBy = ownerID
		}
		envelope.RequestID = requestID
		envelope.IdempotencyHash = idempotencyHash
		envelope.Goal = childGoal
		envelope.SourceSessionID = sourceSessionID
		envelope.RequestedBy = requestedBy
		childSnapshot, err := json.Marshal(envelope)
		if err != nil {
			return fmt.Errorf("encode child Team Run snapshot: %w", err)
		}
		operation = newTeamRunOperation(runID, ownerID, workspaceID, kind, keyHash, requestDigest, requestID, now)
		operation.ResultRunID = childID
		operation.Status = TeamRunOperationStatusCompleted
		operation.CompletedAt = &now
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_runs (
				id, owner_id, workspace_id, source_session_id, requested_by,
				definition_id, definition_version, legacy_team_id,
				goal, status, phase, compatibility_mode, snapshot_schema_version,
				config_snapshot_json, snapshot_checksum, version, event_seq, summary_state,
				idempotency_key_hash, request_digest, request_id, created_at, started_at, terminal_at,
				retry_of_run_id, attempt_number, last_operation_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, 1, 0, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?)
		`, childID, ownerID, workspaceID, nullString(sourceSessionID), requestedBy,
			nullString(source.DefinitionID), nullInt64(source.DefinitionVersion),
			childGoal, TeamRunStatusDraft, TeamRunPhaseDraft, TeamRunCompatibilityNone,
			envelope.SchemaVersion, string(childSnapshot), digestTeamResource(childSnapshot),
			TeamRunSummaryNotApplicable, idempotencyHash, requestDigest, nullString(requestID),
			formatTime(now), source.ID, source.AttemptNumber+1, operation.ID); err != nil {
			return fmt.Errorf("insert retry/replan Team Run draft: %w", err)
		}
		if err := insertTeamRunOperationTx(ctx, tx, operation); err != nil {
			return err
		}
		child, err = loadTeamRunTx(ctx, tx, ownerID, childID)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return child, operation, nil
}

func (s *SQLiteStore) ListTeamRunAttempts(ctx context.Context, ownerID, workspaceID, runID string) ([]TeamRunAttempt, error) {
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
	runs, err := s.ListTeamRuns(ctx, ownerID, workspaceID, 1000)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]TeamRun, len(runs)+1)
	for _, item := range runs {
		byID[item.ID] = item
	}
	byID[run.ID] = *run
	rootID := run.ID
	for step := 0; step < 100; step++ {
		current := byID[rootID]
		if strings.TrimSpace(current.RetryOfRunID) == "" {
			break
		}
		parent, exists := byID[current.RetryOfRunID]
		if !exists {
			break
		}
		rootID = parent.ID
	}
	attempts := make([]TeamRunAttempt, 0)
	queue := []string{rootID}
	seen := map[string]struct{}{}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		item, exists := byID[id]
		if !exists {
			continue
		}
		attempts = append(attempts, TeamRunAttempt{
			RunID: item.ID, RetryOfRunID: item.RetryOfRunID, AttemptNumber: item.AttemptNumber,
			Status: item.Status, Phase: item.Phase, PlanEditRevision: item.PlanEditRevision,
			ExecutionSnapshotChecksum: item.ExecutionSnapshotChecksum,
			CreatedAt:                 item.CreatedAt, StartedAt: item.StartedAt, TerminalAt: item.TerminalAt,
		})
		for _, child := range runs {
			if strings.TrimSpace(child.RetryOfRunID) == id {
				queue = append(queue, child.ID)
			}
		}
	}
	return attempts, nil
}

func newTeamRunOperation(runID, ownerID, workspaceID, kind, keyHash, digest, requestID string, now time.Time) *TeamRunOperation {
	return &TeamRunOperation{
		ID:                 "op_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		RunID:              runID,
		OwnerID:            ownerID,
		WorkspaceID:        workspaceID,
		Kind:               kind,
		Status:             "requested",
		RequestID:          strings.TrimSpace(requestID),
		RequestDigest:      digest,
		IdempotencyKeyHash: keyHash,
		CreatedAt:          now,
	}
}

func validateTeamRunOperationRequest(ownerID, workspaceID, runID string, expectedVersion int64, idempotencyKey, kind string, reason, summary string) (string, string, string, string, string, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return "", "", "", "", "", err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return "", "", "", "", "", err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" || expectedVersion <= 0 {
		return "", "", "", "", "", fmt.Errorf("%w: run_id and positive expected_version are required", ErrTeamResourceInvalid)
	}
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" || len(idempotencyKey) > maxTeamResourceKeyLength {
		return "", "", "", "", "", fmt.Errorf("%w: idempotency_key is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	keyHash := digestTeamResource([]byte("team_run_operation\x00" + ownerID + "\x00" + runID + "\x00" + kind + "\x00" + idempotencyKey))
	encoded, err := json.Marshal(struct {
		Kind            string `json:"kind"`
		ExpectedVersion int64  `json:"expected_version"`
		Reason          string `json:"reason,omitempty"`
		Summary         string `json:"summary,omitempty"`
	}{
		Kind:            kind,
		ExpectedVersion: expectedVersion,
		Reason:          strings.TrimSpace(reason),
		Summary:         strings.TrimSpace(summary),
	})
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("encode Team Run operation request: %w", err)
	}
	return ownerID, workspaceID, runID, keyHash, digestTeamResource(encoded), nil
}

func isTerminalProductRunStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case string(TeamStatusDone), string(TeamStatusFailed), string(TeamStatusPartiallyCompleted), string(TeamStatusCanceled):
		return true
	default:
		return false
	}
}

func setLegacyTeamStatusTx(ctx context.Context, tx *sql.Tx, teamID string, status TeamStatus, now time.Time) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE teams SET status = ?, updated_at = ? WHERE id = ?
	`, string(status), formatTime(now), teamID)
	if err != nil {
		return fmt.Errorf("update legacy Team status: %w", err)
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrTeamRunInvalidTransition
	}
	return nil
}

func loadTeamRunOperationTx(ctx context.Context, tx *sql.Tx, runID, kind, keyHash string) (*TeamRunOperation, error) {
	return scanTeamRunOperation(tx.QueryRowContext(ctx, `
		SELECT id, run_id, kind, status, event_seq, result_run_id, request_id,
			request_digest, idempotency_key_hash, created_at, completed_at
		FROM team_run_operations
		WHERE run_id = ? AND kind = ? AND idempotency_key_hash = ?
		LIMIT 1
	`, runID, kind, keyHash))
}

type teamRunOperationScanner interface {
	Scan(dest ...interface{}) error
}

func scanTeamRunOperation(row teamRunOperationScanner) (*TeamRunOperation, error) {
	var (
		operation   TeamRunOperation
		createdAt   string
		completedAt sql.NullString
	)
	if err := row.Scan(
		&operation.ID, &operation.RunID, &operation.Kind, &operation.Status,
		&operation.EventSeq, &operation.ResultRunID, &operation.RequestID,
		&operation.RequestDigest, &operation.IdempotencyKeyHash,
		&createdAt, &completedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("scan Team Run operation: %w", err)
	}
	operation.CreatedAt = parseTime(createdAt)
	if completedAt.Valid && strings.TrimSpace(completedAt.String) != "" {
		completed := parseTime(completedAt.String)
		operation.CompletedAt = &completed
	}
	return &operation, nil
}

func insertTeamRunOperationTx(ctx context.Context, tx *sql.Tx, operation *TeamRunOperation) error {
	if operation == nil {
		return fmt.Errorf("Team Run operation is required")
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO team_run_operations (
			id, run_id, owner_id, workspace_id, kind, idempotency_key_hash,
			request_digest, status, event_seq, result_run_id, request_id,
			created_at, completed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, operation.ID, operation.RunID, operation.OwnerID, operation.WorkspaceID,
		operation.Kind, operation.IdempotencyKeyHash, operation.RequestDigest, operation.Status,
		operation.EventSeq, operation.ResultRunID, operation.RequestID,
		formatTime(operation.CreatedAt), nullTime(operation.CompletedAt))
	return err
}

func nullTime(value *time.Time) interface{} {
	if value == nil {
		return nil
	}
	return formatTime(*value)
}

var _ TeamRunController = (*SQLiteStore)(nil)
var _ TeamRunEventHistoryReporter = (*SQLiteStore)(nil)

func (s *SQLiteStore) TeamRunEventsEnabled() bool {
	return s != nil
}
