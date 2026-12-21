package subagentbatch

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
	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
	"github.com/wwsheng009/ai-agent-runtime/internal/outputdrain"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
)

// sqliteBatchStore persists the subagent batch control plane in SQLite.
type sqliteBatchStore struct {
	cfg               StoreConfig
	path              string
	dsn               string
	openOnce          sync.Once
	openMu            sync.RWMutex
	openErr           error
	closed            bool
	db                *sql.DB
	ownsDB            bool
	childReportOutbox bool
}

var _ BatchStore = (*sqliteBatchStore)(nil)
var _ TaskCancellationStore = (*sqliteBatchStore)(nil)

var batchMigrations = []migrate.Migration{
	{
		Version: 1,
		Name:    "subagent_batches_and_tasks",
		UpSQL: `
CREATE TABLE IF NOT EXISTS subagent_batches (
	batch_id           TEXT PRIMARY KEY,
	root_scope_id      TEXT NOT NULL DEFAULT '',
	parent_session_id  TEXT NOT NULL DEFAULT '',
	parent_turn_id     TEXT NOT NULL DEFAULT '',
	parent_tool_call_id TEXT NOT NULL DEFAULT '',
	trace_id           TEXT NOT NULL DEFAULT '',
	execution_mode     TEXT NOT NULL DEFAULT 'wait',
	status             TEXT NOT NULL DEFAULT 'queued',
	idempotency_key    TEXT NOT NULL DEFAULT '',
	task_count         INTEGER NOT NULL DEFAULT 0,
	queued_count       INTEGER NOT NULL DEFAULT 0,
	running_count      INTEGER NOT NULL DEFAULT 0,
	completed_count    INTEGER NOT NULL DEFAULT 0,
	failed_count       INTEGER NOT NULL DEFAULT 0,
	canceled_count     INTEGER NOT NULL DEFAULT 0,
	timed_out_count    INTEGER NOT NULL DEFAULT 0,
	created_at         TEXT NOT NULL,
	started_at         TEXT NULL,
	updated_at         TEXT NOT NULL,
	finished_at        TEXT NULL,
	batch_deadline     TEXT NULL,
	cancel_requested_at TEXT NULL,
	cancel_reason      TEXT NOT NULL DEFAULT '',
	owner_id           TEXT NOT NULL DEFAULT '',
	fencing_token      TEXT NOT NULL DEFAULT '',
	heartbeat_at       TEXT NULL,
	result_summary     TEXT NULL,
	error_class        TEXT NOT NULL DEFAULT '',
	error_detail       TEXT NOT NULL DEFAULT '',
	version            INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_subagent_batches_parent ON subagent_batches(parent_session_id, created_at);
CREATE INDEX IF NOT EXISTS idx_subagent_batches_status ON subagent_batches(status);
CREATE INDEX IF NOT EXISTS idx_subagent_batches_idem ON subagent_batches(idempotency_key, parent_session_id);

CREATE TABLE IF NOT EXISTS subagent_tasks (
	task_id          TEXT NOT NULL,
	batch_id         TEXT NOT NULL,
	parent_task_id   TEXT NOT NULL DEFAULT '',
	dependency_ids   TEXT NOT NULL DEFAULT '[]',
	child_session_id TEXT NOT NULL DEFAULT '',
	role             TEXT NOT NULL DEFAULT '',
	difficulty       TEXT NOT NULL DEFAULT '',
	read_only        INTEGER NOT NULL DEFAULT 0,
	status           TEXT NOT NULL DEFAULT 'pending',
	order_index      INTEGER NOT NULL DEFAULT 0,
	attempt          INTEGER NOT NULL DEFAULT 0,
	task_deadline    TEXT NULL,
	started_at       TEXT NULL,
	updated_at       TEXT NOT NULL,
	finished_at      TEXT NULL,
	last_progress_at TEXT NULL,
	spec_json        TEXT NOT NULL DEFAULT '{}',
	result_json      TEXT NULL,
	artifact_ref     TEXT NOT NULL DEFAULT '',
	error_class      TEXT NOT NULL DEFAULT '',
	error_code       TEXT NOT NULL DEFAULT '',
	version          INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (batch_id, task_id)
);
CREATE INDEX IF NOT EXISTS idx_subagent_tasks_status ON subagent_tasks(batch_id, status);
CREATE INDEX IF NOT EXISTS idx_subagent_tasks_session ON subagent_tasks(child_session_id);
`,
	},
	{
		Version: 2,
		Name:    "subagent_tasks_task_type_subject",
		// 旧库补列：v1 的 CREATE TABLE IF NOT EXISTS 不会改写既有表，缺列的
		// 旧库只能靠 ALTER 补齐；migrate.Apply 以 schema_migrations 记账，
		// 新库（v1→v2）与旧库都恰好执行一次。列定义对齐 task_type 契约：
		// TEXT NOT NULL DEFAULT ''，迁移后的历史行读出空串。
		UpSQL: `
ALTER TABLE subagent_tasks ADD COLUMN task_type TEXT NOT NULL DEFAULT '';
ALTER TABLE subagent_tasks ADD COLUMN task_subject TEXT NOT NULL DEFAULT '';
`,
	},
	{
		Version: 3,
		Name:    "turn_suspensions",
		// §6.12 挂起态账本：只有 durable store 才允许写入（I9），但表结构对所有
		// store 一致，探测失败的宿主根本不会走到这里。主键 (session_id, turn_id)
		// 让同一 turn 的重复 park 幂等覆盖，不产生第二行。
		UpSQL: `
CREATE TABLE IF NOT EXISTS turn_suspensions (
	session_id            TEXT NOT NULL,
	turn_id               TEXT NOT NULL,
	root_scope_id         TEXT NOT NULL DEFAULT '',
	obligation_ids_json   TEXT NOT NULL DEFAULT '[]',
	parked_at             TEXT NOT NULL,
	decision_window_until TEXT NULL,
	resume_queue_json     TEXT NOT NULL DEFAULT '[]',
	updated_at            TEXT NOT NULL,
	PRIMARY KEY (session_id, turn_id)
);
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_root_scope ON turn_suspensions(root_scope_id);
`,
	},
	{
		Version: 4,
		Name:    "turn_suspension_episode_and_policies",
		// Parent episode identity separates one logical parked episode from a
		// later user follow-up. Policy values are persisted explicitly for
		// detached/explicit obligations; required stays the implicit default so
		// old rows and existing dispatch paths keep their exact semantics.
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN episode_id TEXT NOT NULL DEFAULT '';
ALTER TABLE turn_suspensions ADD COLUMN obligation_policies_json TEXT NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_episode
	ON turn_suspensions(session_id, episode_id);
		`,
	},
	{
		Version: 5,
		Name:    "turn_suspension_results_consumed",
		// New park epochs start unconsumed; legacy rows keep the pre-gate
		// behavior by being marked consumed during the migration. Without the
		// legacy backfill an old settled record could stay parked forever after
		// an upgrade, because the parent never had a chance to set the new flag.
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN results_consumed INTEGER NOT NULL DEFAULT 0;
UPDATE turn_suspensions SET results_consumed = 1;
`,
	},
	{
		Version: 6,
		Name:    "turn_suspension_settlement_retry_epoch",
		// Epoch isolates one settlement notification from a later
		// settlement of the same park episode or a bounded unconsumed-result
		// retry. Attempt caps the automatic re-wake budget.
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN settlement_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN results_retry_count INTEGER NOT NULL DEFAULT 0;
`,
	},
	{
		Version: 7,
		Name:    "turn_suspension_version",
		// Optimistic concurrency token for cross-process park/merge writes.
		// The in-process mutation lock still serializes normal host activity;
		// this column lets a stale writer fail closed instead of overwriting a
		// newer obligation set.
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
`,
	},
	{
		Version: 8,
		Name:    "parked_turn_state_machine",
		// S8 target state: one row per parked turn. The legacy suspension and
		// supervision wake/claim tables stay authoritative during the migration;
		// this projection is dual-written first, compared under shadow reads,
		// and only then promoted.
		UpSQL: `
CREATE TABLE IF NOT EXISTS parked_turn_states (
	session_id        TEXT NOT NULL,
	turn_id           TEXT NOT NULL,
	episode_id        TEXT NOT NULL DEFAULT '',
	root_scope_id     TEXT NOT NULL DEFAULT '',
	settlement_epoch  INTEGER NOT NULL DEFAULT 0,
	state             TEXT NOT NULL,
	attempt           INTEGER NOT NULL DEFAULT 0,
	next_attempt_at   TEXT NULL,
	claimed_by        TEXT NOT NULL DEFAULT '',
	claimed_at        TEXT NULL,
	submitted_at      TEXT NULL,
	consumed_at       TEXT NULL,
	updated_at        TEXT NOT NULL,
	PRIMARY KEY (session_id, turn_id)
);
CREATE INDEX IF NOT EXISTS idx_parked_turn_states_due
	ON parked_turn_states(state, next_attempt_at);
INSERT OR IGNORE INTO parked_turn_states (
	session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	state, attempt, updated_at
)
SELECT session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	CASE WHEN results_consumed = 1 THEN 'consumed' ELSE 'parked' END,
	results_retry_count, updated_at
FROM turn_suspensions;
`,
	},
	{
		Version: 9,
		Name:    "turn_suspension_single_row_state",
		// The parked-turn state machine moves onto the suspension row itself:
		// parked_turn_states was a projection with the same primary key. After
		// this migration the suspension row is the only authority.
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN state TEXT NOT NULL DEFAULT 'parked';
ALTER TABLE turn_suspensions ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN next_attempt_at TEXT NULL;
ALTER TABLE turn_suspensions ADD COLUMN claimed_by TEXT NOT NULL DEFAULT '';
ALTER TABLE turn_suspensions ADD COLUMN claimed_at TEXT NULL;
ALTER TABLE turn_suspensions ADD COLUMN submitted_at TEXT NULL;
ALTER TABLE turn_suspensions ADD COLUMN consumed_at TEXT NULL;
UPDATE turn_suspensions SET
	state = COALESCE((SELECT p.state FROM parked_turn_states p
		WHERE p.session_id = turn_suspensions.session_id AND p.turn_id = turn_suspensions.turn_id), 'parked'),
	attempt = COALESCE((SELECT p.attempt FROM parked_turn_states p
		WHERE p.session_id = turn_suspensions.session_id AND p.turn_id = turn_suspensions.turn_id), results_retry_count),
	next_attempt_at = (SELECT p.next_attempt_at FROM parked_turn_states p
		WHERE p.session_id = turn_suspensions.session_id AND p.turn_id = turn_suspensions.turn_id),
	claimed_by = COALESCE((SELECT p.claimed_by FROM parked_turn_states p
		WHERE p.session_id = turn_suspensions.session_id AND p.turn_id = turn_suspensions.turn_id), ''),
	claimed_at = (SELECT p.claimed_at FROM parked_turn_states p
		WHERE p.session_id = turn_suspensions.session_id AND p.turn_id = turn_suspensions.turn_id),
	submitted_at = (SELECT p.submitted_at FROM parked_turn_states p
		WHERE p.session_id = turn_suspensions.session_id AND p.turn_id = turn_suspensions.turn_id),
	consumed_at = (SELECT p.consumed_at FROM parked_turn_states p
		WHERE p.session_id = turn_suspensions.session_id AND p.turn_id = turn_suspensions.turn_id);
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_due
	ON turn_suspensions(state, next_attempt_at);
`,
	},
	{
		Version: 10,
		Name:    "drop_parked_turn_states_projection",
		UpSQL: `
DROP TABLE IF EXISTS parked_turn_states;
`,
	},
	{
		Version: 11,
		Name:    "turn_suspension_partial_report_watermark",
		// Partial-completion reports need a durable watermark so the same
		// terminal delta is never delivered twice and an edge-lost report can be
		// repaired by the periodic sweep.
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN report_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN last_report_at TEXT NULL;
ALTER TABLE turn_suspensions ADD COLUMN reported_obligation_ids_json TEXT NOT NULL DEFAULT '[]';
`,
	},
	{
		Version: 12,
		Name:    "turn_suspension_documented_status_lease_columns",
		// The documented turn-state model adds an explicit status/lease surface
		// beside the v9 state machine. This migration only adds and backfills
		// the columns; existing readers and writers keep using the v9 columns
		// until the store/service switch lands.
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN status TEXT NOT NULL DEFAULT 'parked';
ALTER TABLE turn_suspensions ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN lease_owner TEXT NOT NULL DEFAULT '';
ALTER TABLE turn_suspensions ADD COLUMN lease_until TEXT NULL;
ALTER TABLE turn_suspensions ADD COLUMN resumed_at TEXT NULL;
ALTER TABLE turn_suspensions ADD COLUMN completed_at TEXT NULL;
UPDATE turn_suspensions SET
	status = CASE lower(trim(state))
		WHEN 'submitted' THEN 'running'
		WHEN 'settled' THEN 'done'
		WHEN 'consumed' THEN 'parked'
		ELSE 'parked'
	END,
	epoch = COALESCE(settlement_epoch, 0),
	lease_owner = COALESCE(claimed_by, ''),
	lease_until = CASE
		WHEN lower(trim(state)) = 'claimed'
			AND claimed_at IS NOT NULL
			AND trim(claimed_at) <> ''
		THEN strftime('%Y-%m-%dT%H:%M:%fZ', claimed_at, '+5 minutes')
		ELSE NULL
	END;
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_status_lease
	ON turn_suspensions(status, lease_until);
`,
	},
	{
		Version: 13,
		Name:    "turn_suspension_drop_legacy_columns",
		// The documented status/lease model is the sole authority after v12.
		// Rebuild the table so the pre-documentation state-machine columns and
		// the pre-v12 queue/retry columns stop existing physically as well.
		UpSQL: `
CREATE TABLE turn_suspensions_v13 (
	session_id                    TEXT NOT NULL,
	turn_id                       TEXT NOT NULL,
	root_scope_id                 TEXT NOT NULL DEFAULT '',
	obligation_ids_json           TEXT NOT NULL DEFAULT '[]',
	parked_at                     TEXT NOT NULL,
	decision_window_until         TEXT NULL,
	updated_at                    TEXT NOT NULL,
	episode_id                    TEXT NOT NULL DEFAULT '',
	obligation_policies_json      TEXT NOT NULL DEFAULT '{}',
	results_consumed              INTEGER NOT NULL DEFAULT 0,
	report_seq                    INTEGER NOT NULL DEFAULT 0,
	last_report_at                TEXT NULL,
	reported_obligation_ids_json  TEXT NOT NULL DEFAULT '[]',
	status                        TEXT NOT NULL DEFAULT 'parked',
	epoch                         INTEGER NOT NULL DEFAULT 0,
	lease_owner                   TEXT NOT NULL DEFAULT '',
	lease_until                   TEXT NULL,
	attempt                       INTEGER NOT NULL DEFAULT 0,
	next_attempt_at               TEXT NULL,
	resumed_at                    TEXT NULL,
	completed_at                  TEXT NULL,
	version                       INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (session_id, turn_id)
);
INSERT INTO turn_suspensions_v13 (
	session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, updated_at, episode_id, obligation_policies_json,
	results_consumed, report_seq, last_report_at, reported_obligation_ids_json,
	status, epoch, lease_owner, lease_until, attempt, next_attempt_at,
	resumed_at, completed_at, version
)
SELECT
	session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, updated_at, episode_id, obligation_policies_json,
	results_consumed, report_seq, last_report_at, reported_obligation_ids_json,
	status, epoch, lease_owner, lease_until, attempt, next_attempt_at,
	resumed_at, completed_at, version
FROM turn_suspensions;
DROP TABLE turn_suspensions;
ALTER TABLE turn_suspensions_v13 RENAME TO turn_suspensions;
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_root_scope
	ON turn_suspensions(root_scope_id);
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_episode
	ON turn_suspensions(session_id, episode_id);
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_status_lease
	ON turn_suspensions(status, lease_until);
CREATE INDEX IF NOT EXISTS idx_turn_suspensions_status_attempt
	ON turn_suspensions(status, next_attempt_at);
`,
	},
	{
		Version: 14,
		Name:    "subagent_batch_parent_episode",
		// U2 lifecycle unification: a batch execution must carry the parent
		// episode so a resumed parent can tell whether its obligation belongs to
		// the current or a previous episode. This is a plain column addition; no
		// terminal state or derived field is duplicated.
		UpSQL: `
ALTER TABLE subagent_batches ADD COLUMN parent_episode_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_subagent_batches_episode
	ON subagent_batches(parent_session_id, parent_episode_id);
`,
	},
	{
		Version: 15,
		Name:    "turn_resume_durable_receipts",
		UpSQL: `
CREATE TABLE turn_resume_delivery_receipts (
	session_id TEXT NOT NULL,
	turn_id TEXT NOT NULL,
	episode_id TEXT NOT NULL,
	parked_at TEXT NOT NULL,
	epoch INTEGER NOT NULL,
	accepted_at TEXT NOT NULL,
	PRIMARY KEY (session_id, turn_id, episode_id, parked_at, epoch)
);
CREATE TABLE turn_resume_legacy_repair_receipts (
	session_id TEXT NOT NULL,
	turn_id TEXT NOT NULL,
	episode_id TEXT NOT NULL,
	parked_at TEXT NOT NULL,
	observed_epoch INTEGER NOT NULL,
	observed_version INTEGER NOT NULL,
	repaired_at TEXT NOT NULL,
	PRIMARY KEY (session_id, turn_id, episode_id, parked_at)
);
`,
	},
	{
		Version: 16,
		Name:    "subagent_task_cancellation_requests",
		UpSQL: `
CREATE TABLE subagent_task_cancellation_requests (
	batch_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	requested_at TEXT NOT NULL,
	PRIMARY KEY (batch_id, task_id)
);
CREATE INDEX idx_subagent_task_cancel_requests_batch
	ON subagent_task_cancellation_requests(batch_id, requested_at);
`,
	},
	{
		Version: 17,
		Name:    "turn_attention_receipts",
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN attention_generation INTEGER NOT NULL DEFAULT 0;
CREATE TABLE turn_attention_receipts (
	session_id TEXT NOT NULL,
	turn_id TEXT NOT NULL,
	episode_id TEXT NOT NULL,
	parked_at TEXT NOT NULL,
	generation INTEGER NOT NULL,
	attention_key TEXT NOT NULL,
	accepted_at TEXT NOT NULL,
	PRIMARY KEY (session_id, turn_id, episode_id, parked_at, generation, attention_key)
);
`,
	},
	{
		Version: 18,
		Name:    "turn_sweep_fairness",
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN sweep_seq INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_turn_suspensions_sweep_seq ON turn_suspensions(sweep_seq);
CREATE INDEX idx_turn_suspensions_sweep_work
	ON turn_suspensions(status, sweep_seq, session_id, turn_id);
`,
	},
	{
		Version: 19,
		Name:    "turn_wake_admission",
		UpSQL: `
ALTER TABLE turn_suspensions ADD COLUMN wake_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN wake_failures INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN wake_reason TEXT NOT NULL DEFAULT '';
`,
	},
	{
		Version: 20,
		Name:    "subagent_child_report_outbox",
		UpSQL: `
CREATE TABLE IF NOT EXISTS subagent_child_report_outbox (
	report_id       TEXT PRIMARY KEY,
	batch_id        TEXT NOT NULL,
	task_id         TEXT NOT NULL,
	task_version    INTEGER NOT NULL,
	payload_json    TEXT NOT NULL,
	published_at    TEXT NULL,
	attempts        INTEGER NOT NULL DEFAULT 0,
	next_attempt_at TEXT NULL,
	last_error      TEXT NOT NULL DEFAULT '',
	created_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_subagent_child_report_outbox_due
	ON subagent_child_report_outbox(published_at, next_attempt_at, created_at);
			`,
	},
	{
		// v21：父 turn 的 suspension、resume receipt、attention receipt
		// 和 parked projection 已无生产 reader/writer。历史版本仍按原样
		// 迁移以保持版本连续性，最终在这里物理删除。
		Version: 21,
		Name:    "drop_legacy_turn_coordination_tables",
		UpSQL: `
DROP TABLE IF EXISTS turn_attention_receipts;
DROP TABLE IF EXISTS turn_resume_legacy_repair_receipts;
DROP TABLE IF EXISTS turn_resume_delivery_receipts;
DROP TABLE IF EXISTS parked_turn_states;
DROP TABLE IF EXISTS turn_suspensions;
`,
	},
	{
		Version: 22,
		Name:    "child_report_outbox_parent_scope",
		UpSQL: `
ALTER TABLE subagent_child_report_outbox
	ADD COLUMN parent_session_id TEXT NOT NULL DEFAULT '';
UPDATE subagent_child_report_outbox
SET parent_session_id = COALESCE(json_extract(payload_json, '$.parent_session_id'), '')
WHERE parent_session_id = '';
CREATE INDEX IF NOT EXISTS idx_subagent_child_report_outbox_parent
	ON subagent_child_report_outbox(parent_session_id, published_at, created_at);
`,
	},
	{
		Version: 23,
		Name:    "child_report_outbox_purge_fences",
		UpSQL: `
CREATE TABLE IF NOT EXISTS subagent_child_report_purge_fences (
	parent_session_id TEXT PRIMARY KEY,
	state             TEXT NOT NULL,
	token             TEXT NOT NULL,
	updated_at        TEXT NOT NULL
);
`,
	},
}

// NewSQLiteBatchStore creates a SQLite-backed batch store.
func NewSQLiteBatchStore(cfg *StoreConfig) (BatchStore, error) {
	cfgCopy := StoreConfig{}
	if cfg != nil {
		cfgCopy = *cfg
	}
	dsn, path, err := resolveBatchDSN(&cfgCopy)
	if err != nil {
		return nil, err
	}
	store := &sqliteBatchStore{
		cfg:               cfgCopy,
		path:              path,
		dsn:               dsn,
		childReportOutbox: true,
	}
	if path == "" || batchMemoryDSN(dsn) {
		if err := store.ensure(); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Path returns the on-disk path when configured.
func (s *sqliteBatchStore) Path() string {
	return strings.TrimSpace(s.path)
}

// IsDurable reports whether this store survives a process restart.
func (s *sqliteBatchStore) IsDurable() bool {
	if s == nil {
		return false
	}
	if path := strings.TrimSpace(s.path); path != "" && path != ":memory:" {
		return true
	}
	return strings.TrimSpace(s.dsn) != "" && !batchMemoryDSN(s.dsn)
}

func (s *sqliteBatchStore) Close() error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	s.closed = true
	db := s.db
	s.db = nil
	s.openMu.Unlock()
	if db != nil && s.ownsDB {
		return db.Close()
	}
	return nil
}

func (s *sqliteBatchStore) ensure() error {
	if s == nil {
		return fmt.Errorf("subagentbatch store is not initialized")
	}
	s.openMu.RLock()
	if s.closed {
		s.openMu.RUnlock()
		return fmt.Errorf("subagentbatch store is closed")
	}
	if s.db != nil || s.openErr != nil {
		err := s.openErr
		s.openMu.RUnlock()
		return err
	}
	s.openMu.RUnlock()

	s.openOnce.Do(func() {
		if pathKey := strings.TrimSpace(s.path); pathKey != "" {
			if err := ensureBatchStoreDirectory(pathKey); err != nil {
				s.openErr = err
				return
			}
		}
		var db *sql.DB
		var err error
		if batchMemoryDSN(s.dsn) {
			db, err = sql.Open("sqlite3", s.dsn)
			if err == nil {
				db.SetMaxOpenConns(1)
				db.SetMaxIdleConns(1)
			}
		} else {
			// 共享文件库统一并发基线：WAL + busy_timeout + 单连接池 + 锁重试。
			db, err = sqliteutil.OpenFile(s.dsn, true)
		}
		if err != nil {
			s.openErr = fmt.Errorf("open subagentbatch db: %w", err)
			return
		}
		if err := db.PingContext(context.Background()); err != nil {
			s.openErr = fmt.Errorf("ping subagentbatch db: %w", err)
			_ = db.Close()
			return
		}
		if err := migrate.Apply(context.Background(), db, batchMigrations); err != nil {
			s.openErr = fmt.Errorf("migrate subagentbatch db: %w", err)
			_ = db.Close()
			return
		}
		s.openMu.Lock()
		s.db = db
		s.ownsDB = true
		s.openMu.Unlock()
	})
	s.openMu.RLock()
	err := s.openErr
	s.openMu.RUnlock()
	return err
}

func (s *sqliteBatchStore) dbc(ctx context.Context) (*sql.DB, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	s.openMu.RLock()
	db := s.db
	s.openMu.RUnlock()
	if db == nil {
		return nil, fmt.Errorf("subagentbatch store is not opened")
	}
	return db, nil
}

// --- Create ---

func (s *sqliteBatchStore) CreateBatch(ctx context.Context, batch *SubagentBatch, tasks []SubagentTaskRecord) (bool, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	if batch == nil {
		return false, fmt.Errorf("subagentbatch: batch is nil")
	}
	if batch.BatchID == "" {
		batch.BatchID = NewID("batch")
	}
	if batch.Status == "" {
		batch.Status = BatchQueued
	}
	if batch.ExecutionMode == "" {
		batch.ExecutionMode = ExecutionModeWait
	}
	now := Now()
	batch.CreatedAt = now
	batch.UpdatedAt = now
	batch.HeartbeatAt = now
	if batch.Version == 0 {
		batch.Version = 1
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: begin create batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if key := strings.TrimSpace(batch.IdempotencyKey); key != "" {
		var existing string
		err := tx.QueryRowContext(ctx,
			`SELECT batch_id FROM subagent_batches
			 WHERE idempotency_key = ? AND parent_session_id = ? LIMIT 1`,
			key, batch.ParentSessionID,
		).Scan(&existing)
		if err == nil && existing != "" {
			// Idempotent replay: surface the existing durable batch as the
			// authoritative handle instead of a fresh never-persisted id.
			existingBatch, loadErr := scanBatchRow(tx.QueryRowContext(ctx,
				`SELECT batch_id, root_scope_id, parent_session_id, parent_turn_id,
				        parent_episode_id, parent_tool_call_id, trace_id, execution_mode, status,
				        idempotency_key, task_count, queued_count, running_count,
				        completed_count, failed_count, canceled_count, timed_out_count,
				        created_at, started_at, updated_at, finished_at, batch_deadline,
				        cancel_requested_at, cancel_reason, owner_id, fencing_token,
				        heartbeat_at, result_summary, error_class, error_detail, version
				 FROM subagent_batches WHERE batch_id = ?`, existing))
			if loadErr != nil {
				// Never hand the caller a phantom (never-inserted) batch with a
				// fresh id; a failed replay must surface so the caller can recover.
				return false, fmt.Errorf("subagentbatch: idempotent replay %q: load existing batch: %w", key, loadErr)
			}
			*batch = *existingBatch
			return false, nil
		}
		if err != nil && err != sql.ErrNoRows {
			return false, fmt.Errorf("subagentbatch: idempotency check: %w", err)
		}
	}

	if err := insertBatchRow(ctx, tx, batch); err != nil {
		return false, err
	}
	for i := range tasks {
		task := &tasks[i]
		task.BatchID = batch.BatchID
		if task.OrderIndex == 0 {
			task.OrderIndex = i + 1
		}
		if task.Status == "" {
			if len(task.DependencyIDs) > 0 {
				task.Status = TaskPending
			} else {
				task.Status = TaskReady
			}
		}
		task.UpdatedAt = now
		if task.Version == 0 {
			task.Version = 1
		}
		if err := insertTaskRow(ctx, tx, task, now); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("subagentbatch: commit create batch: %w", err)
	}
	return true, nil
}

func insertBatchRow(ctx context.Context, tx *sql.Tx, b *SubagentBatch) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO subagent_batches (
			batch_id, root_scope_id, parent_session_id, parent_turn_id,
			parent_episode_id, parent_tool_call_id, trace_id, execution_mode, status,
			idempotency_key, task_count, queued_count, running_count,
			completed_count, failed_count, canceled_count, timed_out_count,
			created_at, started_at, updated_at, finished_at, batch_deadline,
			cancel_requested_at, cancel_reason, owner_id, fencing_token,
			heartbeat_at, result_summary, error_class, error_detail, version
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`,
		b.BatchID, b.RootScopeID, b.ParentSessionID, b.ParentTurnID,
		b.ParentEpisodeID, b.ParentToolCallID, b.TraceID, string(b.ExecutionMode), string(b.Status),
		b.IdempotencyKey, b.TaskCount, b.QueuedCount, b.RunningCount,
		b.CompletedCount, b.FailedCount, b.CanceledCount, b.TimedOutCount,
		formatBatchTime(b.CreatedAt), formatNullableBatchTime(b.StartedAt), formatBatchTime(b.UpdatedAt),
		formatNullableBatchTime(b.FinishedAt), formatTimeOrNil(b.BatchDeadline),
		formatNullableBatchTime(b.CancelRequestedAt), b.CancelReason,
		b.OwnerID, b.FencingToken, formatBatchTime(b.HeartbeatAt),
		nil, b.ErrorClass, b.ErrorDetail, b.Version,
	)
	if err != nil {
		return fmt.Errorf("subagentbatch: insert batch: %w", err)
	}
	return nil
}

func insertTaskRow(ctx context.Context, tx *sql.Tx, t *SubagentTaskRecord, now time.Time) error {
	spec := t.Spec
	if len(spec) == 0 {
		spec = []byte(`{}`)
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO subagent_tasks (
			task_id, batch_id, parent_task_id, dependency_ids, child_session_id,
			role, task_type, task_subject, difficulty, read_only, status, order_index, attempt,
			task_deadline, started_at, updated_at, finished_at, last_progress_at,
			spec_json, result_json, artifact_ref, error_class, error_code, version
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`,
		t.TaskID, t.BatchID, t.ParentTaskID, batchJSONList(t.DependencyIDs), t.ChildSessionID,
		t.Role, t.TaskType, t.TaskSubject, t.Difficulty, boolInt(t.ReadOnly), string(t.Status), t.OrderIndex, t.Attempt,
		formatTimeOrNil(t.TaskDeadline), formatNullableBatchTime(t.StartedAt),
		formatBatchTime(t.UpdatedAt), formatNullableBatchTime(t.FinishedAt),
		formatNullableBatchTime(t.LastProgressAt),
		string(spec), nil, t.ArtifactRef, t.ErrorClass, t.ErrorCode, t.Version,
	)
	if err != nil {
		return fmt.Errorf("subagentbatch: insert task: %w", err)
	}
	return nil
}

// --- Read ---

func (s *sqliteBatchStore) GetBatch(ctx context.Context, batchID string) (*SubagentBatch, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	batch, err := scanBatchRow(db.QueryRowContext(ctx,
		`SELECT batch_id, root_scope_id, parent_session_id, parent_turn_id,
		        parent_episode_id, parent_tool_call_id, trace_id, execution_mode, status,
		        idempotency_key, task_count, queued_count, running_count,
		        completed_count, failed_count, canceled_count, timed_out_count,
		        created_at, started_at, updated_at, finished_at, batch_deadline,
		        cancel_requested_at, cancel_reason, owner_id, fencing_token,
		        heartbeat_at, result_summary, error_class, error_detail, version
		 FROM subagent_batches WHERE batch_id = ?`, batchID))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return batch, nil
}

func (s *sqliteBatchStore) ListBatches(ctx context.Context, filter BatchFilter) ([]SubagentBatch, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	where := make([]string, 0, 4)
	args := make([]interface{}, 0, 8)
	if strings.TrimSpace(filter.ParentSessionID) != "" {
		where = append(where, "parent_session_id = ?")
		args = append(args, filter.ParentSessionID)
	}
	if strings.TrimSpace(filter.RootScopeID) != "" {
		where = append(where, "root_scope_id = ?")
		args = append(args, filter.RootScopeID)
	}
	if len(filter.Status) > 0 {
		placeholders := make([]string, 0, len(filter.Status))
		for _, st := range filter.Status {
			placeholders = append(placeholders, "?")
			args = append(args, string(st))
		}
		where = append(where, "status IN ("+strings.Join(placeholders, ",")+")")
	}
	if len(filter.ExecutionMode) > 0 {
		placeholders := make([]string, 0, len(filter.ExecutionMode))
		for _, m := range filter.ExecutionMode {
			placeholders = append(placeholders, "?")
			args = append(args, string(m))
		}
		where = append(where, "execution_mode IN ("+strings.Join(placeholders, ",")+")")
	}
	query := `SELECT batch_id, root_scope_id, parent_session_id, parent_turn_id,
	          parent_episode_id, parent_tool_call_id, trace_id, execution_mode, status,
	          idempotency_key, task_count, queued_count, running_count,
	          completed_count, failed_count, canceled_count, timed_out_count,
	          created_at, started_at, updated_at, finished_at, batch_deadline,
	          cancel_requested_at, cancel_reason, owner_id, fencing_token,
	          heartbeat_at, result_summary, error_class, error_detail, version
	          FROM subagent_batches`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at DESC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list batches: %w", err)
	}
	defer rows.Close()
	var out []SubagentBatch
	for rows.Next() {
		batch, err := scanBatchRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *batch)
	}
	return out, rows.Err()
}

// CountLiveTasks implements LiveTaskCounter: it counts non-terminal task rows
// across every batch of the filtered scope. Terminal rows free their slot the
// moment they settle, so the count is the batch path's live-subagent footprint.
func (s *sqliteBatchStore) CountLiveTasks(ctx context.Context, filter LiveTaskFilter) (int, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return 0, err
	}
	placeholders, args := LiveTaskStatusPlaceholders()
	query := `
		SELECT COUNT(*)
		FROM subagent_tasks t
		JOIN subagent_batches b ON b.batch_id = t.batch_id
		WHERE t.status IN (` + placeholders + `)`
	if scope := strings.TrimSpace(filter.RootScopeID); scope != "" {
		query += " AND b.root_scope_id = ?"
		args = append(args, scope)
	}
	if parent := strings.TrimSpace(filter.ParentSessionID); parent != "" {
		query += " AND b.parent_session_id = ?"
		args = append(args, parent)
	}
	var count int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("subagentbatch: count live tasks: %w", err)
	}
	return count, nil
}

// PruneTerminalBatches implements TerminalBatchPruner: it deletes terminal
// batches whose finished_at predates the cutoff, together with their task rows.
// Only terminal batches are eligible, so a live child can never be pruned.
func (s *sqliteBatchStore) PruneTerminalBatches(ctx context.Context, olderThan time.Time, limit int) (int64, error) {
	if olderThan.IsZero() {
		return 0, nil
	}
	if limit <= 0 {
		limit = DefaultTerminalBatchPruneLimit
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return 0, err
	}

	statuses := TerminalBatchStatuses()
	placeholders := make([]string, 0, len(statuses))
	args := make([]interface{}, 0, len(statuses)+2)
	args = append(args, olderThan.UTC().Format(time.RFC3339Nano))
	for _, status := range statuses {
		placeholders = append(placeholders, "?")
		args = append(args, string(status))
	}
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, `
		SELECT batch_id FROM subagent_batches
		WHERE finished_at IS NOT NULL AND finished_at < ?
		  AND status IN (`+strings.Join(placeholders, ",")+`)
		ORDER BY finished_at ASC
		LIMIT ?`, args...)
	if err != nil {
		return 0, fmt.Errorf("subagentbatch: select prunable batches: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("subagentbatch: scan prunable batch: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(ids) == 0 {
		return 0, nil
	}

	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return 0, fmt.Errorf("subagentbatch: begin terminal prune: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var deleted int64
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM subagent_task_cancellation_requests WHERE batch_id = ?`, id); err != nil {
			return deleted, fmt.Errorf("subagentbatch: prune task cancellation requests %s: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM subagent_tasks WHERE batch_id = ?`, id); err != nil {
			return deleted, fmt.Errorf("subagentbatch: prune batch tasks %s: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM subagent_batches WHERE batch_id = ?`, id); err != nil {
			return deleted, fmt.Errorf("subagentbatch: prune batch %s: %w", id, err)
		}
		deleted++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("subagentbatch: commit terminal prune: %w", err)
	}
	return deleted, nil
}

func (s *sqliteBatchStore) Recoverable(ctx context.Context, limit int) ([]SubagentBatch, error) {
	return s.ListBatches(ctx, BatchFilter{
		Status: []BatchStatus{BatchQueued, BatchRunning, BatchParked, BatchPartiallyCompleted},
		Limit:  limit,
	})
}

// --- Update (CAS) ---

func (s *sqliteBatchStore) UpdateBatch(ctx context.Context, batchID string, expectedVersion int64, update BatchUpdate) (*SubagentBatch, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: begin update batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	current, err := getBatchTx(ctx, tx, batchID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("subagentbatch: batch %q not found", batchID)
		}
		return nil, err
	}
	if expectedVersion >= 0 && current.Version != expectedVersion {
		return nil, &VersionConflictError{
			Kind:     "batch",
			ID:       batchID,
			Expected: expectedVersion,
			Actual:   current.Version,
		}
	}
	before := *current
	if err := applyBatchUpdate(ctx, current, expectedVersion, update); err != nil {
		return nil, err
	}
	if err := ValidateBatchTransition(before.Status, current.Status); err != nil {
		return nil, err
	}
	if recovery, ok := ctx.Value(recoverySnapshotKey{}).(*RecoverySnapshot); ok {
		frozen := *recovery
		frozen.outbox = s.childReportOutbox
		if err := frozen.apply(ctx, tx, &before, current); err != nil {
			return nil, err
		}
	}
	current.UpdatedAt = Now()
	if current.Version == 0 {
		current.Version = 1
	}
	current.Version++
	if err := overwriteBatchRow(ctx, tx, batchID, expectedVersion, current); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("subagentbatch: commit update batch: %w", err)
	}
	return current, nil
}

func overwriteBatchRow(ctx context.Context, tx *sql.Tx, batchID string, expectedVersion int64, b *SubagentBatch) error {
	var res sql.Result
	var err error
	resultSummary := b.ResultSummary
	if len(resultSummary) == 0 {
		resultSummary = nil
	}
	if expectedVersion >= 0 {
		res, err = tx.ExecContext(ctx, `
			UPDATE subagent_batches SET
				root_scope_id=?, parent_session_id=?, parent_turn_id=?, parent_episode_id=?,
				parent_tool_call_id=?, trace_id=?, execution_mode=?, status=?,
				idempotency_key=?, task_count=?, queued_count=?, running_count=?,
				completed_count=?, failed_count=?, canceled_count=?, timed_out_count=?,
				created_at=?, started_at=?, updated_at=?, finished_at=?, batch_deadline=?,
				cancel_requested_at=?, cancel_reason=?, owner_id=?, fencing_token=?,
				heartbeat_at=?, result_summary=?, error_class=?, error_detail=?, version=version+1
			 WHERE batch_id = ? AND version = ?`,
			b.RootScopeID, b.ParentSessionID, b.ParentTurnID, b.ParentEpisodeID,
			b.ParentToolCallID, b.TraceID, string(b.ExecutionMode), string(b.Status),
			b.IdempotencyKey, b.TaskCount, b.QueuedCount, b.RunningCount,
			b.CompletedCount, b.FailedCount, b.CanceledCount, b.TimedOutCount,
			formatBatchTime(b.CreatedAt), formatNullableBatchTime(b.StartedAt), formatBatchTime(b.UpdatedAt),
			formatNullableBatchTime(b.FinishedAt), formatTimeOrNil(b.BatchDeadline),
			formatNullableBatchTime(b.CancelRequestedAt), b.CancelReason,
			b.OwnerID, b.FencingToken, formatBatchTime(b.HeartbeatAt),
			resultSummary, b.ErrorClass, b.ErrorDetail, batchID, expectedVersion,
		)
	} else {
		res, err = tx.ExecContext(ctx, `
			UPDATE subagent_batches SET
				root_scope_id=?, parent_session_id=?, parent_turn_id=?, parent_episode_id=?,
				parent_tool_call_id=?, trace_id=?, execution_mode=?, status=?,
				idempotency_key=?, task_count=?, queued_count=?, running_count=?,
				completed_count=?, failed_count=?, canceled_count=?, timed_out_count=?,
				created_at=?, started_at=?, updated_at=?, finished_at=?, batch_deadline=?,
				cancel_requested_at=?, cancel_reason=?, owner_id=?, fencing_token=?,
				heartbeat_at=?, result_summary=?, error_class=?, error_detail=?, version=version+1
			 WHERE batch_id = ?`,
			b.RootScopeID, b.ParentSessionID, b.ParentTurnID, b.ParentEpisodeID,
			b.ParentToolCallID, b.TraceID, string(b.ExecutionMode), string(b.Status),
			b.IdempotencyKey, b.TaskCount, b.QueuedCount, b.RunningCount,
			b.CompletedCount, b.FailedCount, b.CanceledCount, b.TimedOutCount,
			formatBatchTime(b.CreatedAt), formatNullableBatchTime(b.StartedAt), formatBatchTime(b.UpdatedAt),
			formatNullableBatchTime(b.FinishedAt), formatTimeOrNil(b.BatchDeadline),
			formatNullableBatchTime(b.CancelRequestedAt), b.CancelReason,
			b.OwnerID, b.FencingToken, formatBatchTime(b.HeartbeatAt),
			resultSummary, b.ErrorClass, b.ErrorDetail, batchID,
		)
	}
	if err != nil {
		return fmt.Errorf("subagentbatch: update batch %q: %w", batchID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("subagentbatch: rows affected %q: %w", batchID, err)
	}
	if affected == 0 {
		return &VersionConflictError{
			Kind:     "batch",
			ID:       batchID,
			Expected: expectedVersion,
		}
	}
	return nil
}

func (s *sqliteBatchStore) UpdateTask(ctx context.Context, batchID, taskID string, expectedVersion int64, update TaskUpdate) (*SubagentTaskRecord, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: begin update task: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	batch, err := getBatchTx(ctx, tx, batchID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("subagentbatch: batch %q not found", batchID)
		}
		return nil, err
	}
	if err := validateTaskExecution(ctx, batch); err != nil {
		return nil, err
	}
	record, err := s.getTaskTx(ctx, tx, batchID, taskID)
	if err != nil {
		return nil, err
	}
	if expectedVersion >= 0 && record.Version != expectedVersion {
		return nil, &VersionConflictError{
			Kind:     "task",
			ID:       taskID,
			Expected: expectedVersion,
			Actual:   record.Version,
		}
	}
	from := record.Status
	update(record)
	if err := ValidateTaskTransition(from, record.Status); err != nil {
		return nil, err
	}
	if err := validateTaskWriteAfterBatchTerminal(batch, from, record.Status); err != nil {
		return nil, err
	}
	record.UpdatedAt = Now()
	if record.Version == 0 {
		record.Version = 1
	}
	record.Version++
	if err := overwriteTaskRow(ctx, tx, batchID, taskID, expectedVersion, record); err != nil {
		return nil, err
	}
	if err := enqueueChildReportTx(ctx, tx, batch, record, s.childReportOutbox); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("subagentbatch: commit update task: %w", err)
	}
	return record, nil
}

