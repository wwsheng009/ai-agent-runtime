package supervision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// ErrRunNotFound is returned when an execution run row does not exist.
var ErrRunNotFound = errors.New("execution run not found")

// ErrRunConflict is returned when a CAS update fails because the run changed.
var ErrRunConflict = errors.New("execution run version conflict")

// RunProgressEvent is the unified progress recorder input (doc 5.4). Seq is
// optional: zero lets the store assign progress_seq = MAX+1, while a caller
// supplied seq is used for out-of-order dedup.
type RunProgressEvent struct {
	RunID string
	Kind  string
	Seq   int64
	// BudgetLevel / BudgetLine / BudgetRatio carry the live turn-budget
	// watermark when the caller has one (建议稿 §4.2 运行中水位). Empty level
	// means "this tick has no budget reading": the stored watermark is left
	// untouched, so ordinary progress ticks can never wipe it.
	BudgetLevel string
	BudgetLine  string
	BudgetRatio float64
}

// CompletionOutboxEntry is a pending terminal completion notification for the
// parent mailbox (doc 7.4). IdempotencyKey is
// "subagent_completion:<run_id>:<terminal_version>".
type CompletionOutboxEntry struct {
	OutboxID         string
	RunID            string
	SessionID        string
	ParentSessionID  string
	RootSessionID    string
	Status           string
	IdempotencyKey   string
	PayloadJSON      string
	Attempts         int
	LastError        string
	DeliveredAt      *time.Time
	ParentMailboxSeq int64
	CreatedAt        time.Time
}

// ExecutionRunStore persists execution runs and the completion outbox.
type ExecutionRunStore interface {
	// CreateExecutionRun inserts a new run. Returns false when the run_id
	// already exists (caller may treat as idempotent success).
	CreateExecutionRun(ctx context.Context, run ExecutionRun) (bool, error)
	// UpdateExecutionRunCAS conditionally updates the run row; expectedVersion
	// must match version. Returns ErrRunConflict on mismatch. Progress fields
	// are monotonic and are never overwritten by a stale full-row snapshot:
	// progress_seq advances via MAX and last_progress_at only follows a strictly
	// newer seq, so a stale CAS cannot rewind live progress.
	UpdateExecutionRunCAS(ctx context.Context, run ExecutionRun, expectedVersion int64) (bool, error)
	// GetExecutionRun loads one run; ErrRunNotFound when absent.
	GetExecutionRun(ctx context.Context, runID string) (*ExecutionRun, error)
	// ListActiveExecutionRuns lists non-terminal runs in status order.
	ListActiveExecutionRuns(ctx context.Context, limit int) ([]ExecutionRun, error)
	// ListExecutionRunsBySession lists runs for a session, newest first.
	ListExecutionRunsBySession(ctx context.Context, sessionID string, limit int) ([]ExecutionRun, error)
	// RecordExecutionProgress updates last_progress_at/progress_seq for an
	// active run. Returns false when the run is terminal or unknown.
	RecordExecutionProgress(ctx context.Context, event RunProgressEvent, now time.Time) (bool, error)
	// RequestExecutionCancel CAS-transitions an active run to
	// cancel_requested with a cancel deadline. Returns false when the run is
	// already canceling/terminal or unknown.
	RequestExecutionCancel(ctx context.Context, runID, source string, grace time.Duration, now time.Time) (bool, error)
	// MarkExecutionRunTerminal CAS-transitions an active run to a terminal
	// status. Terminal->terminal writes are idempotent (returns true).
	MarkExecutionRunTerminal(ctx context.Context, runID, status, errorCode, resultRef string, now time.Time) (bool, error)
	// EnqueueCompletionOutbox inserts an outbox entry; false when the
	// idempotency key already exists.
	EnqueueCompletionOutbox(ctx context.Context, entry CompletionOutboxEntry) (bool, error)
	// ListUndeliveredOutbox lists outbox entries not yet delivered, oldest
	// first.
	ListUndeliveredOutbox(ctx context.Context, limit int) ([]CompletionOutboxEntry, error)
	// MarkOutboxDelivered records the parent mailbox sequence.
	MarkOutboxDelivered(ctx context.Context, outboxID string, parentMailboxSeq int64, now time.Time) (bool, error)
	// MarkOutboxFailed records a delivery failure and increments attempts.
	MarkOutboxFailed(ctx context.Context, outboxID, errText string, now time.Time) (bool, error)
	// PruneExecutionRuns deletes one bounded batch of retention-expired
	// terminal runs and reports how many rows were removed (retention/GC,
	// plan C4-2 / design §6.12).
	PruneExecutionRuns(ctx context.Context, policy ExecutionRunPrunePolicy) (int64, error)
	// TakeoverExecutionRun transfers ownership of a live run to newOwnerID
	// (the explicit, audited override of §6.11) and reports whether the row
	// was claimed. It is CAS-guarded on the fencing token so two concurrent
	// takeovers cannot both win.
	TakeoverExecutionRun(ctx context.Context, runID, newOwnerID string, expectedFencingToken int64, lease time.Duration, now time.Time) (bool, error)
}

var _ ExecutionRunStore = (*SQLiteSupervisionStore)(nil)

