package background

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/wwsheng009/ai-agent-runtime/internal/outputdrain"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
)

// StoreConfig configures background job persistence.
type StoreConfig struct {
	Path string
	DSN  string
}

// JobEvent captures a background job event.
type JobEvent struct {
	Seq       int64                  `json:"seq"`
	JobID     string                 `json:"job_id"`
	Type      string                 `json:"type"`
	Payload   map[string]interface{} `json:"payload,omitempty"`
	CreatedAt time.Time              `json:"created_at"`
}

// Store defines persistence for background jobs.
type Store interface {
	SaveJob(ctx context.Context, job Job) error
	UpdateJob(ctx context.Context, job Job) error
	GetJob(ctx context.Context, jobID string) (*Job, error)
}

// JobForgetter removes a terminal job record. It is deliberately separate
// from Store so an implementation that cannot delete records remains usable
// for execution-only compositions.
type JobForgetter interface {
	ForgetJob(ctx context.Context, jobID string) error
}

// JobLister lists background jobs.
type JobLister interface {
	ListJobs(ctx context.Context, filter JobFilter) ([]Job, error)
}

// JobPruner removes terminal jobs older than a retention boundary.
type JobPruner interface {
	PruneJobs(ctx context.Context, before time.Time) ([]Job, error)
}

// JobPruneGuardStore is the optional guard-aware prune capability. A guard
// returning true pins the job; false allows deletion.
type JobPruneGuardStore interface {
	PruneJobsExcept(ctx context.Context, before time.Time, guard func(Job) bool) ([]Job, error)
}

// EventWriter appends background job events.
type EventWriter interface {
	AppendEvent(ctx context.Context, jobID, eventType string, payload map[string]interface{}) error
}

// EventReader reads background job events.
type EventReader interface {
	ListEvents(ctx context.Context, jobID string, afterSeq int64, limit int) ([]JobEvent, error)
}

// SQLiteStore persists background jobs in sqlite.
// Path-backed construction is cheap: the durable database is opened on first use
// so chat bootstrap can prepare a background store without creating
// background.sqlite early.
type SQLiteStore struct {
	cfg  StoreConfig
	dsn  string
	path string

	openOnce sync.Once
	openMu   sync.RWMutex
	openErr  error
	closed   bool
	db       *sql.DB
}