func (s *sqliteBatchStore) getTaskTx(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}, batchID, taskID string) (*SubagentTaskRecord, error) {
	return scanTaskRow(q.QueryRowContext(ctx, `
		SELECT task_id, batch_id, parent_task_id, dependency_ids, child_session_id,
		       role, task_type, task_subject, difficulty, read_only, status, order_index, attempt,
		       task_deadline, started_at, updated_at, finished_at, last_progress_at,
		       spec_json, result_json, artifact_ref, error_class, error_code, version
		FROM subagent_tasks WHERE batch_id = ? AND task_id = ?`, batchID, taskID))
}

func getBatchTx(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}, batchID string) (*SubagentBatch, error) {
	return scanBatchRow(q.QueryRowContext(ctx, `
		SELECT batch_id, root_scope_id, parent_session_id, parent_turn_id,
		       parent_episode_id, parent_tool_call_id, trace_id, execution_mode, status,
		       idempotency_key, task_count, queued_count, running_count,
		       completed_count, failed_count, canceled_count, timed_out_count,
		       created_at, started_at, updated_at, finished_at, batch_deadline,
		       cancel_requested_at, cancel_reason, owner_id, fencing_token,
		       heartbeat_at, result_summary, error_class, error_detail, version
		FROM subagent_batches WHERE batch_id = ?`, batchID))
}

