package subagentbatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

const (
	DefaultChildReportOutboxLimit = 64
	MaxChildReportOutboxLimit     = 1000
)

var ErrChildReportNotFound = errors.New("subagentbatch: child report outbox row not found")

// ErrChildReportPurgeBlocked means a parent still has a child report whose
// immutable snapshot has not been published to the parent mailbox. Deletion
// callers must retain both the session and this outbox row and retry later.
var ErrChildReportPurgeBlocked = errors.New("subagentbatch: child report purge blocked")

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

// ChildReportOutboxRecoveryStore reopens an original report row without
// changing its report id or immutable payload.
type ChildReportOutboxRecoveryStore interface {
	ChildReportOutboxStore
	RequeueChildReport(ctx context.Context, reportID string, now time.Time) error
}

// ChildReportOutboxPurgeStore is the parent-session cleanup surface. It
// separates the read-only admission check from deletion so callers can reject
// a session delete without discarding an unpublished child report.
type ChildReportOutboxPurgeStore interface {
	ValidateChildReportPurge(ctx context.Context, parentSessionID string) error
	PurgeChildReportsForParent(ctx context.Context, parentSessionID string) error
}

// ChildReportPurgeLease fences terminal-task writers while a parent session is
// being destructively removed. The fence lives in the same SQLite database as
// task updates, so a late terminal transition cannot commit an unpublished
// report after the parent mailbox has been purged.
type ChildReportPurgeLease struct {
	ParentSessionID string
	Token           string
	AlreadyPurged   bool
	// Created reports whether this caller inserted the active fence. A
	// resumed caller may safely complete an existing fence, but must not
	// release it when validation fails because another process may still be
	// executing the purge under the same token.
	Created bool
}

type ChildReportPurgeFenceStore interface {
	ChildReportOutboxPurgeStore
	BeginChildReportPurge(ctx context.Context, parentSessionID string) (ChildReportPurgeLease, error)
	ReleaseChildReportPurge(ctx context.Context, lease ChildReportPurgeLease) error
	CompleteChildReportPurge(ctx context.Context, lease ChildReportPurgeLease) error
}

var _ ChildReportOutboxStore = (*sqliteBatchStore)(nil)
var _ ChildReportOutboxPurgeStore = (*sqliteBatchStore)(nil)
var _ ChildReportPurgeFenceStore = (*sqliteBatchStore)(nil)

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
	var purgeState string
	err := tx.QueryRowContext(ctx, `
SELECT state FROM subagent_child_report_purge_fences
WHERE parent_session_id = ?`, parentSessionID).Scan(&purgeState)
	if err == nil {
		return fmt.Errorf("%w: parent session %s has purge fence %s",
			ErrChildReportPurgeBlocked, parentSessionID, purgeState)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("subagentbatch: inspect child report purge fence: %w", err)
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
	(report_id, batch_id, task_id, task_version, parent_session_id, payload_json, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(report_id) DO NOTHING`,
		snapshot.ReportID, snapshot.BatchID, snapshot.TaskID, snapshot.TaskVersion,
		snapshot.ParentSessionID, string(payload),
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
	res, err := db.ExecContext(ctx, `
UPDATE subagent_child_report_outbox SET published_at = ?
WHERE report_id = ? AND published_at IS NULL`, formatBatchTime(now), reportID)
	if err != nil {
		return fmt.Errorf("subagentbatch: mark child report published: %w", err)
	} else if affected, rowsErr := res.RowsAffected(); rowsErr != nil {
		return fmt.Errorf("subagentbatch: mark child report published rows: %w", rowsErr)
	} else if affected == 0 {
		return fmt.Errorf("%w: %s", ErrChildReportNotFound, reportID)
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
	res, err := db.ExecContext(ctx, `
UPDATE subagent_child_report_outbox SET
	attempts = attempts + 1,
	next_attempt_at = ?,
	last_error = ?
WHERE report_id = ? AND published_at IS NULL`,
		formatNullableBatchTime(&next), strings.TrimSpace(reason), reportID)
	if err != nil {
		return fmt.Errorf("subagentbatch: defer child report: %w", err)
	}
	if affected, rowsErr := res.RowsAffected(); rowsErr != nil {
		return fmt.Errorf("subagentbatch: defer child report rows: %w", rowsErr)
	} else if affected == 0 {
		return fmt.Errorf("%w: %s", ErrChildReportNotFound, reportID)
	}
	return nil
}

func (s *sqliteBatchStore) RequeueChildReport(ctx context.Context, reportID string, now time.Time) error {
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
	res, err := db.ExecContext(ctx, `
UPDATE subagent_child_report_outbox SET
	published_at = NULL,
	attempts = 0,
	next_attempt_at = ?,
	last_error = ''
WHERE report_id = ?`,
		formatBatchTime(now), reportID)
	if err != nil {
		return fmt.Errorf("subagentbatch: requeue child report: %w", err)
	}
	if affected, rowsErr := res.RowsAffected(); rowsErr != nil {
		return fmt.Errorf("subagentbatch: requeue child report rows: %w", rowsErr)
	} else if affected == 0 {
		return fmt.Errorf("%w: %s", ErrChildReportNotFound, reportID)
	}
	return nil
}

// ValidateChildReportPurge checks the child-report delivery obligation without
// deleting anything. The parent session deletion path uses this before
// touching the generic mailbox so a pending execution-side snapshot cannot be
// orphaned by a successful session delete.
func (s *sqliteBatchStore) ValidateChildReportPurge(ctx context.Context, parentSessionID string) error {
	if s == nil {
		return nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	var pending int
	if err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM subagent_child_report_outbox
WHERE parent_session_id = ? AND published_at IS NULL`,
		parentSessionID).Scan(&pending); err != nil {
		return fmt.Errorf("subagentbatch: validate child report purge: %w", err)
	}
	if pending > 0 {
		return fmt.Errorf("%w: %d unpublished child report(s) for parent %s",
			ErrChildReportPurgeBlocked, pending, parentSessionID)
	}
	return nil
}

