package subagentbatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultChildReportOutboxLimit = 64
	MaxChildReportOutboxLimit     = 1000
)

// ChildReportSnapshot is the immutable execution-side snapshot used to project
// one terminal task into the mailbox. ResultJSON preserves the exact capsule
// written with the terminal task.
type ChildReportSnapshot struct {
	ReportID        string          `json:"report_id"`
	BatchID         string          `json:"batch_id"`
	ParentSessionID string          `json:"parent_session_id"`
	ParentTurnID    string          `json:"parent_turn_id,omitempty"`
	TaskID          string          `json:"task_id"`
	ChildSessionID  string          `json:"child_session_id,omitempty"`
	Role            string          `json:"role,omitempty"`
	TaskSubject     string          `json:"task_subject,omitempty"`
	Status          TaskStatus      `json:"status"`
	Attempt         int             `json:"attempt,omitempty"`
	TaskVersion     int64           `json:"task_version"`
	FinishedAt      time.Time       `json:"finished_at"`
	ResultJSON      json.RawMessage `json:"result_json,omitempty"`
	ArtifactRef     string          `json:"artifact_ref,omitempty"`
	ErrorClass      string          `json:"error_class,omitempty"`
	ErrorCode       string          `json:"error_code,omitempty"`
	Attempts        int             `json:"attempts,omitempty"`
	NextAttemptAt   *time.Time      `json:"next_attempt_at,omitempty"`
	LastError       string          `json:"last_error,omitempty"`
}

// ChildReportOutboxStore exposes the execution-side report outbox. The relay
// adapter converts these snapshots into agent mailbox messages.
type ChildReportOutboxStore interface {
	ListPendingChildReports(ctx context.Context, now time.Time, limit int) ([]ChildReportSnapshot, error)
	MarkChildReportPublished(ctx context.Context, reportID string, now time.Time) error
	DeferChildReport(ctx context.Context, reportID string, next time.Time, reason string) error
}

var _ ChildReportOutboxStore = (*sqliteBatchStore)(nil)

func (s *sqliteBatchStore) ChildReportOutboxEnabled() bool {
	return s != nil && s.childReportOutbox
}