// CompletionIntentStore is the atomic terminal+intent capability used by
// CompleteRun. It is kept separate from ExecutionRunStore so stores that only
// implement the notification plane are unaffected.
//
// The terminal transition and the completion outbox intent are committed in a
// single transaction: a failure (or a crash) between the two writes must not
// leave a terminal run with no delivery intent. The returned status is the
// durable winner — when the run was already terminal by a prior completion,
// the existing status wins and is reflected in both the outbox and the caller.
type CompletionIntentStore interface {
	CompleteRunWithIntent(ctx context.Context, runID, status, errorCode, resultRef, payloadJSON string, now time.Time) (durableStatus string, err error)
	// ListTerminalRunsMissingIntent returns a bounded set of historical
	// terminal runs that predate the atomic terminal/intent write.
	ListTerminalRunsMissingIntent(ctx context.Context, limit int) ([]ExecutionRun, error)
	// RepairMissingCompletionIntent inserts the delivery intent for one
	// terminal row using its durable status and version. It is idempotent.
	RepairMissingCompletionIntent(ctx context.Context, runID string, now time.Time) (bool, error)
}

var _ CompletionIntentStore = (*SQLiteSupervisionStore)(nil)

// ExecutionRunWindowFilter scopes a store-wide execution-run window read. The
// window is applied on the accounting instant (finished_at when the run is
// terminal, created_at otherwise — see RunAccountingInstant), so a baseline
// samples "what the runtime terminated in this window".
type ExecutionRunWindowFilter struct {
	// RootSessionID narrows the read to one root scope; empty reads the whole
	// store (deployment baseline).
	RootSessionID string
	// Since/Until bound the window (inclusive). Zero means unbounded.
	Since time.Time
	Until time.Time
	// Limit caps the page (default 200).
	Limit int
}

// ExecutionRunWindowLister is the optional store-wide read used by the C0-E
// metrics snapshot (§7.3): a host that cannot enumerate every session still
// gets a deployment baseline. Window filtering happens in Go against
// RunAccountingInstant — the SQL only narrows the root scope and orders by the
// same instant, because the TEXT columns are RFC3339Nano and lexicographic
// order stops being temporal order once fractional seconds differ.
type ExecutionRunWindowLister interface {
	ListExecutionRunsInWindow(ctx context.Context, filter ExecutionRunWindowFilter) ([]ExecutionRun, error)
}

var _ ExecutionRunWindowLister = (*SQLiteSupervisionStore)(nil)

const (
	executionRunColumns = `run_id, kind, workflow, root_session_id, parent_session_id,
		parent_run_id, session_id, agent_id, attempt, status, owner_id,
		owner_lease_until, started_at, last_heartbeat_at, last_progress_at,
		progress_seq, execution_deadline_at, progress_deadline_at,
		approval_deadline_at, cancel_requested_at, cancel_deadline_at,
		cancel_source, finished_at, max_attempts, fencing_token, result_ref,
		error_code, version, created_at, updated_at,
		turn_id, declared_budget, extension_count, extended_total,
		decision_window_until,
		budget_level, budget_line, budget_ratio`

	// DefaultExecutionRunRetention is the documented retention window (§6.12):
	// a terminal obligation stays readable until turn finalization + 7 days.
	// Operators override it through Config.ExecutionRunRetention.
	DefaultExecutionRunRetention = 7 * 24 * time.Hour
	// DefaultNotificationRetention bounds superseded child lifecycle rows.
	// The latest completion-family row per child is always retained for the
	// obligation resolver; only older resolved rows are eligible.
	DefaultNotificationRetention = 30 * 24 * time.Hour
	// DefaultNotificationPruneLimit bounds one notification retention pass.
	// Notifications accumulate far faster than runs, so the batch is larger
	// than the run GC batch but still bounded to keep the hourly pass cheap.
	DefaultNotificationPruneLimit = 2000
	// MaxNotificationPruneLimit is the hard cap for a caller-supplied batch.
	MaxNotificationPruneLimit = 10000
	// DefaultQueuedRunStaleAfter is how long a never-started run may remain
	// queued before the watchdog treats it as abandoned. A run that cannot
	// start within a day is stale state, not a live obligation.
	DefaultQueuedRunStaleAfter = 24 * time.Hour

	// DefaultExecutionRunPruneLimit bounds one GC pass. GC is opportunistic (it
	// rides the supervisor scan), so a small batch keeps the scan tick flat
	// even on a huge ledger; the next pass removes the next batch.
	DefaultExecutionRunPruneLimit = 200
	// MaxExecutionRunPruneLimit is the hard cap a caller-supplied limit is
	// clamped to, so a misconfigured host cannot turn one scan into an
	// unbounded delete.
	MaxExecutionRunPruneLimit = 1000
)

// ExecutionRunPrunePolicy bounds one execution-run GC pass (plan C4-2).
type ExecutionRunPrunePolicy struct {
	// Now is the clock the retention cutoff is computed from; zero means the
	// current UTC time.
	Now time.Time
	// Retention is the window applied to a terminal run's finished_at; zero
	// means DefaultExecutionRunRetention.
	Retention time.Duration
	// Limit bounds this pass; zero means DefaultExecutionRunPruneLimit and
	// values above MaxExecutionRunPruneLimit are clamped.
	Limit int
}