// validateTaskWriteAfterBatchTerminal enforces the durable write fence used by
// recovery and shutdown. Once a batch is terminal, an old scheduler callback
// must not refresh task progress or replace a task result. Explicit
// cancellation is the sole exception: a task which was still in flight may
// settle as canceled (or with its eventual result) while the batch is
// canceled. Pending/ready tasks are allowed to move to canceled so the
// unowned-cancel path can close their rows.
func validateTaskWriteAfterBatchTerminal(batch *SubagentBatch, from, to TaskStatus) error {
	if batch == nil || !batch.Status.Terminal() {
		return nil
	}
	if batch.Status == BatchCanceled && !from.Terminal() && to == TaskCanceled {
		return nil
	}
	return terminalBatchWriteConflict(batch)
}

func terminalBatchWriteConflict(batch *SubagentBatch) error {
	if batch == nil {
		return nil
	}
	return &VersionConflictError{
		Kind:     "batch",
		ID:       batch.BatchID,
		Expected: -1,
		Actual:   batch.Version,
	}
}

func overwriteTaskRow(ctx context.Context, tx *sql.Tx, batchID, taskID string, expectedVersion int64, t *SubagentTaskRecord) error {
	result := t.ResultSummary
	if len(result) == 0 {
		result = nil
	}
	var res sql.Result
	var err error
	if expectedVersion >= 0 {
		res, err = tx.ExecContext(ctx, `
			UPDATE subagent_tasks SET
				parent_task_id=?, dependency_ids=?, child_session_id=?, role=?,
				task_type=?, task_subject=?, difficulty=?, read_only=?, status=?,
				order_index=?, attempt=?,
				task_deadline=?, started_at=?, updated_at=?, finished_at=?, last_progress_at=?,
				spec_json=?, result_json=?, artifact_ref=?, error_class=?, error_code=?,
				version=version+1
			 WHERE batch_id = ? AND task_id = ? AND version = ?`,
			t.ParentTaskID, batchJSONList(t.DependencyIDs), t.ChildSessionID, t.Role,
			t.TaskType, t.TaskSubject, t.Difficulty, boolInt(t.ReadOnly), string(t.Status),
			t.OrderIndex, t.Attempt,
			formatTimeOrNil(t.TaskDeadline), formatNullableBatchTime(t.StartedAt),
			formatBatchTime(t.UpdatedAt), formatNullableBatchTime(t.FinishedAt),
			formatNullableBatchTime(t.LastProgressAt),
			string(t.Spec), result, t.ArtifactRef, t.ErrorClass, t.ErrorCode,
			batchID, taskID, expectedVersion,
		)
	} else {
		res, err = tx.ExecContext(ctx, `
			UPDATE subagent_tasks SET
				parent_task_id=?, dependency_ids=?, child_session_id=?, role=?,
				task_type=?, task_subject=?, difficulty=?, read_only=?, status=?,
				order_index=?, attempt=?,
				task_deadline=?, started_at=?, updated_at=?, finished_at=?, last_progress_at=?,
				spec_json=?, result_json=?, artifact_ref=?, error_class=?, error_code=?,
				version=version+1
			 WHERE batch_id = ? AND task_id = ?`,
			t.ParentTaskID, batchJSONList(t.DependencyIDs), t.ChildSessionID, t.Role,
			t.TaskType, t.TaskSubject, t.Difficulty, boolInt(t.ReadOnly), string(t.Status),
			t.OrderIndex, t.Attempt,
			formatTimeOrNil(t.TaskDeadline), formatNullableBatchTime(t.StartedAt),
			formatBatchTime(t.UpdatedAt), formatNullableBatchTime(t.FinishedAt),
			formatNullableBatchTime(t.LastProgressAt),
			string(t.Spec), result, t.ArtifactRef, t.ErrorClass, t.ErrorCode,
			batchID, taskID,
		)
	}
	if err != nil {
		return fmt.Errorf("subagentbatch: update task %q: %w", taskID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("subagentbatch: rows affected task %q: %w", taskID, err)
	}
	if affected == 0 {
		return &VersionConflictError{
			Kind:     "task",
			ID:       taskID,
			Expected: expectedVersion,
		}
	}
	return nil
}

func (s *sqliteBatchStore) UpdateTasks(ctx context.Context, batchID string, updates map[string]TaskUpdate) error {
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("subagentbatch: begin update tasks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	batch, err := getBatchTx(ctx, tx, batchID)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("subagentbatch: batch %q not found", batchID)
		}
		return err
	}
	if err := validateTaskExecution(ctx, batch); err != nil {
		return err
	}
	for taskID, update := range updates {
		record, err := s.getTaskTx(ctx, tx, batchID, taskID)
		if err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("subagentbatch: task %q not found", taskID)
			}
			return err
		}
		from := record.Status
		update(record)
		if err := ValidateTaskTransition(from, record.Status); err != nil {
			return err
		}
		if err := validateTaskWriteAfterBatchTerminal(batch, from, record.Status); err != nil {
			return err
		}
		record.UpdatedAt = Now()
		record.Version++
		if err := overwriteTaskRow(ctx, tx, batchID, taskID, record.Version-1, record); err != nil {
			return err
		}
		if err := enqueueChildReportTx(ctx, tx, batch, record, s.childReportOutbox); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("subagentbatch: commit update tasks: %w", err)
	}
	return nil
}