func enqueueChildReportTx(ctx context.Context, tx *sql.Tx, batch *SubagentBatch, task *SubagentTaskRecord, enabled bool) error {
	if !enabled || tx == nil || batch == nil || task == nil || !task.Status.Terminal() {
		return nil
	}
	parentSessionID := strings.TrimSpace(batch.ParentSessionID)
	taskID := strings.TrimSpace(task.TaskID)
	if parentSessionID == "" || taskID == "" {
		return nil
	}
	finishedAt := task.UpdatedAt
	if task.FinishedAt != nil && !task.FinishedAt.IsZero() {
		finishedAt = *task.FinishedAt
	}
	if finishedAt.IsZero() {
		finishedAt = Now()
	}
	snapshot := ChildReportSnapshot{
		ReportID:        childReportID(batch.BatchID, taskID, task.Version),
		BatchID:         strings.TrimSpace(batch.BatchID),
		ParentSessionID: parentSessionID,
		ParentTurnID:    strings.TrimSpace(batch.ParentTurnID),
		TaskID:          taskID,
		ChildSessionID:  strings.TrimSpace(task.ChildSessionID),
		Role:            strings.TrimSpace(task.Role),
		TaskSubject:     strings.TrimSpace(task.TaskSubject),
		Status:          task.Status,
		Attempt:         task.Attempt,
		TaskVersion:     task.Version,
		FinishedAt:      finishedAt.UTC(),
		ResultJSON:      append(json.RawMessage(nil), task.ResultSummary...),
		ArtifactRef:     strings.TrimSpace(task.ArtifactRef),
		ErrorClass:      strings.TrimSpace(task.ErrorClass),
		ErrorCode:       strings.TrimSpace(task.ErrorCode),
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("subagentbatch: marshal child report %s: %w", snapshot.ReportID, err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO subagent_child_report_outbox
	(report_id, batch_id, task_id, task_version, payload_json, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(report_id) DO NOTHING`,
		snapshot.ReportID, snapshot.BatchID, snapshot.TaskID, snapshot.TaskVersion, string(payload),
		formatBatchTime(Now())); err != nil {
		return fmt.Errorf("subagentbatch: enqueue child report %s: %w", snapshot.ReportID, err)
	}
	return nil
}

func (s *sqliteBatchStore) ListPendingChildReports(ctx context.Context, now time.Time, limit int) ([]ChildReportSnapshot, error) {
	if s == nil {
		return nil, fmt.Errorf("subagentbatch: store is not initialized")
	}
	if now.IsZero() {
		now = Now()
	}
	limit = normalizeChildReportLimit(limit)
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
SELECT report_id, payload_json, attempts, next_attempt_at, last_error
FROM subagent_child_report_outbox
WHERE published_at IS NULL
  AND (next_attempt_at IS NULL OR julianday(next_attempt_at) <= julianday(?))
ORDER BY created_at ASC, report_id ASC
LIMIT ?`, formatBatchTime(now), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list child report outbox: %w", err)
	}
	defer rows.Close()
	out := make([]ChildReportSnapshot, 0, limit)
	for rows.Next() {
		var (
			reportID    string
			payload     string
			attempts    int
			nextAttempt sql.NullString
			lastError   string
		)
		if err := rows.Scan(&reportID, &payload, &attempts, &nextAttempt, &lastError); err != nil {
			return nil, fmt.Errorf("subagentbatch: scan child report outbox: %w", err)
		}
		var snapshot ChildReportSnapshot
		if err := json.Unmarshal([]byte(payload), &snapshot); err != nil {
			return nil, fmt.Errorf("subagentbatch: decode child report %s: %w", reportID, err)
		}
		snapshot.ReportID = reportID
		snapshot.Attempts = attempts
		snapshot.LastError = lastError
		if nextAttempt.Valid {
			parsed := parseBatchTime(nextAttempt.String)
			if !parsed.IsZero() {
				next := parsed
				snapshot.NextAttemptAt = &next
			}
		}
		out = append(out, snapshot)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("subagentbatch: read child report outbox: %w", err)
	}
	return out, nil
}

func (s *sqliteBatchStore) MarkChildReportPublished(ctx context.Context, reportID string, now time.Time) error {
	if s == nil {
		return fmt.Errorf("subagentbatch: store is not initialized")
	}
	reportID = strings.TrimSpace(reportID)
	if reportID == "" {
		return fmt.Errorf("subagentbatch: report id is required")
	}
	if now.IsZero() {
		now = Now()
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `
UPDATE subagent_child_report_outbox SET published_at = ?
WHERE report_id = ? AND published_at IS NULL`, formatBatchTime(now), reportID); err != nil {
		return fmt.Errorf("subagentbatch: mark child report published: %w", err)
	}
	return nil
}

func (s *sqliteBatchStore) DeferChildReport(ctx context.Context, reportID string, next time.Time, reason string) error {
	if s == nil {
		return fmt.Errorf("subagentbatch: store is not initialized")
	}
	reportID = strings.TrimSpace(reportID)
	if reportID == "" {
		return fmt.Errorf("subagentbatch: report id is required")
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `
UPDATE subagent_child_report_outbox SET
	attempts = attempts + 1,
	next_attempt_at = ?,
	last_error = ?
WHERE report_id = ? AND published_at IS NULL`,
		formatNullableBatchTime(&next), strings.TrimSpace(reason), reportID); err != nil {
		return fmt.Errorf("subagentbatch: defer child report: %w", err)
	}
	return nil
}

func normalizeChildReportLimit(limit int) int {
	if limit <= 0 {
		return DefaultChildReportOutboxLimit
	}
	if limit > MaxChildReportOutboxLimit {
		return MaxChildReportOutboxLimit
	}
	return limit
}

func childReportID(batchID, taskID string, taskVersion int64) string {
	return strings.TrimSpace(batchID) + ":" + strings.TrimSpace(taskID) + ":" + strconv.FormatInt(taskVersion, 10)
}