// NewSQLiteStore creates a sqlite-backed background store.
// Path-backed stores open lazily on the first real operation.
func NewSQLiteStore(cfg *StoreConfig) (*SQLiteStore, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	cfgCopy := *cfg
	dsn, path, err := resolveLazyBackgroundDSN(&cfgCopy)
	if err != nil {
		return nil, err
	}
	store := &SQLiteStore{
		cfg:  cfgCopy,
		dsn:  dsn,
		path: path,
	}
	// In-memory stores stay eager so tests can inspect the connection immediately.
	if path == "" || isBackgroundSQLiteMemoryDSN(dsn) {
		if err := store.ensure(); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Opened reports whether the durable backend has been opened.
func (s *SQLiteStore) Opened() bool {
	if s == nil {
		return false
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.db != nil
}

// IsDurable reports whether this store is backed by an on-disk database. The
// required-job obligation path uses it for the same I9 reason the batch store
// does: an in-memory job row cannot resolve a durable parent suspension after a
// restart.
func (s *SQLiteStore) IsDurable() bool {
	if s == nil {
		return false
	}
	if strings.TrimSpace(s.path) != "" {
		return !isBackgroundSQLiteMemoryDSN(s.dsn)
	}
	dsn := strings.TrimSpace(s.dsn)
	// StoreDSN is a supported configuration path. Any non-memory DSN is
	// considered restart-survivable; only the explicit in-memory forms are
	// rejected.
	return dsn != "" && !isBackgroundSQLiteMemoryDSN(dsn)
}

// Path returns the configured on-disk path when one is used.
func (s *SQLiteStore) Path() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.path)
}

func (s *SQLiteStore) ensure() error {
	if s == nil {
		return fmt.Errorf("background store is not initialized")
	}
	s.openMu.RLock()
	if s.closed {
		s.openMu.RUnlock()
		return fmt.Errorf("background store is closed")
	}
	if s.db != nil || s.openErr != nil {
		err := s.openErr
		s.openMu.RUnlock()
		return err
	}
	s.openMu.RUnlock()

	s.openOnce.Do(func() {
		s.openMu.Lock()
		defer s.openMu.Unlock()
		if s.closed {
			s.openErr = fmt.Errorf("background store is closed")
			return
		}
		if s.db != nil || s.openErr != nil {
			return
		}
		if err := ensureBackgroundStoreDirectory(s.path); err != nil {
			s.openErr = err
			return
		}
		var db *sql.DB
		var err error
		if isBackgroundSQLiteMemoryDSN(s.dsn) {
			db, err = sql.Open("sqlite3", s.dsn)
			if err == nil {
				db.SetMaxOpenConns(1)
				db.SetMaxIdleConns(1)
			}
		} else {
			// 共享文件库统一并发基线：WAL + busy_timeout + 单连接池 + 锁重试。
			xdb, oerr := sqliteutil.OpenFile(s.dsn, true)
			db, err = xdb, oerr
		}
		if err != nil {
			s.openErr = fmt.Errorf("open background db: %w", err)
			return
		}
		bootstrap := &SQLiteStore{db: db}
		if err := bootstrap.init(context.Background()); err != nil {
			_ = db.Close()
			s.openErr = err
			return
		}
		s.db = db
	})

	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.openErr
}

func (s *SQLiteStore) durableFileExists() bool {
	if s == nil {
		return false
	}
	path := strings.TrimSpace(s.path)
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// ensureForRead opens the durable backend only when it already exists (or was
// previously opened). For a brand-new path-backed store, callers can treat the
// absent file as an empty result set without creating background.sqlite.
func (s *SQLiteStore) ensureForRead() (skipEmpty bool, err error) {
	if s == nil {
		return false, fmt.Errorf("background store is not initialized")
	}
	if s.Opened() || s.durableFileExists() {
		return false, s.ensure()
	}
	if strings.TrimSpace(s.path) == "" {
		return false, s.ensure()
	}
	return true, nil
}

// Close closes the store.
func (s *SQLiteStore) Close() error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	defer s.openMu.Unlock()
	s.closed = true
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// UpsertJob upserts a background job record.
func (s *SQLiteStore) SaveJob(ctx context.Context, job Job) error {
	return s.upsertJob(ctx, job)
}

// UpdateJob updates a background job record.
func (s *SQLiteStore) UpdateJob(ctx context.Context, job Job) error {
	return s.upsertJob(ctx, job)
}

// ForgetJob removes one record after the caller has verified that it is
// terminal and owned by the calling session.
func (s *SQLiteStore) ForgetJob(ctx context.Context, jobID string) error {
	if s == nil {
		return fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return fmt.Errorf("job id is required")
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("begin background forget tx: %w", err)
	}
	defer tx.Rollback()
	if err := deleteJobAndEvents(ctx, tx, jobID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit background forget: %w", err)
	}
	return nil
}

// Explicit forget and age-based pruning have the same ownership boundary.
// Older databases have no cascading foreign key on background_job_events.
func deleteJobAndEvents(ctx context.Context, tx *sql.Tx, jobID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM background_job_events WHERE job_id = ?`, jobID); err != nil {
		return fmt.Errorf("delete background job events: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM background_jobs WHERE id = ?`, jobID); err != nil {
		return fmt.Errorf("delete background job: %w", err)
	}
	return nil
}

// terminalStatusesSQL lists the statuses that absorb writes: once a row is
// terminal no further state transition is allowed (P0, 2026-09-28). It is
// shared by UpdateJobCAS and mirrors IsTerminalStatus.
const terminalStatusesSQL = "'completed','failed','cancelled','timed_out','orphaned','interrupted','expired','abandoned'"

// UpdateJobCAS persists job only when the stored row still carries
// expectedVersion and has not reached a terminal status. It reports whether the
// write landed; callers must re-read the store when it did not. This is the
// optimistic-concurrency guard that keeps a stale writer (another manager
// instance sharing the database, or a racing goroutine) from overwriting a
// terminal state such as cancelled with orphaned/completed (2026-09-28).
func (s *SQLiteStore) UpdateJobCAS(ctx context.Context, job Job, expectedVersion int64) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return false, err
	}
	if strings.TrimSpace(job.ID) == "" {
		return false, fmt.Errorf("job id is required")
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}
	metadataJSON := "{}"
	if len(job.Metadata) > 0 {
		payload, err := json.Marshal(job.Metadata)
		if err != nil {
			return false, fmt.Errorf("marshal job metadata: %w", err)
		}
		metadataJSON = string(payload)
	}
	kind := strings.TrimSpace(job.Kind)
	if kind == "" {
		kind = "unknown"
	}
	sessionID := strings.TrimSpace(job.SessionID)
	result, err := s.db.ExecContext(ctx, `
        UPDATE background_jobs SET
            session_id = ?, kind = ?, status = ?, message = ?, command = ?, cwd = ?,
            priority = ?, created_at = ?, started_at = ?, finished_at = ?, exit_code = ?,
            log_path = ?, metadata_json = ?, state_version = state_version + 1,
            owner_instance_id = ?, lease_expires_at = ?, queued_at = ?, deadline_at = ?
        WHERE id = ? AND state_version = ? AND status NOT IN (`+terminalStatusesSQL+`)
    `,
		sessionID,
		kind,
		string(job.Status),
		nullIfEmpty(job.Message),
		nullIfEmpty(job.Command),
		nullIfEmpty(job.Cwd),
		job.Priority,
		job.CreatedAt.UTC().Format(time.RFC3339Nano),
		formatTimePtr(job.StartedAt),
		formatTimePtr(job.FinishedAt),
		job.ExitCode,
		nullIfEmpty(job.LogPath),
		metadataJSON,
		nullIfEmpty(job.OwnerInstanceID),
		formatTimePtr(job.LeaseExpiresAt),
		formatTimePtr(job.QueuedAt),
		formatTimePtr(job.DeadlineAt),
		job.ID,
		expectedVersion,
	)
	if err != nil {
		return false, fmt.Errorf("update background job (cas): %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update background job (cas) rows affected: %w", err)
	}
	return affected > 0, nil
}