func (s *sqliteBatchStore) RecordTaskResult(ctx context.Context, batchID, taskID string, expectedVersion int64, status TaskStatus, result *TaskResult) error {
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("subagentbatch: begin record result: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// A worker may outlive recovery/shutdown and arrive after its batch has
	// already been converged to a terminal state. Reject late writes for every
	// terminal status except canceled: an in-flight task is still allowed to
	// settle after an explicit cancel, while orphaned/completed/failed/timed-out
	// rows must remain immutable.
	batch, err := getBatchTx(ctx, tx, batchID)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("subagentbatch: batch %q not found", batchID)
		}
		return err
	}
	if err := validateTaskExecution(ctx, batch); err != nil {
		return err
	}
	if batch.Status.Terminal() && batch.Status != BatchCanceled {
		return terminalBatchWriteConflict(batch)
	}

	record, err := s.getTaskTx(ctx, tx, batchID, taskID)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("subagentbatch: task %q not found", taskID)
		}
		return err
	}
	if expectedVersion >= 0 && record.Version != expectedVersion {
		return &VersionConflictError{Kind: "task", ID: taskID, Expected: expectedVersion, Actual: record.Version}
	}
	if status == "" {
		if result != nil && result.Success {
			status = TaskSucceeded
		} else if result != nil {
			status = TaskFailed
		}
	}
	if batch.Status == BatchCanceled && record.Status.Terminal() {
		// A cancellation can race with a worker that already settled this
		// task. Treat an identical terminal report as an idempotent no-op, but
		// never let a late report replace the durable terminal outcome.
		if status == record.Status {
			return nil
		}
		return terminalBatchWriteConflict(batch)
	}
	if err := ValidateTaskTransition(record.Status, status); err != nil {
		return err
	}
	now := Now()
	if result != nil && result.OutputDrain == nil {
		// The capsule itself is the batch task's single output boundary. A
		// parked result is still draining; a terminal result is already stable.
		probe, _ := json.Marshal(result)
		phase := outputdrain.PhaseDraining
		drainedBytes := int64(0)
		if status.Terminal() {
			phase = outputdrain.PhaseDrained
			drainedBytes = int64(len(probe))
		}
		result.OutputDrain = &outputdrain.Ledger{
			Version:        record.Version + 1,
			Phase:          phase,
			TerminalEpoch:  fmt.Sprintf("task:%s:%d", taskID, record.Version+1),
			DrainedAt:      now.Format(time.RFC3339Nano),
			AbsorbedBytes:  int64(len(probe)),
			DrainedBytes:   drainedBytes,
			ConflictPolicy: outputdrain.ConflictRejectTerminalWrite,
		}
	}
	var payload []byte
	if result != nil {
		payload, err = json.Marshal(result)
		if err != nil {
			return fmt.Errorf("subagentbatch: marshal result: %w", err)
		}
	}
	record.Status = status
	record.ResultSummary = payload
	record.UpdatedAt = now
	record.FinishedAt = &now
	if record.ErrorClass == "" && result != nil && result.Error != "" {
		record.ErrorClass = CanonicalErrorClass(fmt.Errorf("%s", result.Error))
		record.ErrorCode = result.Error
	}
	if result != nil && result.ArtifactRef != "" {
		record.ArtifactRef = result.ArtifactRef
	}
	record.Version++
	if err := overwriteTaskRow(ctx, tx, batchID, taskID, expectedVersion, record); err != nil {
		return err
	}
	if err := enqueueChildReportTx(ctx, tx, batch, record, s.childReportOutbox); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("subagentbatch: commit record result: %w", err)
	}
	return nil
}

