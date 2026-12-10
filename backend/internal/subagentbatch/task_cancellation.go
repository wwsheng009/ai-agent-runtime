package subagentbatch

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

func (s *sqliteBatchStore) RequestTaskCancellation(ctx context.Context, batchID, taskID, reason string) error {
	batchID = strings.TrimSpace(batchID)
	taskID = strings.TrimSpace(taskID)
	if batchID == "" || taskID == "" {
		return fmt.Errorf("subagentbatch: batch id and task id are required")
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("subagentbatch: begin task cancellation request: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	batch, err := getBatchTx(ctx, tx, batchID)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("subagentbatch: batch %q not found", batchID)
		}
		return err
	}
	task, err := s.getTaskTx(ctx, tx, batchID, taskID)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("subagentbatch: task %q not found", taskID)
		}
		return err
	}
	if batch.Status.Terminal() || task.Status.Terminal() {
		return &VersionConflictError{Kind: "task", ID: taskID, Expected: -1, Actual: task.Version}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO subagent_task_cancellation_requests (batch_id, task_id, reason, requested_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(batch_id, task_id) DO NOTHING`,
		batchID, taskID, strings.TrimSpace(reason), formatBatchTime(Now()))
	if err != nil {
		return fmt.Errorf("subagentbatch: request cancellation for task %q: %w", taskID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("subagentbatch: commit task cancellation request: %w", err)
	}
	return nil
}

func (s *sqliteBatchStore) ListTaskCancellationRequests(ctx context.Context, batchID string) ([]TaskCancellationRequest, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT batch_id, task_id, reason, requested_at
		FROM subagent_task_cancellation_requests
		WHERE batch_id = ?
		ORDER BY requested_at, task_id`, strings.TrimSpace(batchID))
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list task cancellation requests: %w", err)
	}
	defer rows.Close()
	requests := make([]TaskCancellationRequest, 0)
	for rows.Next() {
		var request TaskCancellationRequest
		var requestedAt string
		if err := rows.Scan(&request.BatchID, &request.TaskID, &request.Reason, &requestedAt); err != nil {
			return nil, err
		}
		request.RequestedAt = parseBatchTime(requestedAt)
		requests = append(requests, request)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return requests, nil
}