// CreateExecutionRun inserts a new run; false when run_id already exists.
func (s *SQLiteSupervisionStore) CreateExecutionRun(ctx context.Context, run ExecutionRun) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	run = run.Normalize()
	now := time.Now().UTC()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = now
	}
	query := `INSERT INTO supervision_execution_runs (` + executionRunColumns + `)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err = db.ExecContext(ctx, query,
		run.RunID, run.Kind, run.Workflow, run.RootSessionID, run.ParentSessionID,
		run.ParentRunID, run.SessionID, run.AgentID, run.Attempt, run.Status, run.OwnerID,
		runTimeSQL(run.OwnerLeaseUntil), formatRunTime(run.StartedAt),
		formatRunTime(run.LastHeartbeatAt), formatRunTime(run.LastProgressAt),
		run.ProgressSeq, runTimeSQL(run.ExecutionDeadlineAt),
		runTimeSQL(run.ProgressDeadlineAt), runTimeSQL(run.ApprovalDeadlineAt),
		runTimeSQL(run.CancelRequestedAt), runTimeSQL(run.CancelDeadlineAt),
		run.CancelSource, runTimeSQL(run.FinishedAt), run.MaxAttempts,
		run.FencingToken, run.ResultRef, run.ErrorCode, run.Version,
		formatRunTime(run.CreatedAt), formatRunTime(run.UpdatedAt),
		run.TurnID, int64(run.DeclaredBudget), run.ExtensionCount,
		int64(run.ExtendedTotal), runTimeSQL(run.DecisionWindowUntil),
		run.BudgetLevel, run.BudgetLine, run.BudgetRatio)
	if err != nil {
		if isSQLiteConstraint(err) {
			return false, nil
		}
		return false, fmt.Errorf("create execution run: %w", err)
	}
	return true, nil
}

// UpdateExecutionRunCAS conditionally updates the run row.
func (s *SQLiteSupervisionStore) UpdateExecutionRunCAS(ctx context.Context, run ExecutionRun, expectedVersion int64) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	run = run.Normalize()
	now := time.Now().UTC()
	run.UpdatedAt = now
	run.Version = expectedVersion + 1
	query := `UPDATE supervision_execution_runs SET
		kind=?, workflow=?, root_session_id=?, parent_session_id=?, parent_run_id=?,
		session_id=?, agent_id=?, attempt=?, status=?, owner_id=?,
		owner_lease_until=?, started_at=?, last_heartbeat_at=?,
		last_progress_at=CASE WHEN ? > progress_seq THEN ? ELSE last_progress_at END,
		progress_seq=MAX(progress_seq, ?), execution_deadline_at=?, progress_deadline_at=?,
		approval_deadline_at=?, cancel_requested_at=?, cancel_deadline_at=?,
		cancel_source=?, finished_at=?, max_attempts=?, fencing_token=?,
		result_ref=?, error_code=?, version=?, updated_at=?,
		turn_id=?, declared_budget=?, extension_count=?, extended_total=?,
		decision_window_until=?
		WHERE run_id=? AND version=?`
	result, err := db.ExecContext(ctx, query,
		run.Kind, run.Workflow, run.RootSessionID, run.ParentSessionID, run.ParentRunID,
		run.SessionID, run.AgentID, run.Attempt, run.Status, run.OwnerID,
		runTimeSQL(run.OwnerLeaseUntil), formatRunTime(run.StartedAt),
		formatRunTime(run.LastHeartbeatAt),
		run.ProgressSeq, formatRunTime(run.LastProgressAt), run.ProgressSeq,
		runTimeSQL(run.ExecutionDeadlineAt),
		runTimeSQL(run.ProgressDeadlineAt), runTimeSQL(run.ApprovalDeadlineAt),
		runTimeSQL(run.CancelRequestedAt), runTimeSQL(run.CancelDeadlineAt),
		run.CancelSource, runTimeSQL(run.FinishedAt), run.MaxAttempts,
		run.FencingToken, run.ResultRef, run.ErrorCode, run.Version,
		formatRunTime(run.UpdatedAt), run.TurnID, int64(run.DeclaredBudget),
		run.ExtensionCount, int64(run.ExtendedTotal),
		runTimeSQL(run.DecisionWindowUntil), run.RunID, expectedVersion)
	if err != nil {
		return false, fmt.Errorf("update execution run: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, ErrRunConflict
	}
	return true, nil
}

// GetExecutionRun loads one run.
func (s *SQLiteSupervisionStore) GetExecutionRun(ctx context.Context, runID string) (*ExecutionRun, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, ErrRunNotFound
	}
	query := `SELECT ` + executionRunColumns + ` FROM supervision_execution_runs WHERE run_id=?`
	run, err := scanExecutionRun(db.QueryRowContext(ctx, query, runID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRunNotFound
		}
		return nil, err
	}
	return &run, nil
}

// ListActiveExecutionRuns lists non-terminal runs, deadline order first.
func (s *SQLiteSupervisionStore) ListActiveExecutionRuns(ctx context.Context, limit int) ([]ExecutionRun, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	placeholders := make([]string, 0, len(runTerminalStatuses))
	args := make([]interface{}, 0, len(runTerminalStatuses))
	for status := range runTerminalStatuses {
		placeholders = append(placeholders, "?")
		args = append(args, status)
	}
	query := `SELECT ` + executionRunColumns + ` FROM supervision_execution_runs
		WHERE status NOT IN (` + strings.Join(placeholders, ",") + `)
		ORDER BY execution_deadline_at ASC, created_at ASC LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list active execution runs: %w", err)
	}
	defer rows.Close()
	var runs []ExecutionRun
	for rows.Next() {
		run, err := scanExecutionRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// ListExecutionRunsBySession lists runs for a session, newest first.
func (s *SQLiteSupervisionStore) ListExecutionRunsBySession(ctx context.Context, sessionID string, limit int) ([]ExecutionRun, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	query := `SELECT ` + executionRunColumns + ` FROM supervision_execution_runs
		WHERE session_id=? ORDER BY created_at DESC LIMIT ?`
	rows, err := db.QueryContext(ctx, query, strings.TrimSpace(sessionID), limit)
	if err != nil {
		return nil, fmt.Errorf("list execution runs by session: %w", err)
	}
	defer rows.Close()
	var runs []ExecutionRun
	for rows.Next() {
		run, err := scanExecutionRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// ListExecutionRunsInWindow lists runs across sessions, newest accounting
// instant first, optionally narrowed to one root scope. Rows outside the window
// are dropped in Go (see ExecutionRunWindowLister for why).
func (s *SQLiteSupervisionStore) ListExecutionRunsInWindow(ctx context.Context, filter ExecutionRunWindowFilter) ([]ExecutionRun, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = executionRunWindowDefaultLimit
	}
	query := `SELECT ` + executionRunColumns + ` FROM supervision_execution_runs`
	args := make([]interface{}, 0, 2)
	if root := strings.TrimSpace(filter.RootSessionID); root != "" {
		query += ` WHERE root_session_id=?`
		args = append(args, root)
	}
	query += ` ORDER BY COALESCE(finished_at, created_at) DESC LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list execution runs in window: %w", err)
	}
	defer rows.Close()
	window := RuntimeCancelMetricsOptions{Since: filter.Since, Until: filter.Until}
	var runs []ExecutionRun
	for rows.Next() {
		run, err := scanExecutionRun(rows)
		if err != nil {
			return nil, err
		}
		if !runInWindow(run, window) {
			continue
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// RecordExecutionProgress updates progress for an active run. Progress seq is
// monotonic: a caller-supplied seq below the stored one is ignored (out-of-order
// dedup, doc 5.4).
func (s *SQLiteSupervisionStore) RecordExecutionProgress(ctx context.Context, event RunProgressEvent, now time.Time) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	runID := strings.TrimSpace(event.RunID)
	if runID == "" {
		return false, fmt.Errorf("run_id is required")
	}
	// 水位是"本 turn 的最新读数"（§4.2）：只有携带预算的 tick 才覆写三列，
	// 普通进度 tick（空 level）保留既有水位，避免高频进度写把读数抹成空。
	budgetLevel := strings.TrimSpace(event.BudgetLevel)
	budgetLine := strings.TrimSpace(event.BudgetLine)
	budgetSet := ""
	budgetArgs := make([]interface{}, 0, 3)
	if budgetLevel != "" || budgetLine != "" {
		budgetSet = ", budget_level=?, budget_line=?, budget_ratio=?"
		budgetArgs = append(budgetArgs, budgetLevel, budgetLine, event.BudgetRatio)
	}
	if event.Seq > 0 {
		query := `UPDATE supervision_execution_runs SET
			last_progress_at=CASE WHEN ? > progress_seq THEN ? ELSE last_progress_at END,
			progress_seq=MAX(progress_seq, ?), updated_at=?` + budgetSet + `
			WHERE run_id=? AND status NOT IN (` + strings.Join(repeatQuestionMarks(len(runTerminalStatuses)), ",") + `)`
		args := make([]interface{}, 0, 5+len(runTerminalStatuses)+len(budgetArgs))
		args = append(args, event.Seq, formatRunTime(now), event.Seq, formatRunTime(now))
		args = append(args, budgetArgs...)
		args = append(args, runID)
		for status := range runTerminalStatuses {
			args = append(args, status)
		}
		result, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			return false, fmt.Errorf("record execution progress: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		return affected > 0, nil
	}
	query := `UPDATE supervision_execution_runs SET
		last_progress_at=?, progress_seq=progress_seq+1, updated_at=?` + budgetSet + `
		WHERE run_id=? AND status NOT IN (` + strings.Join(repeatQuestionMarks(len(runTerminalStatuses)), ",") + `)`
	args := make([]interface{}, 0, 3+len(runTerminalStatuses)+len(budgetArgs))
	args = append(args, formatRunTime(now), formatRunTime(now))
	args = append(args, budgetArgs...)
	args = append(args, runID)
	for status := range runTerminalStatuses {
		args = append(args, status)
	}
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("record execution progress: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// RequestExecutionCancel CAS-transitions an active run to cancel_requested.
func (s *SQLiteSupervisionStore) RequestExecutionCancel(ctx context.Context, runID, source string, grace time.Duration, now time.Time) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if grace <= 0 {
		grace = 15 * time.Second
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return false, fmt.Errorf("run_id is required")
	}
	cancelDeadline := now.Add(grace)
	query := `UPDATE supervision_execution_runs SET
		status=?, cancel_requested_at=?, cancel_deadline_at=?, cancel_source=?,
		updated_at=?, version=version+1
		WHERE run_id=? AND status IN (?,?,?,?,?)`
	result, err := db.ExecContext(ctx, query,
		RunStatusCancelRequested, formatRunTime(now), formatRunTime(cancelDeadline),
		strings.TrimSpace(source), formatRunTime(now), runID,
		RunStatusQueued, RunStatusRunning, RunStatusWaitingApproval, RunStatusWaitingInput, RunStatusCanceling)
	if err != nil {
		return false, fmt.Errorf("request execution cancel: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// MarkExecutionRunTerminal CAS-transitions an active run to a terminal status.
// Terminal->terminal writes are idempotent.
func (s *SQLiteSupervisionStore) MarkExecutionRunTerminal(ctx context.Context, runID, status, errorCode, resultRef string, now time.Time) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	runID = strings.TrimSpace(runID)
	status = strings.TrimSpace(status)
	if runID == "" || !RunStatusTerminal(status) {
		return false, fmt.Errorf("invalid terminal transition: run=%q status=%q", runID, status)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// Idempotent terminal->terminal: same status (or any terminal) already set.
	var existingStatus string
	err = db.QueryRowContext(ctx, `SELECT status FROM supervision_execution_runs WHERE run_id=?`, runID).Scan(&existingStatus)
	if err == nil && RunStatusTerminal(existingStatus) {
		return true, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	query := `UPDATE supervision_execution_runs SET
		status=?, finished_at=?, error_code=?, result_ref=?, updated_at=?,
		version=version+1
		WHERE run_id=? AND status NOT IN (` + strings.Join(repeatQuestionMarks(len(runTerminalStatuses)), ",") + `)`
	args := make([]interface{}, 0, 6+len(runTerminalStatuses))
	args = append(args, status, formatRunTime(now), strings.TrimSpace(errorCode), strings.TrimSpace(resultRef), formatRunTime(now), runID)
	for terminal := range runTerminalStatuses {
		args = append(args, terminal)
	}
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("mark execution run terminal: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, ErrRunConflict
	}
	return true, nil
}

// EnqueueCompletionOutbox inserts an outbox entry; false when the idempotency
// key already exists.
func (s *SQLiteSupervisionStore) EnqueueCompletionOutbox(ctx context.Context, entry CompletionOutboxEntry) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	return insertCompletionOutbox(ctx, db, entry)
}

// sqlExecer is the minimal surface shared by *sql.DB and *sql.Tx so the
// outbox insert can participate in the atomic completion transaction.
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertCompletionOutbox(ctx context.Context, exec sqlExecer, entry CompletionOutboxEntry) (bool, error) {
	entry.OutboxID = strings.TrimSpace(entry.OutboxID)
	entry.RunID = strings.TrimSpace(entry.RunID)
	entry.IdempotencyKey = strings.TrimSpace(entry.IdempotencyKey)
	if entry.OutboxID == "" || entry.RunID == "" || entry.IdempotencyKey == "" {
		return false, fmt.Errorf("outbox id, run id and idempotency key are required")
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	query := `INSERT INTO supervision_completion_outbox (
		outbox_id, run_id, session_id, parent_session_id, root_session_id, status,
		idempotency_key, payload_json, attempts, last_error, delivered_at,
		parent_mailbox_seq, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := exec.ExecContext(ctx, query,
		entry.OutboxID, entry.RunID, entry.SessionID, entry.ParentSessionID, entry.RootSessionID,
		entry.Status, entry.IdempotencyKey, entry.PayloadJSON, entry.Attempts, entry.LastError,
		runTimeSQL(entry.DeliveredAt), entry.ParentMailboxSeq, formatRunTime(entry.CreatedAt))
	if err != nil {
		if isSQLiteConstraint(err) {
			return false, nil
		}
		return false, fmt.Errorf("enqueue completion outbox: %w", err)
	}
	return true, nil
}

// CompleteRunWithIntent commits the terminal transition and the completion
// outbox intent in one transaction. A marshal failure therefore happens before
// any write, and a crash between the two writes cannot leave a terminal run
// without a delivery intent. When the run is already terminal, the durable
// winner is returned and is used for the outbox status so a late losing
// completion can never advertise a status that was not persisted.
func (s *SQLiteSupervisionStore) CompleteRunWithIntent(ctx context.Context, runID, status, errorCode, resultRef, payloadJSON string, now time.Time) (string, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return "", err
	}
	runID = strings.TrimSpace(runID)
	status = strings.TrimSpace(status)
	if runID == "" || !RunStatusTerminal(status) {
		return "", fmt.Errorf("invalid completion: run=%q status=%q", runID, status)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return "", fmt.Errorf("begin completion transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	run, err := scanExecutionRun(tx.QueryRowContext(ctx, `SELECT `+executionRunColumns+` FROM supervision_execution_runs WHERE run_id=?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrRunNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load run for completion: %w", err)
	}
	existingStatus := run.Status
	winner := status
	if RunStatusTerminal(existingStatus) {
		// Terminal->terminal is idempotent: the first durable status wins.
		winner = existingStatus
	} else {
		terminalArgs := make([]any, 0, len(runTerminalStatuses))
		for terminal := range runTerminalStatuses {
			terminalArgs = append(terminalArgs, terminal)
		}
		res, err := tx.ExecContext(ctx, `UPDATE supervision_execution_runs SET
			status=?, finished_at=?, error_code=?, result_ref=?, updated_at=?, version=version+1
			WHERE run_id=? AND status NOT IN (`+strings.Join(repeatQuestionMarks(len(runTerminalStatuses)), ",")+`)`,
			append([]any{status, formatRunTime(now), strings.TrimSpace(errorCode), strings.TrimSpace(resultRef), formatRunTime(now), runID}, terminalArgs...)...)
		if err != nil {
			return "", fmt.Errorf("mark run terminal in completion transaction: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return "", err
		}
		if affected == 0 {
			return "", ErrRunConflict
		}
		run.Version++
	}

	version := run.Version
	if version <= 0 {
		version = 1
	}
	entry := CompletionOutboxEntry{
		OutboxID:        "outbox_" + runID + "_" + winner,
		RunID:           runID,
		SessionID:       run.SessionID,
		ParentSessionID: run.ParentSessionID,
		RootSessionID:   run.RootSessionID,
		Status:          winner,
		IdempotencyKey:  fmt.Sprintf("subagent_completion:%s:%d", runID, version),
		PayloadJSON:     payloadJSON,
		CreatedAt:       now,
	}
	if _, err := insertCompletionOutbox(ctx, tx, entry); err != nil {
		return "", fmt.Errorf("enqueue completion intent in transaction: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit completion transaction: %w", err)
	}
	return winner, nil
}

// ListTerminalRunsMissingIntent finds historical terminal rows that were
// committed before terminal+intent became one transaction. The scan is bounded
// so a large legacy backlog cannot stall the supervisor loop.
func (s *SQLiteSupervisionStore) ListTerminalRunsMissingIntent(ctx context.Context, limit int) ([]ExecutionRun, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	terminalArgs := make([]any, 0, len(runTerminalStatuses))
	for terminal := range runTerminalStatuses {
		terminalArgs = append(terminalArgs, terminal)
	}
	query := `SELECT ` + executionRunColumns + ` FROM supervision_execution_runs
		WHERE status IN (` + strings.Join(repeatQuestionMarks(len(runTerminalStatuses)), ",") + `)
		  AND NOT EXISTS (
			SELECT 1 FROM supervision_completion_outbox
			WHERE run_id = supervision_execution_runs.run_id)
		ORDER BY finished_at ASC LIMIT ?`
	rows, err := db.QueryContext(ctx, query, append(terminalArgs, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list terminal runs missing completion intent: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ExecutionRun
	for rows.Next() {
		run, err := scanExecutionRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan terminal run missing completion intent: %w", err)
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate terminal runs missing completion intent: %w", err)
	}
	return out, nil
}

// RepairMissingCompletionIntent backfills one historical terminal row's
// delivery intent from its own durable status and version. The intent insert
// is idempotent and uses the same winner semantics as CompleteRunWithIntent.
func (s *SQLiteSupervisionStore) RepairMissingCompletionIntent(ctx context.Context, runID string, now time.Time) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return false, fmt.Errorf("begin completion intent repair: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	run, err := scanExecutionRun(tx.QueryRowContext(ctx, `SELECT `+executionRunColumns+` FROM supervision_execution_runs WHERE run_id=?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load run for completion intent repair: %w", err)
	}
	if !RunStatusTerminal(run.Status) {
		return false, nil
	}
	var existingOutboxID string
	err = tx.QueryRowContext(ctx, `SELECT outbox_id FROM supervision_completion_outbox WHERE run_id=? LIMIT 1`, runID).Scan(&existingOutboxID)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check completion intent: %w", err)
	}
	version := run.Version
	if version <= 0 {
		version = 1
	}
	entry := CompletionOutboxEntry{
		OutboxID:        "outbox_" + runID + "_" + run.Status,
		RunID:           runID,
		SessionID:       run.SessionID,
		ParentSessionID: run.ParentSessionID,
		RootSessionID:   run.RootSessionID,
		Status:          run.Status,
		IdempotencyKey:  fmt.Sprintf("subagent_completion:%s:%d", runID, version),
		PayloadJSON:     "{}",
		CreatedAt:       now,
	}
	if _, err := insertCompletionOutbox(ctx, tx, entry); err != nil {
		return false, fmt.Errorf("repair completion intent in transaction: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit completion intent repair: %w", err)
	}
	return true, nil
}

// ListUndeliveredOutbox lists not-yet-delivered outbox entries, oldest first.
func (s *SQLiteSupervisionStore) ListUndeliveredOutbox(ctx context.Context, limit int) ([]CompletionOutboxEntry, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := db.QueryContext(ctx, `SELECT
		outbox_id, run_id, session_id, parent_session_id, root_session_id, status,
		idempotency_key, payload_json, attempts, last_error, delivered_at,
		parent_mailbox_seq, created_at
		FROM supervision_completion_outbox
		WHERE delivered_at IS NULL
		ORDER BY created_at ASC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list undelivered outbox: %w", err)
	}
	defer rows.Close()
	var entries []CompletionOutboxEntry
	for rows.Next() {
		var entry CompletionOutboxEntry
		var deliveredAt sql.NullString
		var createdAt string
		if err := rows.Scan(&entry.OutboxID, &entry.RunID, &entry.SessionID, &entry.ParentSessionID,
			&entry.RootSessionID, &entry.Status, &entry.IdempotencyKey, &entry.PayloadJSON,
			&entry.Attempts, &entry.LastError, &deliveredAt, &entry.ParentMailboxSeq, &createdAt); err != nil {
			return nil, err
		}
		entry.DeliveredAt = parseRunTimePtr(deliveredAt.String)
		entry.CreatedAt = parseRunTime(createdAt)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// ListDeliveredOutboxSince lists delivered completion-outbox entries, newest
// delivery first, dropping deliveries older than since (in Go, for the same
// RFC3339Nano ordering reason as ListExecutionRunsInWindow). It backs §7.3
// metric 3 (成功完成 → 父 Agent 汇报的延迟).
func (s *SQLiteSupervisionStore) ListDeliveredOutboxSince(ctx context.Context, since time.Time, limit int) ([]CompletionOutboxEntry, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = executionRunWindowDefaultLimit
	}
	rows, err := db.QueryContext(ctx, `SELECT
		outbox_id, run_id, session_id, parent_session_id, root_session_id, status,
		idempotency_key, payload_json, attempts, last_error, delivered_at,
		parent_mailbox_seq, created_at
		FROM supervision_completion_outbox
		WHERE delivered_at IS NOT NULL
		ORDER BY delivered_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list delivered outbox: %w", err)
	}
	defer rows.Close()
	cutoff := time.Time{}
	if !since.IsZero() {
		cutoff = since.UTC()
	}
	var entries []CompletionOutboxEntry
	for rows.Next() {
		var entry CompletionOutboxEntry
		var deliveredAt sql.NullString
		var createdAt string
		if err := rows.Scan(&entry.OutboxID, &entry.RunID, &entry.SessionID, &entry.ParentSessionID,
			&entry.RootSessionID, &entry.Status, &entry.IdempotencyKey, &entry.PayloadJSON,
			&entry.Attempts, &entry.LastError, &deliveredAt, &entry.ParentMailboxSeq, &createdAt); err != nil {
			return nil, err
		}
		entry.DeliveredAt = parseRunTimePtr(deliveredAt.String)
		entry.CreatedAt = parseRunTime(createdAt)
		if entry.DeliveredAt == nil || entry.DeliveredAt.IsZero() {
			continue
		}
		if !cutoff.IsZero() && entry.DeliveredAt.UTC().Before(cutoff) {
			continue
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

var _ DeliveredOutboxLister = (*SQLiteSupervisionStore)(nil)

// MarkOutboxDelivered records the parent mailbox sequence.
func (s *SQLiteSupervisionStore) MarkOutboxDelivered(ctx context.Context, outboxID string, parentMailboxSeq int64, now time.Time) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	result, err := db.ExecContext(ctx, `UPDATE supervision_completion_outbox
		SET delivered_at=?, parent_mailbox_seq=?, last_error=''
		WHERE outbox_id=? AND delivered_at IS NULL`, formatRunTime(now), parentMailboxSeq, strings.TrimSpace(outboxID))
	if err != nil {
		return false, fmt.Errorf("mark outbox delivered: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// MarkOutboxFailed records a delivery failure and increments attempts.
func (s *SQLiteSupervisionStore) MarkOutboxFailed(ctx context.Context, outboxID, errText string, now time.Time) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	result, err := db.ExecContext(ctx, `UPDATE supervision_completion_outbox
		SET attempts=attempts+1, last_error=?
		WHERE outbox_id=? AND delivered_at IS NULL`, strings.TrimSpace(errText), strings.TrimSpace(outboxID))
	if err != nil {
		return false, fmt.Errorf("mark outbox failed: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// PruneExecutionRuns removes one bounded batch of retention-expired terminal
// runs (plan C4-2 / design §6.12). Every eligibility rule is enforced inside
// the DELETE rather than by a read-then-delete, so a row that becomes
// ineligible between the two steps (a wake lands, a decision window opens, the
// turn gains a live obligation) survives:
//
//   - resolved: terminal status and outside the retention window, measured from
//     turn finalization (§6.12: "turn 终局 + N 天") — a row is only old enough
//     once every sibling of its turn is past the cutoff too;
//   - no artifact reference: result_ref is empty (a row whose payload can only
//     be fetched through the ledger is never dropped);
//   - no pending resume: no undelivered wake for the obligation and no
//     undelivered completion-outbox entry.
//
// "Must not affect" rows are protected by the same statement: rows inside a
// decision window are excluded, rows of a turn that still has a live
// obligation are excluded, and orphan_suspected rows are non-terminal so the
// status filter already excludes them.
func (s *SQLiteSupervisionStore) PruneExecutionRuns(ctx context.Context, policy ExecutionRunPrunePolicy) (int64, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return 0, err
	}
	now := policy.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	retention := policy.Retention
	if retention <= 0 {
		retention = DefaultExecutionRunRetention
	}
	limit := policy.Limit
	if limit <= 0 {
		limit = DefaultExecutionRunPruneLimit
	}
	if limit > MaxExecutionRunPruneLimit {
		limit = MaxExecutionRunPruneLimit
	}

	terminal := strings.Join(repeatQuestionMarks(len(runTerminalStatuses)), ",")
	args := make([]interface{}, 0, 2*len(runTerminalStatuses)+4)
	for status := range runTerminalStatuses {
		args = append(args, status)
	}
	cutoff := formatRunTime(now.Add(-retention))
	args = append(args, cutoff)
	args = append(args, formatRunTime(now))
	for status := range runTerminalStatuses {
		args = append(args, status)
	}
	args = append(args, cutoff)
	args = append(args, limit)

	query := `DELETE FROM supervision_execution_runs WHERE rowid IN (
		SELECT candidate.rowid FROM supervision_execution_runs candidate
		WHERE candidate.status IN (` + terminal + `)
		  AND candidate.finished_at IS NOT NULL
		  AND candidate.finished_at != ''
		  AND candidate.finished_at <= ?
		  AND candidate.result_ref = ''
		  AND (candidate.decision_window_until IS NULL
		       OR candidate.decision_window_until = ''
		       OR candidate.decision_window_until <= ?)
		  AND NOT EXISTS (
			SELECT 1 FROM supervision_completion_outbox outbox
			WHERE outbox.run_id = candidate.run_id AND outbox.delivered_at IS NULL)
		  AND (candidate.turn_id = '' OR NOT EXISTS (
			SELECT 1 FROM supervision_execution_runs peer
			WHERE peer.turn_id = candidate.turn_id
			  AND (peer.status NOT IN (` + terminal + `)
			       OR peer.finished_at IS NULL
			       OR peer.finished_at = ''
			       OR peer.finished_at > ?)))
		ORDER BY candidate.finished_at ASC
		LIMIT ?)`
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("prune execution runs: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("prune execution runs: %w", err)
	}
	return removed, nil
}

// TakeoverExecutionRun transfers ownership of a live run to newOwnerID. It is
// the durable half of the audited `takeover` action (§6.11): a mutation
// requires OwnerID == the acting session with a valid lease, and this call is
// the explicit override that moves that ownership. The fencing token is
// incremented so a write the previous owner still has in flight is rejected by
// its own CAS (EC-B9), and the predicate compares the token the caller
// observed, so two concurrent takeovers cannot both win.
func (s *SQLiteSupervisionStore) TakeoverExecutionRun(ctx context.Context, runID, newOwnerID string, expectedFencingToken int64, lease time.Duration, now time.Time) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	runID = strings.TrimSpace(runID)
	newOwnerID = strings.TrimSpace(newOwnerID)
	if runID == "" || newOwnerID == "" {
		return false, fmt.Errorf("takeover execution run: run_id and new owner are required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var leaseUntil interface{}
	if lease > 0 {
		leaseUntil = formatRunTime(now.Add(lease))
	}
	terminal := strings.Join(repeatQuestionMarks(len(runTerminalStatuses)), ",")
	args := []interface{}{newOwnerID, leaseUntil, formatRunTime(now), runID, expectedFencingToken}
	for status := range runTerminalStatuses {
		args = append(args, status)
	}
	result, err := db.ExecContext(ctx, `UPDATE supervision_execution_runs
		SET owner_id = ?, owner_lease_until = ?,
		    fencing_token = fencing_token + 1, version = version + 1, updated_at = ?
		WHERE run_id = ? AND fencing_token = ?
		  AND status NOT IN (`+terminal+`)`, args...)
	if err != nil {
		return false, fmt.Errorf("takeover execution run: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanExecutionRun(row rowScanner) (ExecutionRun, error) {
	var run ExecutionRun
	var ownerLeaseUntil, executionDeadlineAt, progressDeadlineAt, approvalDeadlineAt sql.NullString
	var cancelRequestedAt, cancelDeadlineAt, finishedAt sql.NullString
	var decisionWindowUntil sql.NullString
	var startedAt, lastHeartbeatAt, lastProgressAt, createdAt, updatedAt string
	var declaredBudget, extendedTotal int64
	err := row.Scan(&run.RunID, &run.Kind, &run.Workflow, &run.RootSessionID, &run.ParentSessionID,
		&run.ParentRunID, &run.SessionID, &run.AgentID, &run.Attempt, &run.Status, &run.OwnerID,
		&ownerLeaseUntil, &startedAt, &lastHeartbeatAt, &lastProgressAt,
		&run.ProgressSeq, &executionDeadlineAt, &progressDeadlineAt,
		&approvalDeadlineAt, &cancelRequestedAt, &cancelDeadlineAt,
		&run.CancelSource, &finishedAt, &run.MaxAttempts, &run.FencingToken, &run.ResultRef,
		&run.ErrorCode, &run.Version, &createdAt, &updatedAt,
		&run.TurnID, &declaredBudget, &run.ExtensionCount, &extendedTotal,
		&decisionWindowUntil,
		&run.BudgetLevel, &run.BudgetLine, &run.BudgetRatio)
	if err != nil {
		return ExecutionRun{}, err
	}
	run.OwnerLeaseUntil = parseRunTimePtr(ownerLeaseUntil.String)
	run.StartedAt = parseRunTime(startedAt)
	run.LastHeartbeatAt = parseRunTime(lastHeartbeatAt)
	run.LastProgressAt = parseRunTime(lastProgressAt)
	run.ExecutionDeadlineAt = parseRunTimePtr(executionDeadlineAt.String)
	run.ProgressDeadlineAt = parseRunTimePtr(progressDeadlineAt.String)
	run.ApprovalDeadlineAt = parseRunTimePtr(approvalDeadlineAt.String)
	run.CancelRequestedAt = parseRunTimePtr(cancelRequestedAt.String)
	run.CancelDeadlineAt = parseRunTimePtr(cancelDeadlineAt.String)
	run.FinishedAt = parseRunTimePtr(finishedAt.String)
	run.DecisionWindowUntil = parseRunTimePtr(decisionWindowUntil.String)
	run.DeclaredBudget = time.Duration(declaredBudget)
	run.ExtendedTotal = time.Duration(extendedTotal)
	run.CreatedAt = parseRunTime(createdAt)
	run.UpdatedAt = parseRunTime(updatedAt)
	return run, nil
}

func repeatQuestionMarks(n int) []string {
	marks := make([]string, n)
	for i := range marks {
		marks[i] = "?"
	}
	return marks
}

// isSQLiteConstraint reports whether the error is a SQLite UNIQUE/PRIMARY KEY
// constraint violation.
func isSQLiteConstraint(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "unique constraint") ||
		strings.Contains(text, "constraint failed") ||
		strings.Contains(text, "primary key")
}

// MarshalOutboxPayloadJSON serializes an arbitrary completion payload.
func MarshalOutboxPayloadJSON(payload interface{}) (string, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