// ReadOutputDrainMetrics aggregates versioned result-capsule drain ledgers for
// terminal tasks in the requested window. Legacy capsules without a ledger are
// skipped; terminal overwrite attempts are rejected before they reach a row.
func (s *sqliteBatchStore) ReadOutputDrainMetrics(ctx context.Context, since, until time.Time) (outputdrain.Metrics, error) {
	var metrics outputdrain.Metrics
	db, err := s.dbc(ctx)
	if err != nil {
		return metrics, err
	}
	query := `SELECT result_json FROM subagent_tasks
		WHERE result_json IS NOT NULL AND finished_at IS NOT NULL`
	args := make([]interface{}, 0, 2)
	if !since.IsZero() {
		query += ` AND finished_at >= ?`
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	if !until.IsZero() {
		query += ` AND finished_at <= ?`
		args = append(args, until.UTC().Format(time.RFC3339Nano))
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return metrics, fmt.Errorf("subagentbatch: list output drain metrics: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return metrics, fmt.Errorf("subagentbatch: scan output drain metrics: %w", err)
		}
		if strings.TrimSpace(payload) == "" {
			continue
		}
		var result TaskResult
		if err := json.Unmarshal([]byte(payload), &result); err != nil {
			continue
		}
		if result.OutputDrain != nil {
			metrics.Add(*result.OutputDrain)
		}
	}
	if err := rows.Err(); err != nil {
		return metrics, fmt.Errorf("subagentbatch: iterate output drain metrics: %w", err)
	}
	return metrics, nil
}

// VersionConflictError reports a CAS mismatch.
type VersionConflictError struct {
	Kind     string
	ID       string
	Expected int64
	Actual   int64
}

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf("subagentbatch: %s %q version conflict: expected %d actual %d", e.Kind, e.ID, e.Expected, e.Actual)
}