// UpdateJobOutputDrain persists the versioned drain ledger on both live and
// terminal rows. It deliberately touches metadata only: terminal job state is
// immutable under UpdateJobCAS, but late-output accounting must still survive a
// process restart.
func (s *SQLiteStore) UpdateJobOutputDrain(ctx context.Context, jobID string, ledger outputdrain.Ledger) error {
	if s == nil {
		return fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return fmt.Errorf("job id is required")
	}
	var metadataJSON string
	err := s.db.QueryRowContext(ctx, `SELECT metadata_json FROM background_jobs WHERE id = ?`, jobID).Scan(&metadataJSON)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read background job metadata for output drain: %w", err)
	}
	metadata := map[string]interface{}{}
	if strings.TrimSpace(metadataJSON) != "" {
		if err := json.Unmarshal([]byte(metadataJSON), &metadata); err != nil {
			return fmt.Errorf("decode background job metadata for output drain: %w", err)
		}
	}
	storeOutputDrainMetadata(metadata, ledger)
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode background job metadata for output drain: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE background_jobs SET metadata_json = ? WHERE id = ?`, string(encoded), jobID); err != nil {
		return fmt.Errorf("update background job output drain: %w", err)
	}
	return nil
}

// ListOutputDrainLedgers returns terminal jobs whose drain ledger falls in the
// metrics window. Legacy rows without a ledger are skipped.
func (s *SQLiteStore) ListOutputDrainLedgers(ctx context.Context, since, until time.Time) ([]outputdrain.Ledger, error) {
	if s == nil {
		return nil, nil
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	query := `SELECT metadata_json FROM background_jobs WHERE finished_at IS NOT NULL`
	args := make([]interface{}, 0, 2)
	if !since.IsZero() {
		query += ` AND finished_at >= ?`
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	if !until.IsZero() {
		query += ` AND finished_at <= ?`
		args = append(args, until.UTC().Format(time.RFC3339Nano))
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list background output drain ledgers: %w", err)
	}
	defer rows.Close()
	ledgers := make([]outputdrain.Ledger, 0)
	for rows.Next() {
		var metadataJSON string
		if err := rows.Scan(&metadataJSON); err != nil {
			return nil, fmt.Errorf("scan background output drain ledger: %w", err)
		}
		if strings.TrimSpace(metadataJSON) == "" {
			continue
		}
		metadata := map[string]interface{}{}
		if err := json.Unmarshal([]byte(metadataJSON), &metadata); err != nil {
			continue
		}
		if ledger, ok := outputDrainLedgerFromMetadata(metadata); ok {
			ledgers = append(ledgers, ledger)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate background output drain ledgers: %w", err)
	}
	return ledgers, nil
}

func (s *SQLiteStore) upsertJob(ctx context.Context, job Job) error {
	if s == nil {
		return fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if strings.TrimSpace(job.ID) == "" {
		return fmt.Errorf("job id is required")
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}
	metadataJSON := "{}"
	if len(job.Metadata) > 0 {
		payload, err := json.Marshal(job.Metadata)
		if err != nil {
			return fmt.Errorf("marshal job metadata: %w", err)
		}
		metadataJSON = string(payload)
	}
	kind := strings.TrimSpace(job.Kind)
	if kind == "" {
		kind = "unknown"
	}
	sessionID := strings.TrimSpace(job.SessionID)
	_, err := s.db.ExecContext(ctx, `
        INSERT INTO background_jobs (
            id, session_id, kind, status, message, command, cwd, priority, created_at,
            started_at, finished_at, exit_code, log_path, metadata_json, state_version,
            owner_instance_id, lease_expires_at, queued_at, deadline_at,
            interactive, tty, cols, rows
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET
            session_id = excluded.session_id,
            kind = excluded.kind,
            status = excluded.status,
            message = excluded.message,
            command = excluded.command,
            cwd = excluded.cwd,
            priority = excluded.priority,
            created_at = excluded.created_at,
            started_at = excluded.started_at,
            finished_at = excluded.finished_at,
            exit_code = excluded.exit_code,
            log_path = excluded.log_path,
            metadata_json = excluded.metadata_json,
            state_version = excluded.state_version,
            owner_instance_id = excluded.owner_instance_id,
            lease_expires_at = excluded.lease_expires_at,
            queued_at = excluded.queued_at,
            deadline_at = excluded.deadline_at,
            interactive = excluded.interactive,
            tty = excluded.tty,
            cols = excluded.cols,
            rows = excluded.rows
    `,
		job.ID,
		sessionID,
		kind,
		string(job.Status),
		nullIfEmpty(job.Message),
		nullIfEmpty(job.Command),
		nullIfEmpty(job.Cwd),
		job.Priority,
		job.CreatedAt.UTC().Format(time.RFC3339Nano),
		formatTimePtr(job.StartedAt),
		formatTimePtr(job.FinishedAt),
		job.ExitCode,
		nullIfEmpty(job.LogPath),
		metadataJSON,
		job.StateVersion,
		nullIfEmpty(job.OwnerInstanceID),
		formatTimePtr(job.LeaseExpiresAt),
		formatTimePtr(job.QueuedAt),
		formatTimePtr(job.DeadlineAt),
		job.Interactive,
		job.TTY,
		job.Cols,
		job.Rows,
	)
	if err != nil {
		return fmt.Errorf("upsert background job: %w", err)
	}
	return nil
}

// GetJob returns a background job.
func (s *SQLiteStore) GetJob(ctx context.Context, jobID string) (*Job, error) {
	if s == nil {
		return nil, fmt.Errorf("background store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	row := s.db.QueryRowContext(ctx, `
        SELECT id, session_id, kind, status, message, command, cwd, priority, created_at,
               started_at, finished_at, exit_code, log_path, metadata_json, state_version,
               owner_instance_id, lease_expires_at, queued_at, deadline_at,
               interactive, tty, cols, rows
        FROM background_jobs
        WHERE id = ?
    `, jobID)

	var (
		job              Job
		statusRaw        string
		messageRaw       sql.NullString
		createdAtRaw     string
		startedAtRaw     sql.NullString
		finishedAtRaw    sql.NullString
		sessionIDRaw     sql.NullString
		kindRaw          sql.NullString
		commandRaw       sql.NullString
		cwdRaw           sql.NullString
		logPathRaw       sql.NullString
		metadataJSON     string
		exitCodeRaw      sql.NullInt64
		ownerInstanceRaw sql.NullString
		leaseRaw         sql.NullString
		queuedAtRaw      sql.NullString
		deadlineRaw      sql.NullString
		interactiveRaw   sql.NullInt64
		ttyRaw           sql.NullInt64
		colsRaw          sql.NullInt64
		rowsRaw          sql.NullInt64
	)
	if err := row.Scan(
		&job.ID,
		&sessionIDRaw,
		&kindRaw,
		&statusRaw,
		&messageRaw,
		&commandRaw,
		&cwdRaw,
		&job.Priority,
		&createdAtRaw,
		&startedAtRaw,
		&finishedAtRaw,
		&exitCodeRaw,
		&logPathRaw,
		&metadataJSON,
		&job.StateVersion,
		&ownerInstanceRaw,
		&leaseRaw,
		&queuedAtRaw,
		&deadlineRaw,
		&interactiveRaw,
		&ttyRaw,
		&colsRaw,
		&rowsRaw,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get background job: %w", err)
	}

	job.Status = JobStatus(statusRaw)
	if messageRaw.Valid {
		job.Message = messageRaw.String
	}
	if sessionIDRaw.Valid {
		job.SessionID = sessionIDRaw.String
	}
	if kindRaw.Valid {
		job.Kind = kindRaw.String
	}
	if commandRaw.Valid {
		job.Command = commandRaw.String
	}
	if cwdRaw.Valid {
		job.Cwd = cwdRaw.String
	}
	if logPathRaw.Valid {
		job.LogPath = logPathRaw.String
	}
	if createdAtRaw != "" {
		job.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
	}
	if startedAtRaw.Valid {
		if parsed, err := time.Parse(time.RFC3339Nano, startedAtRaw.String); err == nil {
			job.StartedAt = &parsed
		}
	}
	if finishedAtRaw.Valid {
		if parsed, err := time.Parse(time.RFC3339Nano, finishedAtRaw.String); err == nil {
			job.FinishedAt = &parsed
		}
	}
	if exitCodeRaw.Valid {
		code := int(exitCodeRaw.Int64)
		job.ExitCode = &code
	}
	if metadataJSON != "" {
		_ = json.Unmarshal([]byte(metadataJSON), &job.Metadata)
	}
	if ownerInstanceRaw.Valid {
		job.OwnerInstanceID = ownerInstanceRaw.String
	}
	job.LeaseExpiresAt = parseTimePtr(leaseRaw)
	job.QueuedAt = parseTimePtr(queuedAtRaw)
	job.DeadlineAt = parseTimePtr(deadlineRaw)
	job.Interactive = interactiveRaw.Valid && interactiveRaw.Int64 != 0
	job.TTY = ttyRaw.Valid && ttyRaw.Int64 != 0
	if colsRaw.Valid {
		job.Cols = int(colsRaw.Int64)
	}
	if rowsRaw.Valid {
		job.Rows = int(rowsRaw.Int64)
	}
	job.RestartPolicy = normalizeLoadedRestartPolicy(job)

	return &job, nil
}

// ListJobs returns background jobs matching the filter.
func (s *SQLiteStore) ListJobs(ctx context.Context, filter JobFilter) ([]Job, error) {
	if s == nil {
		return nil, fmt.Errorf("background store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}

	clauses := make([]string, 0, 2)
	args := make([]interface{}, 0, 4)
	if strings.TrimSpace(filter.SessionID) != "" {
		clauses = append(clauses, "session_id = ?")
		args = append(args, strings.TrimSpace(filter.SessionID))
	}
	if turnID := strings.TrimSpace(filter.RequiredTurnID); turnID != "" {
		clauses = append(clauses, "json_extract(metadata_json, '$.parent_turn_id') = ? AND json_extract(metadata_json, '$.finalization_policy') = ?")
		args = append(args, turnID, string(JobPolicyRequired))
	}
	if len(filter.Status) > 0 {
		statuses := make([]string, 0, len(filter.Status))
		for _, status := range filter.Status {
			if strings.TrimSpace(string(status)) == "" {
				continue
			}
			statuses = append(statuses, string(status))
		}
		if len(statuses) > 0 {
			placeholders := make([]string, len(statuses))
			for i, value := range statuses {
				placeholders[i] = "?"
				args = append(args, value)
			}
			clauses = append(clauses, "status IN ("+strings.Join(placeholders, ",")+")")
		}
	}

	query := `
		SELECT id, session_id, kind, status, message, command, cwd, priority, created_at,
		       started_at, finished_at, exit_code, log_path, metadata_json, state_version,
		       owner_instance_id, lease_expires_at, queued_at, deadline_at,
		       interactive, tty, cols, rows
		FROM background_jobs
	`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	// Older rows may carry a timezone offset. SQLite compares instants to
	// millisecond precision. Break ties with the full UTC fractional part:
	// RFC3339Nano omits trailing zeros, so the final Z must not sort above
	// a later digit (or a decimal point). Match Manager.ListJobs for ties.
	query += " ORDER BY julianday(created_at) DESC, rtrim(created_at, 'Z') DESC, id ASC"

	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
		if filter.Offset > 0 {
			query += " OFFSET ?"
			args = append(args, filter.Offset)
		}
	} else if filter.Offset > 0 {
		query += " LIMIT -1 OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list background jobs: %w", err)
	}
	defer rows.Close()

	jobs := make([]Job, 0)
	for rows.Next() {
		var (
			job              Job
			statusRaw        string
			messageRaw       sql.NullString
			createdAtRaw     string
			startedAtRaw     sql.NullString
			finishedAtRaw    sql.NullString
			sessionIDRaw     sql.NullString
			kindRaw          sql.NullString
			commandRaw       sql.NullString
			cwdRaw           sql.NullString
			logPathRaw       sql.NullString
			metadataJSON     string
			exitCodeRaw      sql.NullInt64
			ownerInstanceRaw sql.NullString
			leaseRaw         sql.NullString
			queuedAtRaw      sql.NullString
			deadlineRaw      sql.NullString
			interactiveRaw   sql.NullInt64
			ttyRaw           sql.NullInt64
			colsRaw          sql.NullInt64
			rowsRaw          sql.NullInt64
		)
		if err := rows.Scan(
			&job.ID,
			&sessionIDRaw,
			&kindRaw,
			&statusRaw,
			&messageRaw,
			&commandRaw,
			&cwdRaw,
			&job.Priority,
			&createdAtRaw,
			&startedAtRaw,
			&finishedAtRaw,
			&exitCodeRaw,
			&logPathRaw,
			&metadataJSON,
			&job.StateVersion,
			&ownerInstanceRaw,
			&leaseRaw,
			&queuedAtRaw,
			&deadlineRaw,
			&interactiveRaw,
			&ttyRaw,
			&colsRaw,
			&rowsRaw,
		); err != nil {
			return nil, fmt.Errorf("scan background job: %w", err)
		}
		job.Status = JobStatus(statusRaw)
		if messageRaw.Valid {
			job.Message = messageRaw.String
		}
		if sessionIDRaw.Valid {
			job.SessionID = sessionIDRaw.String
		}
		if kindRaw.Valid {
			job.Kind = kindRaw.String
		}
		if commandRaw.Valid {
			job.Command = commandRaw.String
		}
		if cwdRaw.Valid {
			job.Cwd = cwdRaw.String
		}
		if logPathRaw.Valid {
			job.LogPath = logPathRaw.String
		}
		if createdAtRaw != "" {
			job.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
		}
		if startedAtRaw.Valid {
			if parsed, err := time.Parse(time.RFC3339Nano, startedAtRaw.String); err == nil {
				job.StartedAt = &parsed
			}
		}
		if finishedAtRaw.Valid {
			if parsed, err := time.Parse(time.RFC3339Nano, finishedAtRaw.String); err == nil {
				job.FinishedAt = &parsed
			}
		}
		if exitCodeRaw.Valid {
			code := int(exitCodeRaw.Int64)
			job.ExitCode = &code
		}
		if metadataJSON != "" {
			_ = json.Unmarshal([]byte(metadataJSON), &job.Metadata)
		}
		if ownerInstanceRaw.Valid {
			job.OwnerInstanceID = ownerInstanceRaw.String
		}
		job.LeaseExpiresAt = parseTimePtr(leaseRaw)
		job.QueuedAt = parseTimePtr(queuedAtRaw)
		job.DeadlineAt = parseTimePtr(deadlineRaw)
		job.Interactive = interactiveRaw.Valid && interactiveRaw.Int64 != 0
		job.TTY = ttyRaw.Valid && ttyRaw.Int64 != 0
		if colsRaw.Valid {
			job.Cols = int(colsRaw.Int64)
		}
		if rowsRaw.Valid {
			job.Rows = int(rowsRaw.Int64)
		}
		job.RestartPolicy = normalizeLoadedRestartPolicy(job)
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return jobs, nil
}

// PruneJobs deletes terminal jobs whose terminal timestamp is older than before.
func (s *SQLiteStore) PruneJobs(ctx context.Context, before time.Time) ([]Job, error) {
	return s.pruneJobs(ctx, before, nil)
}

// PruneJobsExcept is PruneJobs with a caller-supplied pin predicate. A job for
// which guard returns true is retained even when it is otherwise expired.
func (s *SQLiteStore) PruneJobsExcept(ctx context.Context, before time.Time, guard func(Job) bool) ([]Job, error) {
	return s.pruneJobs(ctx, before, guard)
}

func (s *SQLiteStore) pruneJobs(ctx context.Context, before time.Time, guard func(Job) bool) ([]Job, error) {
	if s == nil {
		return nil, fmt.Errorf("background store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	if before.IsZero() {
		return nil, nil
	}
	candidates, err := s.ListJobs(ctx, JobFilter{Status: []JobStatus{
		StatusCompleted, StatusFailed, StatusTimedOut, StatusCancelled, StatusOrphaned,
		StatusInterrupted, StatusExpired, StatusAbandoned,
	}})
	if err != nil {
		return nil, err
	}
	expired := make([]Job, 0)
	for _, job := range candidates {
		reference := job.CreatedAt
		if job.FinishedAt != nil && !job.FinishedAt.IsZero() {
			reference = *job.FinishedAt
		}
		if !reference.IsZero() && reference.Before(before) {
			if guard != nil && guard(job) {
				continue
			}
			expired = append(expired, job)
		}
	}
	if len(expired) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return nil, fmt.Errorf("begin background prune tx: %w", err)
	}
	for _, job := range expired {
		if err := deleteJobAndEvents(ctx, tx, job.ID); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit background prune: %w", err)
	}
	return expired, nil
}

// AppendEvent stores a job event and returns its sequence.
func (s *SQLiteStore) AppendEvent(ctx context.Context, jobID, eventType string, payload map[string]interface{}) error {
	if s == nil {
		return fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return fmt.Errorf("job id is required")
	}
	if strings.TrimSpace(eventType) == "" {
		return fmt.Errorf("event type is required")
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}
	createdAt := time.Now().UTC()

	// 读后写（SELECT MAX(seq)+1 → INSERT）：background.sqlite 由 aicli 与
	// runtime-server 共享，deferred 事务会被并发写者顶成
	// SQLITE_BUSY_SNAPSHOT/517（重试同一事务永不成功）。IMMEDIATE 先取写锁。
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("begin job event tx: %w", err)
	}

	storedPayload, err := backgroundEventPayloadForStorage(ctx, tx, jobID, eventType, payload)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	payloadJSON, err := json.Marshal(storedPayload)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("marshal job event payload: %w", err)
	}

	// Waiters can observe a terminal job and forget it before the producer
	// finishes publishing events. Allocate a sequence only for a live row,
	// under the same write lock as the insert and any concurrent deletion.
	var seq int64
	if err := tx.QueryRowContext(ctx, `
        SELECT COALESCE((SELECT MAX(seq) FROM background_job_events WHERE job_id = j.id), 0) + 1
        FROM background_jobs AS j WHERE j.id = ?
    `, jobID).Scan(&seq); err != nil {
		_ = tx.Rollback()
		if err == sql.ErrNoRows {
			return nil
		}
		return fmt.Errorf("next job event seq: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
        INSERT INTO background_job_events (
            job_id, seq, type, payload_json, created_at
        ) VALUES (?, ?, ?, ?, ?)
    `, jobID, seq, strings.TrimSpace(eventType), string(payloadJSON), createdAt.Format(time.RFC3339Nano))
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("insert job event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit job event: %w", err)
	}
	return nil
}