// PurgeChildReportsForParent removes only already-published execution-side
// snapshots after ValidateChildReportPurge has passed. Unpublished rows are
// never deleted.
func (s *sqliteBatchStore) PurgeChildReportsForParent(ctx context.Context, parentSessionID string) error {
	if s == nil {
		return nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil
	}
	if err := s.ValidateChildReportPurge(ctx, parentSessionID); err != nil {
		return err
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `
DELETE FROM subagent_child_report_outbox
WHERE parent_session_id = ? AND published_at IS NOT NULL`,
		parentSessionID); err != nil {
		return fmt.Errorf("subagentbatch: purge child report outbox: %w", err)
	}
	return nil
}

func (s *sqliteBatchStore) BeginChildReportPurge(ctx context.Context, parentSessionID string) (ChildReportPurgeLease, error) {
	if s == nil {
		return ChildReportPurgeLease{}, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return ChildReportPurgeLease{}, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return ChildReportPurgeLease{}, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return ChildReportPurgeLease{}, fmt.Errorf("subagentbatch: begin child report purge fence: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var state, token string
	err = tx.QueryRowContext(ctx, `
SELECT state, token FROM subagent_child_report_purge_fences
WHERE parent_session_id = ?`, parentSessionID).Scan(&state, &token)
	if err == nil {
		if state == "purged" {
			return ChildReportPurgeLease{
				ParentSessionID: parentSessionID,
				Token:           token,
				AlreadyPurged:   true,
				Created:         false,
			}, nil
		}
		if state == "active" && strings.TrimSpace(token) != "" {
			// An active fence may have survived a process crash after the
			// generic mailbox purge committed but before this database was
			// cleaned.  Returning the same lease makes the operation resumable;
			// all writers are already fenced and DELETE/UPDATE/complete are
			// idempotent.  Treating the row as permanently busy would strand
			// the child-report outbox forever.
			return ChildReportPurgeLease{
				ParentSessionID: parentSessionID,
				Token:           token,
				Created:         false,
			}, nil
		}
		return ChildReportPurgeLease{}, fmt.Errorf("%w: parent session %s has invalid purge state %q",
			ErrChildReportPurgeBlocked, parentSessionID, state)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ChildReportPurgeLease{}, err
	}
	token = uuid.NewString()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO subagent_child_report_purge_fences
	(parent_session_id, state, token, updated_at)
VALUES (?, 'active', ?, ?)`,
		parentSessionID, token, formatBatchTime(Now())); err != nil {
		return ChildReportPurgeLease{}, fmt.Errorf("subagentbatch: insert child report purge fence: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ChildReportPurgeLease{}, fmt.Errorf("subagentbatch: commit child report purge fence: %w", err)
	}
	return ChildReportPurgeLease{ParentSessionID: parentSessionID, Token: token, Created: true}, nil
}

func (s *sqliteBatchStore) ReleaseChildReportPurge(ctx context.Context, lease ChildReportPurgeLease) error {
	if s == nil || lease.AlreadyPurged || !lease.Created {
		return nil
	}
	parentSessionID := strings.TrimSpace(lease.ParentSessionID)
	token := strings.TrimSpace(lease.Token)
	if parentSessionID == "" || token == "" {
		return nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `
DELETE FROM subagent_child_report_purge_fences
WHERE parent_session_id = ? AND state = 'active' AND token = ?`,
		parentSessionID, token)
	if err != nil {
		return fmt.Errorf("subagentbatch: release child report purge fence: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil {
		return rowsErr
	} else if affected == 0 {
		// Idempotent release: a concurrent recovery path may already have
		// completed or released this lease.
		return nil
	}
	return nil
}

func (s *sqliteBatchStore) CompleteChildReportPurge(ctx context.Context, lease ChildReportPurgeLease) error {
	if s == nil || lease.AlreadyPurged {
		return nil
	}
	parentSessionID := strings.TrimSpace(lease.ParentSessionID)
	token := strings.TrimSpace(lease.Token)
	if parentSessionID == "" || token == "" {
		return nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `
UPDATE subagent_child_report_purge_fences
SET state = 'purged', updated_at = ?
WHERE parent_session_id = ? AND state = 'active' AND token = ?`,
		formatBatchTime(Now()), parentSessionID, token)
	if err != nil {
		return fmt.Errorf("subagentbatch: complete child report purge fence: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil {
		return rowsErr
	} else if affected == 0 {
		var state, currentToken string
		if err := db.QueryRowContext(ctx, `
SELECT state, token FROM subagent_child_report_purge_fences
WHERE parent_session_id = ?`, parentSessionID).Scan(&state, &currentToken); err == nil {
			if state == "purged" && currentToken == token {
				// Another retry completed the same idempotent purge while this
				// caller was between the child delete and the state update.
				return nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("subagentbatch: inspect completed child report purge fence: %w", err)
		}
		return fmt.Errorf("%w: purge fence disappeared for parent %s",
			ErrChildReportPurgeBlocked, parentSessionID)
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