// --- DSN / helpers ---

func ensureBatchStoreDirectory(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create subagentbatch store dir: %w", err)
	}
	return nil
}

func batchMemoryDSN(dsn string) bool {
	return strings.Contains(strings.ToLower(dsn), "mode=memory")
}

func resolveBatchDSN(cfg *StoreConfig) (string, string, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	if path := strings.TrimSpace(cfg.Path); path != "" {
		return batchDSNOptions(path), path, nil
	}
	if dsn := strings.TrimSpace(cfg.DSN); dsn != "" {
		if batchMemoryDSN(dsn) || strings.HasPrefix(strings.ToLower(dsn), "file:") {
			return batchDSNOptions(dsn), "", nil
		}
		return batchDSNOptions(dsn), "", nil
	}
	// DSN 必须唯一：粗粒度时钟下同一 tick 内建的两个 store 会解析到同一个
	// cache=shared 内存库，批量任务行会互相可见（artifact/background/chat
	// 的默认内存 DSN 同样使用 uuid）。
	return batchDSNOptions(fmt.Sprintf("file:subagentbatch-%s?mode=memory&cache=shared", uuid.NewString())), "", nil
}

func batchDSNOptions(dsn string) string {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return dsn
	}
	if !strings.HasPrefix(strings.ToLower(dsn), "file:") && !strings.Contains(dsn, "?") {
		dsn = "file:" + dsn
	}
	if !strings.Contains(strings.ToLower(dsn), "_txlock=") {
		if strings.Contains(dsn, "?") {
			dsn += "&"
		} else {
			dsn += "?"
		}
		dsn += "_txlock=immediate"
	}
	return dsn
}