// ListEvents returns job events after the specified sequence.
func (s *SQLiteStore) ListEvents(ctx context.Context, jobID string, afterSeq int64, limit int) ([]JobEvent, error) {
	if s == nil {
		return nil, fmt.Errorf("background store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, fmt.Errorf("job id is required")
	}
	query := `
        SELECT seq, type, payload_json, created_at
        FROM background_job_events
        WHERE job_id = ? AND seq > ?
        ORDER BY seq ASC
    `
	args := []interface{}{jobID, afterSeq}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list job events: %w", err)
	}
	defer rows.Close()

	events := make([]JobEvent, 0)
	for rows.Next() {
		var (
			seq        int64
			eventType  string
			payloadRaw string
			createdRaw string
		)
		if err := rows.Scan(&seq, &eventType, &payloadRaw, &createdRaw); err != nil {
			return nil, fmt.Errorf("scan job event: %w", err)
		}
		event := JobEvent{Seq: seq, JobID: jobID, Type: eventType, Payload: map[string]interface{}{}}
		if payloadRaw != "" {
			_ = json.Unmarshal([]byte(payloadRaw), &event.Payload)
		}
		if createdRaw != "" {
			event.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	needsHydration := false
	for index := range events {
		if backgroundOutputNeedsHydration(&events[index]) {
			needsHydration = true
			break
		}
	}
	if needsHydration {
		var jobLogPath string
		_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(log_path, '') FROM background_jobs WHERE id = ?`, jobID).Scan(&jobLogPath)
		if logFile, err := os.Open(strings.TrimSpace(jobLogPath)); err == nil {
			defer logFile.Close()
			for index := range events {
				hydrateBackgroundOutputPayload(&events[index], logFile)
			}
		}
	}
	return events, nil
}

func (s *SQLiteStore) init(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
        CREATE TABLE IF NOT EXISTS background_jobs (
            id TEXT PRIMARY KEY,
            session_id TEXT NOT NULL,
            kind TEXT NOT NULL,
            status TEXT NOT NULL,
            message TEXT,
            command TEXT,
            cwd TEXT,
            priority INTEGER NOT NULL DEFAULT 0,
            created_at TEXT NOT NULL,
            started_at TEXT,
            finished_at TEXT,
            exit_code INTEGER,
            log_path TEXT,
            metadata_json BLOB
        )
    `); err != nil {
		return fmt.Errorf("create background_jobs table: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
        CREATE TABLE IF NOT EXISTS background_job_events (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            job_id TEXT NOT NULL,
            seq INTEGER NOT NULL,
            type TEXT NOT NULL,
            payload_json BLOB NOT NULL,
            created_at TEXT NOT NULL,
            UNIQUE(job_id, seq)
        )
    `); err != nil {
		return fmt.Errorf("create background_job_events table: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
        CREATE INDEX IF NOT EXISTS idx_background_job_events_job_seq
        ON background_job_events(job_id, seq)
    `); err != nil {
		return fmt.Errorf("create background_job_events index: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
        CREATE TABLE IF NOT EXISTS runtime_instances (
            instance_id TEXT PRIMARY KEY,
            pid INTEGER,
            host TEXT,
            started_at TEXT NOT NULL,
            heartbeat_at TEXT NOT NULL,
            state TEXT NOT NULL
        )
    `); err != nil {
		return fmt.Errorf("create runtime_instances table: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
        CREATE INDEX IF NOT EXISTS idx_runtime_instances_heartbeat
        ON runtime_instances(heartbeat_at)
    `); err != nil {
		return fmt.Errorf("create runtime_instances index: %w", err)
	}
	if err := s.ensureBackgroundJobsColumn(ctx, "message", "TEXT"); err != nil {
		return err
	}
	if err := s.ensureBackgroundJobsColumn(ctx, "state_version", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureBackgroundJobsColumn(ctx, "owner_instance_id", "TEXT"); err != nil {
		return err
	}
	if err := s.ensureBackgroundJobsColumn(ctx, "lease_expires_at", "TEXT"); err != nil {
		return err
	}
	if err := s.ensureBackgroundJobsColumn(ctx, "queued_at", "TEXT"); err != nil {
		return err
	}
	if err := s.ensureBackgroundJobsColumn(ctx, "deadline_at", "TEXT"); err != nil {
		return err
	}
	// Interactive session columns (2026-10-11): additive, default-off.
	for _, column := range []struct{ name, typ string }{
		{"interactive", "INTEGER NOT NULL DEFAULT 0"},
		{"tty", "INTEGER NOT NULL DEFAULT 0"},
		{"cols", "INTEGER"},
		{"rows", "INTEGER"},
	} {
		if err := s.ensureBackgroundJobsColumn(ctx, column.name, column.typ); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLiteStore) ensureBackgroundJobsColumn(ctx context.Context, columnName, columnType string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("background store is not initialized")
	}
	exists, err := s.backgroundJobsColumnExists(ctx, columnName)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE background_jobs ADD COLUMN %s %s`, columnName, columnType)); err != nil {
		// Two processes sharing this store race the same migration: both see
		// the column missing, one ALTER wins and the loser gets "duplicate
		// column name". Re-inspect before failing the whole open (2026-09-29).
		if existsNow, checkErr := s.backgroundJobsColumnExists(ctx, columnName); checkErr == nil && existsNow {
			return nil
		}
		return fmt.Errorf("alter background_jobs add %s: %w", columnName, err)
	}
	return nil
}

func (s *SQLiteStore) backgroundJobsColumnExists(ctx context.Context, columnName string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(background_jobs)`)
	if err != nil {
		return false, fmt.Errorf("inspect background_jobs schema: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			cid        int
			name       string
			typ        string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultVal, &pk); err != nil {
			return false, fmt.Errorf("scan background_jobs schema: %w", err)
		}
		if strings.EqualFold(name, columnName) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("iterate background_jobs schema: %w", err)
	}
	return false, nil
}

// UpsertRuntimeInstance registers a runtime instance or refreshes its
// heartbeat.
func (s *SQLiteStore) UpsertRuntimeInstance(ctx context.Context, instance RuntimeInstance) error {
	if s == nil {
		return fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	id := strings.TrimSpace(instance.ID)
	if id == "" {
		return fmt.Errorf("instance id is required")
	}
	state := strings.TrimSpace(instance.State)
	if state == "" {
		state = "running"
	}
	startedAt := instance.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	heartbeatAt := instance.HeartbeatAt
	if heartbeatAt.IsZero() {
		heartbeatAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
        INSERT INTO runtime_instances (instance_id, pid, host, started_at, heartbeat_at, state)
        VALUES (?, ?, ?, ?, ?, ?)
        ON CONFLICT(instance_id) DO UPDATE SET
            pid = excluded.pid,
            host = excluded.host,
            heartbeat_at = excluded.heartbeat_at,
            state = excluded.state
    `, id, instance.PID, nullIfEmpty(instance.Host), startedAt.UTC().Format(time.RFC3339Nano), heartbeatAt.UTC().Format(time.RFC3339Nano), state); err != nil {
		return fmt.Errorf("upsert runtime instance: %w", err)
	}
	return nil
}

// MarkRuntimeInstanceStopped records a clean shutdown so peers stop treating
// this instance's leases as live.
func (s *SQLiteStore) MarkRuntimeInstanceStopped(ctx context.Context, instanceID string, at time.Time) error {
	if s == nil {
		return fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
        UPDATE runtime_instances SET state = 'stopped', heartbeat_at = ? WHERE instance_id = ?
    `, at.UTC().Format(time.RFC3339Nano), strings.TrimSpace(instanceID)); err != nil {
		return fmt.Errorf("mark runtime instance stopped: %w", err)
	}
	return nil
}

// RenewJobLeases extends the lease of every non-terminal job owned by owner.
// Leases are deliberately not a state transition: state_version is untouched.
func (s *SQLiteStore) RenewJobLeases(ctx context.Context, ownerInstanceID string, leaseExpiresAt time.Time) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("background store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return 0, err
	}
	owner := strings.TrimSpace(ownerInstanceID)
	if owner == "" {
		return 0, nil
	}
	result, err := s.db.ExecContext(ctx, `
        UPDATE background_jobs SET lease_expires_at = ?
        WHERE owner_instance_id = ? AND status NOT IN (`+terminalStatusesSQL+`)
    `, leaseExpiresAt.UTC().Format(time.RFC3339Nano), owner)
	if err != nil {
		return 0, fmt.Errorf("renew background job leases: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("renew background job leases rows: %w", err)
	}
	return affected, nil
}

// ReleaseJobLeases marks every non-terminal job owned by owner as immediately
// reclaimable (clean shutdown). It is modelled as an already-expired lease so
// peers can recover the jobs without waiting out the TTL.
func (s *SQLiteStore) ReleaseJobLeases(ctx context.Context, ownerInstanceID string, releasedAt time.Time) (int64, error) {
	if releasedAt.IsZero() {
		releasedAt = time.Now().UTC()
	}
	return s.RenewJobLeases(ctx, ownerInstanceID, releasedAt.Add(-time.Second))
}

// ListRuntimeInstances returns known runtime instances, newest heartbeat first.
func (s *SQLiteStore) ListRuntimeInstances(ctx context.Context) ([]RuntimeInstance, error) {
	if s == nil {
		return nil, fmt.Errorf("background store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
        SELECT instance_id, pid, host, started_at, heartbeat_at, state
        FROM runtime_instances ORDER BY heartbeat_at DESC
    `)
	if err != nil {
		return nil, fmt.Errorf("list runtime instances: %w", err)
	}
	defer rows.Close()

	instances := make([]RuntimeInstance, 0)
	for rows.Next() {
		var (
			instance     RuntimeInstance
			pidRaw       sql.NullInt64
			hostRaw      sql.NullString
			startedRaw   string
			heartbeatRaw string
			stateRaw     string
		)
		if err := rows.Scan(&instance.ID, &pidRaw, &hostRaw, &startedRaw, &heartbeatRaw, &stateRaw); err != nil {
			return nil, fmt.Errorf("scan runtime instance: %w", err)
		}
		if pidRaw.Valid {
			instance.PID = int(pidRaw.Int64)
		}
		if hostRaw.Valid {
			instance.Host = hostRaw.String
		}
		instance.StartedAt, _ = time.Parse(time.RFC3339Nano, startedRaw)
		instance.HeartbeatAt, _ = time.Parse(time.RFC3339Nano, heartbeatRaw)
		instance.State = stateRaw
		instances = append(instances, instance)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return instances, nil
}

func resolveLazyBackgroundDSN(cfg *StoreConfig) (string, string, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	if path := strings.TrimSpace(cfg.Path); path != "" {
		return path, path, nil
	}
	if dsn := strings.TrimSpace(cfg.DSN); dsn != "" {
		return dsn, "", nil
	}
	return fmt.Sprintf("file:background-store-%s?mode=memory&cache=shared", uuid.NewString()), "", nil
}

func ensureBackgroundStoreDirectory(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if dir == "." || dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create background store directory: %w", err)
	}
	return nil
}

// resolveBackgroundDSN keeps the historical helper for callers/tests that only need a DSN.
// Directory creation is deferred until ensure() for path-backed stores.
func resolveBackgroundDSN(cfg *StoreConfig) (string, error) {
	dsn, _, err := resolveLazyBackgroundDSN(cfg)
	return dsn, err
}

func isBackgroundSQLiteMemoryDSN(dsn string) bool {
	lower := strings.ToLower(strings.TrimSpace(dsn))
	return lower == ":memory:" || strings.Contains(lower, "mode=memory")
}

func nullIfEmpty(value string) interface{} {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	return trimmed
}

func formatTimePtr(value *time.Time) interface{} {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// parseTimePtr decodes an RFC3339Nano timestamp column; empty/invalid values
// become nil so legacy rows keep working.
func parseTimePtr(value sql.NullString) *time.Time {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value.String)
	if err != nil {
		return nil
	}
	return &parsed
}

func normalizeLoadedRestartPolicy(job Job) RestartPolicy {
	if normalized := normalizeRestartPolicy(job.RestartPolicy); normalized != RestartPolicyFail {
		return normalized
	}
	if text, ok := stringMetadataValue(job.Metadata, "restart_policy"); ok {
		return normalizeRestartPolicy(RestartPolicy(text))
	}
	return RestartPolicyFail
}