func formatBatchTime(value time.Time) string {
	// A zero time is a programming error at the call site, not "now". Format
	// it deterministically instead of silently substituting the wall clock,
	// which used to hide missing timestamps as freshly persisted rows.
	return value.UTC().Format(time.RFC3339Nano)
}

func formatNullableBatchTime(value *time.Time) interface{} {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseBatchTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func parseNullableBatchTime(raw sql.NullString) *time.Time {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	t := parseBatchTime(raw.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func timeFromPtr(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return *value
}

// formatTimeOrNil serializes a non-pointer time.Time, returning NULL when zero.
func formatTimeOrNil(value time.Time) interface{} {
	if value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func batchJSONList(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

func parseBatchJSONList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

type singleRow interface {
	Scan(dest ...interface{}) error
}

func scanBatchRow(s singleRow) (*SubagentBatch, error) {
	var (
		b             SubagentBatch
		executionMode string
		status        string
		startedAt     sql.NullString
		finishedAt    sql.NullString
		batchDeadline sql.NullString
		cancelReqAt   sql.NullString
		heartbeatAt   string
		resultSummary sql.NullString
		createdAt     string
		updatedAt     string
	)
	err := s.Scan(
		&b.BatchID, &b.RootScopeID, &b.ParentSessionID, &b.ParentTurnID,
		&b.ParentEpisodeID, &b.ParentToolCallID, &b.TraceID, &executionMode, &status,
		&b.IdempotencyKey, &b.TaskCount, &b.QueuedCount, &b.RunningCount,
		&b.CompletedCount, &b.FailedCount, &b.CanceledCount, &b.TimedOutCount,
		&createdAt, &startedAt, &updatedAt, &finishedAt, &batchDeadline,
		&cancelReqAt, &b.CancelReason, &b.OwnerID, &b.FencingToken,
		&heartbeatAt, &resultSummary, &b.ErrorClass, &b.ErrorDetail, &b.Version,
	)
	if err != nil {
		return nil, err
	}
	b.ExecutionMode = ExecutionMode(executionMode)
	b.Status = BatchStatus(status)
	b.CreatedAt = parseBatchTime(createdAt)
	b.UpdatedAt = parseBatchTime(updatedAt)
	b.StartedAt = parseNullableBatchTime(startedAt)
	b.FinishedAt = parseNullableBatchTime(finishedAt)
	b.BatchDeadline = timeFromPtr(parseNullableBatchTime(batchDeadline))
	b.CancelRequestedAt = parseNullableBatchTime(cancelReqAt)
	b.HeartbeatAt = parseBatchTime(heartbeatAt)
	if resultSummary.Valid && resultSummary.String != "" {
		b.ResultSummary = []byte(resultSummary.String)
	}
	return &b, nil
}

func scanTaskRow(s singleRow) (*SubagentTaskRecord, error) {
	var (
		t              SubagentTaskRecord
		depIDs         string
		startedAt      sql.NullString
		finishedAt     sql.NullString
		updatedAt      sql.NullString
		taskDeadline   sql.NullString
		lastProgressAt sql.NullString
		specJSON       string
		resultJSON     sql.NullString
	)
	err := s.Scan(
		&t.TaskID, &t.BatchID, &t.ParentTaskID, &depIDs, &t.ChildSessionID,
		&t.Role, &t.TaskType, &t.TaskSubject, &t.Difficulty, &t.ReadOnly,
		&t.Status, &t.OrderIndex, &t.Attempt,
		&taskDeadline, &startedAt, &updatedAt, &finishedAt, &lastProgressAt,
		&specJSON, &resultJSON, &t.ArtifactRef, &t.ErrorClass, &t.ErrorCode, &t.Version,
	)
	if err != nil {
		return nil, err
	}
	t.DependencyIDs = parseBatchJSONList(depIDs)
	// Every column selected above must land back on the record; the nullable
	// time columns mirror the write projection in insertTaskRow/overwriteTaskRow
	// (NULL stays a nil pointer / zero time, RFC3339Nano parses back in UTC).
	t.TaskDeadline = timeFromPtr(parseNullableBatchTime(taskDeadline))
	t.StartedAt = parseNullableBatchTime(startedAt)
	t.UpdatedAt = parseBatchTime(updatedAt.String)
	t.FinishedAt = parseNullableBatchTime(finishedAt)
	t.LastProgressAt = parseNullableBatchTime(lastProgressAt)
	t.Spec = []byte(specJSON)
	if resultJSON.Valid && resultJSON.String != "" {
		t.ResultSummary = []byte(resultJSON.String)
	}
	return &t, nil
}

func (s *sqliteBatchStore) GetTask(ctx context.Context, batchID, taskID string) (*SubagentTaskRecord, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	task, err := scanTaskRow(db.QueryRowContext(ctx, `
		SELECT task_id, batch_id, parent_task_id, dependency_ids, child_session_id,
		       role, task_type, task_subject, difficulty, read_only, status, order_index, attempt,
		       task_deadline, started_at, updated_at, finished_at, last_progress_at,
		       spec_json, result_json, artifact_ref, error_class, error_code, version
		FROM subagent_tasks WHERE batch_id = ? AND task_id = ?`, batchID, taskID))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return task, nil
}

func (s *sqliteBatchStore) ListTasks(ctx context.Context, batchID string) ([]SubagentTaskRecord, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	return listTasksTx(ctx, db, batchID)
}

func listTasksTx(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, batchID string) ([]SubagentTaskRecord, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT task_id, batch_id, parent_task_id, dependency_ids, child_session_id,
		       role, task_type, task_subject, difficulty, read_only, status, order_index, attempt,
		       task_deadline, started_at, updated_at, finished_at, last_progress_at,
		       spec_json, result_json, artifact_ref, error_class, error_code, version
		FROM subagent_tasks WHERE batch_id = ? ORDER BY order_index ASC`, batchID)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list tasks: %w", err)
	}
	defer rows.Close()
	var out []SubagentTaskRecord
	for rows.Next() {
		task, err := scanTaskRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *task)
	}
	return out, rows.Err()
}
