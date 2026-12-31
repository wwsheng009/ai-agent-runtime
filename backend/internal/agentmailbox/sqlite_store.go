package agentmailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
)

// SQLiteStore is a durable, single-writer mailbox adapter. The schema is
// additive and intentionally independent from the execution ledger.
type SQLiteStore struct {
	db *sql.DB
}

var (
	_ Store             = (*SQLiteStore)(nil)
	_ TaskMessageReader = (*SQLiteStore)(nil)
)

// OpenSQLiteStore opens or creates a mailbox database at path.
func OpenSQLiteStore(path string) (*SQLiteStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("agentmailbox: sqlite path is required")
	}
	if err := ensureSQLiteParentDir(path); err != nil {
		return nil, fmt.Errorf("agentmailbox: create sqlite parent directory: %w", err)
	}
	db, err := sql.Open("sqlite3", sqliteMailboxDSN(path))
	if err != nil {
		return nil, fmt.Errorf("agentmailbox: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store := &SQLiteStore{db: db}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A sibling process can hold the file even during the first connection.
	// Retry only BUSY, within the same overall startup budget.
	if err := sqliteutil.RetryWriteTx(ctx, nil, store.ensureSchema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// ensureSQLiteParentDir creates the directory that owns a file-backed mailbox.
// Clean sessions do not necessarily have sessions/runtime/agent_mailbox yet;
// SQLite will not create intermediate directories itself.
func ensureSQLiteParentDir(path string) error {
	if path == ":memory:" {
		return nil
	}
	dataPath := path
	if strings.HasPrefix(dataPath, "file:") {
		dataPath = strings.TrimPrefix(dataPath, "file:")
	}
	if index := strings.IndexByte(dataPath, '?'); index >= 0 {
		dataPath = dataPath[:index]
	}
	dataPath = strings.TrimSpace(dataPath)
	if dataPath == "" || dataPath == ":memory:" {
		return nil
	}
	dir := filepath.Dir(dataPath)
	if dir == "" || dir == "." {
		return nil
	}
	return os.MkdirAll(dir, 0o755)
}

func sqliteMailboxDSN(path string) string {
	if path == ":memory:" {
		return "file::memory:?cache=shared&_txlock=immediate"
	}
	if strings.HasPrefix(path, "file:") {
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		return path + separator + "_txlock=immediate"
	}
	return "file:" + filepath.ToSlash(path) + "?_txlock=immediate&_pragma=busy_timeout(5000)"
}

// Bump when adding a migration. Older mailboxes have user_version=0.
const sqliteMailboxSchemaVersion = 1

func (s *SQLiteStore) ensureSchema(ctx context.Context) error {
	// This read also opens the connection. Do not replay DDL and individual
	// table_info probes on every startup of a shared, up-to-date mailbox.
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("agentmailbox: read schema version: %w", err)
	}
	if version >= sqliteMailboxSchemaVersion {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("agentmailbox: begin schema migration: %w", err)
	}
	defer tx.Rollback()
	// Another opener may have finished while we waited for the writer lock.
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("agentmailbox: recheck schema version: %w", err)
	}
	if version >= sqliteMailboxSchemaVersion {
		return nil
	}
	if err := migrateSQLiteMailbox(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, sqliteMailboxSchemaVersion)); err != nil {
		return fmt.Errorf("agentmailbox: set schema version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("agentmailbox: commit schema migration: %w", err)
	}
	return nil
}

func migrateSQLiteMailbox(ctx context.Context, tx *sql.Tx) error {
	const schema = `
CREATE TABLE IF NOT EXISTS agent_mailbox_messages (
	parent_session_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	message_id TEXT NOT NULL,
	origin_turn_id TEXT NOT NULL DEFAULT '',
	execution_generation INTEGER NOT NULL DEFAULT 0,
	task_id TEXT NOT NULL,
	child_id TEXT NOT NULL DEFAULT '',
	display_name TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	status TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	result_ref TEXT NOT NULL DEFAULT '',
	result_body TEXT NOT NULL DEFAULT '',
	partial INTEGER NOT NULL DEFAULT 0,
	error_class TEXT NOT NULL DEFAULT '',
	retryable INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, seq),
	UNIQUE (parent_session_id, message_id)
);
CREATE INDEX IF NOT EXISTS idx_agent_mailbox_messages_task
	ON agent_mailbox_messages(parent_session_id, task_id, seq);
CREATE TABLE IF NOT EXISTS agent_mailbox_cursors (
	parent_session_id TEXT NOT NULL,
	consumer TEXT NOT NULL,
	acked_seq INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, consumer)
);
CREATE TABLE IF NOT EXISTS agent_mailbox_high_water (
	parent_session_id TEXT PRIMARY KEY,
	high_water INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS agent_mailbox_purge_fences (
	parent_session_id TEXT PRIMARY KEY,
	state TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS agent_mailbox_outbox (
	message_id TEXT PRIMARY KEY,
	parent_session_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	next_attempt_at TEXT NULL,
	last_error TEXT NOT NULL DEFAULT '',
	published_at TEXT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_mailbox_outbox_due
	ON agent_mailbox_outbox(published_at, next_attempt_at, created_at);
CREATE TABLE IF NOT EXISTS agent_mailbox_required_tasks (
	parent_session_id TEXT NOT NULL,
	turn_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	registered_at TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, turn_id, task_id)
);
CREATE TABLE IF NOT EXISTS agent_mailbox_direct_terminals (
	parent_session_id TEXT NOT NULL,
	origin_turn_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	execution_generation INTEGER NOT NULL DEFAULT 1,
	message_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, origin_turn_id, task_id, execution_generation)
);
CREATE TABLE IF NOT EXISTS agent_mailbox_direct_close_intents (
	parent_session_id TEXT NOT NULL,
	origin_turn_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	execution_generation INTEGER NOT NULL DEFAULT 1,
	request_id TEXT NOT NULL,
	reason TEXT NOT NULL,
	phase TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	next_attempt_at TEXT NULL,
	last_error TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (parent_session_id, origin_turn_id, task_id, execution_generation)
);
CREATE INDEX IF NOT EXISTS idx_agent_mailbox_direct_close_task
	ON agent_mailbox_direct_close_intents(task_id);
CREATE TABLE IF NOT EXISTS agent_mailbox_direct_execution_bindings (
	parent_session_id TEXT NOT NULL,
	origin_turn_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	execution_generation INTEGER NOT NULL DEFAULT 1,
	registered_at TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, origin_turn_id, task_id, execution_generation)
);
`
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("agentmailbox: ensure schema: %w", err)
	}
	for _, column := range []struct {
		table, name, definition string
	}{
		{"agent_mailbox_messages", "execution_generation", "INTEGER NOT NULL DEFAULT 0"},
		{"agent_mailbox_direct_terminals", "execution_generation", "INTEGER NOT NULL DEFAULT 1"},
		{"agent_mailbox_direct_close_intents", "execution_generation", "INTEGER NOT NULL DEFAULT 1"},
		{"agent_mailbox_direct_execution_bindings", "execution_generation", "INTEGER NOT NULL DEFAULT 1"},
	} {
		if err := ensureSQLiteColumn(ctx, tx, column.table, column.name, column.definition); err != nil {
			return err
		}
	}
	if err := ensureDirectCloseRecoveryColumns(ctx, tx); err != nil {
		return err
	}
	if err := migrateSQLiteGenerationTables(ctx, tx); err != nil {
		return err
	}
	return ensureRequiredTaskWatchColumns(ctx, tx)
}

func ensureSQLiteColumn(ctx context.Context, tx *sql.Tx, table, column, definition string) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return fmt.Errorf("agentmailbox: inspect %s schema: %w", table, err)
	}
	found := false
	for rows.Next() {
		var cid int
		var name, columnType string
		var notNull, pk int
		var defaultValue interface{}
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("agentmailbox: scan %s schema: %w", table, err)
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("agentmailbox: close %s schema: %w", table, err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("agentmailbox: read %s schema: %w", table, err)
	}
	if found {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+definition); err != nil {
		return fmt.Errorf("agentmailbox: add %s.%s: %w", table, column, err)
	}
	return nil
}

// ensureMailboxSessionWritableTx is the write-side half of the purge
// admission protocol. PurgeSession keeps a committed tombstone after a
// destructive delete, so a delayed relay/worker cannot recreate rows for the
// deleted parent. The check must run inside the caller's write transaction;
// a check outside the transaction would leave a race between validation and
// the actual insert.
func ensureMailboxSessionWritableTx(ctx context.Context, tx *sql.Tx, parentSessionID string) error {
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil
	}
	var state string
	err := tx.QueryRowContext(ctx, `
SELECT state FROM agent_mailbox_purge_fences
WHERE parent_session_id = ?`, parentSessionID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("agentmailbox: inspect purge fence: %w", err)
	}
	return fmt.Errorf("%w: parent session %s has purge fence %s", ErrPurgeBlocked, parentSessionID, state)
}

func migrateSQLiteGenerationTables(ctx context.Context, tx *sql.Tx) error {
	if err := migrateSQLiteGenerationTable(
		ctx,
		tx,
		"agent_mailbox_direct_close_intents",
		[]string{"parent_session_id", "origin_turn_id", "task_id", "execution_generation"},
		`CREATE TABLE agent_mailbox_direct_close_intents_new (
			parent_session_id TEXT NOT NULL,
			origin_turn_id TEXT NOT NULL,
			task_id TEXT NOT NULL,
			execution_generation INTEGER NOT NULL DEFAULT 1,
			request_id TEXT NOT NULL,
			reason TEXT NOT NULL,
			phase TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_attempt_at TEXT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (parent_session_id, origin_turn_id, task_id, execution_generation)
		)`,
		`INSERT INTO agent_mailbox_direct_close_intents_new
			(parent_session_id, origin_turn_id, task_id, execution_generation, request_id, reason, phase, updated_at, attempts, next_attempt_at, last_error)
		 SELECT parent_session_id, origin_turn_id, task_id, COALESCE(execution_generation, 1),
			request_id, reason, phase, updated_at,
			COALESCE(attempts, 0), next_attempt_at, COALESCE(last_error, '')
		 FROM agent_mailbox_direct_close_intents`,
		false,
	); err != nil {
		return err
	}
	if err := migrateSQLiteGenerationTable(
		ctx,
		tx,
		"agent_mailbox_direct_terminals",
		[]string{"parent_session_id", "origin_turn_id", "task_id", "execution_generation"},
		`CREATE TABLE agent_mailbox_direct_terminals_new (
			parent_session_id TEXT NOT NULL,
			origin_turn_id TEXT NOT NULL,
			task_id TEXT NOT NULL,
			execution_generation INTEGER NOT NULL DEFAULT 1,
			message_id TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (parent_session_id, origin_turn_id, task_id, execution_generation)
		)`,
		`INSERT INTO agent_mailbox_direct_terminals_new
			(parent_session_id, origin_turn_id, task_id, execution_generation, message_id, payload_json)
		 SELECT parent_session_id, origin_turn_id, task_id, COALESCE(execution_generation, 1),
			message_id, payload_json
		 FROM agent_mailbox_direct_terminals`,
		true,
	); err != nil {
		return err
	}
	if err := migrateSQLiteGenerationTable(
		ctx,
		tx,
		"agent_mailbox_direct_execution_bindings",
		[]string{"parent_session_id", "origin_turn_id", "task_id", "execution_generation"},
		`CREATE TABLE agent_mailbox_direct_execution_bindings_new (
			parent_session_id TEXT NOT NULL,
			origin_turn_id TEXT NOT NULL,
			task_id TEXT NOT NULL,
			execution_generation INTEGER NOT NULL DEFAULT 1,
			registered_at TEXT NOT NULL,
			PRIMARY KEY (parent_session_id, origin_turn_id, task_id, execution_generation)
		)`,
		`INSERT INTO agent_mailbox_direct_execution_bindings_new
			(parent_session_id, origin_turn_id, task_id, execution_generation, registered_at)
		 SELECT parent_session_id, origin_turn_id, task_id, COALESCE(execution_generation, 1),
			registered_at
		 FROM agent_mailbox_direct_execution_bindings`,
		false,
	); err != nil {
		return err
	}
	return nil
}

func migrateSQLiteGenerationTable(
	ctx context.Context,
	tx *sql.Tx,
	table string,
	expectedPK []string,
	createSQL string,
	copySQL string,
	rebuildForCheck bool,
) error {
	needsRebuild, err := sqliteGenerationTableNeedsRebuild(ctx, tx, table, expectedPK, rebuildForCheck)
	if err != nil || !needsRebuild {
		return err
	}
	tempTable := table + "_new"
	if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+tempTable); err != nil {
		return fmt.Errorf("agentmailbox: clear %s generation migration table: %w", table, err)
	}
	if _, err := tx.ExecContext(ctx, createSQL); err != nil {
		return fmt.Errorf("agentmailbox: create %s generation migration table: %w", table, err)
	}
	if _, err := tx.ExecContext(ctx, copySQL); err != nil {
		return fmt.Errorf("agentmailbox: copy %s generation rows: %w", table, err)
	}
	if table == "agent_mailbox_direct_close_intents" {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_agent_mailbox_direct_close_task`); err != nil {
			return fmt.Errorf("agentmailbox: drop %s generation index: %w", table, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE `+table); err != nil {
		return fmt.Errorf("agentmailbox: drop old %s generation table: %w", table, err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE `+tempTable+` RENAME TO `+table); err != nil {
		return fmt.Errorf("agentmailbox: rename %s generation table: %w", table, err)
	}
	if table == "agent_mailbox_direct_close_intents" {
		if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_agent_mailbox_direct_close_task
			ON agent_mailbox_direct_close_intents(task_id)`); err != nil {
			return fmt.Errorf("agentmailbox: recreate %s generation index: %w", table, err)
		}
	}
	return nil
}

func sqliteGenerationTableNeedsRebuild(ctx context.Context, tx *sql.Tx, table string, expectedPK []string, rebuildForCheck bool) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, fmt.Errorf("agentmailbox: inspect %s generation table: %w", table, err)
	}
	var primaryKey []struct {
		order int
		name  string
	}
	for rows.Next() {
		var cid, pk int
		var name, columnType string
		var notNull int
		var defaultValue interface{}
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("agentmailbox: scan %s generation table: %w", table, err)
		}
		if pk > 0 {
			primaryKey = append(primaryKey, struct {
				order int
				name  string
			}{pk, name})
		}
	}
	if err := rows.Close(); err != nil {
		return false, fmt.Errorf("agentmailbox: close %s generation table: %w", table, err)
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("agentmailbox: read %s generation table: %w", table, err)
	}
	if len(primaryKey) == 0 {
		return false, nil
	}
	sort.Slice(primaryKey, func(i, j int) bool { return primaryKey[i].order < primaryKey[j].order })
	if len(primaryKey) != len(expectedPK) {
		return true, nil
	}
	for index, column := range expectedPK {
		if primaryKey[index].name != column {
			return true, nil
		}
	}
	if !rebuildForCheck {
		return false, nil
	}
	var createSQL string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&createSQL)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("agentmailbox: read %s generation table SQL: %w", table, err)
	}
	normalized := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(createSQL, " ", ""), "\n", ""))
	return strings.Contains(normalized, "CHECK(EXECUTION_GENERATION=1)"), nil
}

func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *SQLiteStore) Append(ctx context.Context, msg Message) (Message, bool, error) {
	if s == nil || s.db == nil {
		return Message{}, false, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return Message{}, false, err
	}
	normalized, err := msg.Normalize()
	if err != nil {
		return Message{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return Message{}, false, fmt.Errorf("agentmailbox: begin append: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureMailboxSessionWritableTx(ctx, tx, normalized.ParentSessionID); err != nil {
		return Message{}, false, err
	}

	existing, found, err := readMessageTx(ctx, tx, normalized.ParentSessionID, normalized.MessageID)
	if err != nil {
		return Message{}, false, err
	}
	if found {
		if !SameMessagePayload(existing, normalized) {
			return Message{}, false, ErrMessageConflict
		}
		return existing, false, nil
	}
	if normalized.Kind == KindProgress {
		var progressCount int
		if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM agent_mailbox_messages
WHERE parent_session_id = ? AND task_id = ? AND kind = ? AND origin_turn_id = ? AND execution_generation = ?`,
			normalized.ParentSessionID, normalized.TaskID, string(KindProgress), normalized.OriginTurnID, normalized.ExecutionGeneration).Scan(&progressCount); err != nil {
			return Message{}, false, fmt.Errorf("agentmailbox: count progress: %w", err)
		}
		if progressCount == 0 {
			var total int
			if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM agent_mailbox_messages WHERE parent_session_id = ?`,
				normalized.ParentSessionID).Scan(&total); err != nil {
				return Message{}, false, fmt.Errorf("agentmailbox: count messages: %w", err)
			}
			if total >= DefaultMaxMessagesPerParent {
				return Message{}, false, ErrMailboxFull
			}
		}
	}
	seq, err := nextHighWaterTx(ctx, tx, normalized.ParentSessionID)
	if err != nil {
		return Message{}, false, err
	}
	normalized.Seq = seq
	if normalized.Kind == KindProgress {
		if _, err := tx.ExecContext(ctx, `
DELETE FROM agent_mailbox_messages
WHERE parent_session_id = ? AND task_id = ? AND kind = ? AND seq < ? AND origin_turn_id = ? AND execution_generation = ?`,
			normalized.ParentSessionID, normalized.TaskID, string(KindProgress), normalized.Seq, normalized.OriginTurnID, normalized.ExecutionGeneration); err != nil {
			return Message{}, false, fmt.Errorf("agentmailbox: coalesce progress: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
	INSERT INTO agent_mailbox_messages
	(parent_session_id, seq, message_id, origin_turn_id, execution_generation, task_id, child_id, display_name,
	 kind, status, summary, result_ref, result_body, partial, error_class, retryable, created_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		normalized.ParentSessionID, normalized.Seq, normalized.MessageID, normalized.OriginTurnID,
		normalized.ExecutionGeneration, normalized.TaskID, normalized.ChildID, normalized.DisplayName, string(normalized.Kind),
		string(normalized.Status), normalized.Summary, normalized.ResultRef, normalized.ResultBody,
		boolInt(normalized.Partial), normalized.ErrorClass, boolInt(normalized.Retryable),
		formatMailboxTime(normalized.CreatedAt)); err != nil {
		return Message{}, false, fmt.Errorf("agentmailbox: insert message: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Message{}, false, fmt.Errorf("agentmailbox: commit message: %w", err)
	}
	return normalized, true, nil
}

func nextHighWaterTx(ctx context.Context, tx *sql.Tx, parentSessionID string) (int64, error) {
	high, err := readHighWaterTx(ctx, tx, parentSessionID)
	if err != nil {
		return 0, err
	}
	high++
	if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_mailbox_high_water (parent_session_id, high_water)
VALUES (?, ?)
ON CONFLICT(parent_session_id) DO UPDATE SET high_water = MAX(agent_mailbox_high_water.high_water, excluded.high_water)`,
		parentSessionID, high); err != nil {
		return 0, fmt.Errorf("agentmailbox: update high-water mark: %w", err)
	}
	return high, nil
}

func readHighWaterTx(ctx context.Context, tx *sql.Tx, parentSessionID string) (int64, error) {
	var high, last int64
	if err := tx.QueryRowContext(ctx, `
SELECT
	COALESCE((SELECT high_water FROM agent_mailbox_high_water WHERE parent_session_id = ?), 0),
	COALESCE((SELECT MAX(seq) FROM agent_mailbox_messages WHERE parent_session_id = ?), 0)`,
		parentSessionID, parentSessionID).Scan(&high, &last); err != nil {
		return 0, fmt.Errorf("agentmailbox: read high-water mark: %w", err)
	}
	// The message table is the durable allocation ledger. A high-water row can
	// lag after an older writer, a restored database, or a retention repair;
	// trusting the lower row both rejects a valid ack and would reuse a seq on
	// the next append. The effective high-water mark is always their maximum.
	if last > high {
		high = last
	}
	return high, nil
}

func (s *SQLiteStore) ReadAfter(ctx context.Context, parentSessionID, consumer string, afterSeq int64, limit int) ([]Message, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if _, err := normalizeConsumer(consumer); err != nil {
		return nil, err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil, nil
	}
	limit = NormalizeReadLimit(limit)
	tx, err := sqliteutil.BeginReadTx(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("agentmailbox: begin read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
	SELECT parent_session_id, seq, message_id, origin_turn_id, execution_generation, task_id, child_id, display_name,
	kind, status, summary, result_ref, result_body, partial, error_class, retryable, created_at
FROM agent_mailbox_messages
WHERE parent_session_id = ? AND seq > ?
ORDER BY seq ASC LIMIT ?`, parentSessionID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("agentmailbox: query messages: %w", err)
	}
	defer rows.Close()
	out := make([]Message, 0, limit)
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agentmailbox: read messages: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) ReadTaskMessages(ctx context.Context, parentSessionID string, taskIDs []string, limit int) ([]Message, error) {
	return s.ReadTaskMessagesBefore(ctx, parentSessionID, taskIDs, 0, limit)
}

func (s *SQLiteStore) ReadTaskMessagesBefore(ctx context.Context, parentSessionID string, taskIDs []string, beforeSeq int64, limit int) ([]Message, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" || len(taskIDs) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(taskIDs))
	normalizedIDs := make([]string, 0, len(taskIDs))
	for _, taskID := range taskIDs {
		taskID = trimSpace(taskID)
		if taskID == "" {
			continue
		}
		if _, ok := seen[taskID]; ok {
			continue
		}
		seen[taskID] = struct{}{}
		normalizedIDs = append(normalizedIDs, taskID)
	}
	if len(normalizedIDs) == 0 {
		return nil, nil
	}
	limit = NormalizeReadLimit(limit)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(normalizedIDs)), ",")
	beforeClause := ""
	if beforeSeq > 0 {
		beforeClause = " AND seq < ?"
	}
	query := `
	SELECT parent_session_id, seq, message_id, origin_turn_id, execution_generation, task_id, child_id, display_name,
	kind, status, summary, result_ref, result_body, partial, error_class, retryable, created_at
	FROM (
	SELECT parent_session_id, seq, message_id, origin_turn_id, execution_generation, task_id, child_id, display_name,
		kind, status, summary, result_ref, result_body, partial, error_class, retryable, created_at
	FROM agent_mailbox_messages
	WHERE parent_session_id = ? AND task_id IN (` + placeholders + `)` + beforeClause + `
	ORDER BY seq DESC LIMIT ?
)
ORDER BY seq ASC`
	args := make([]interface{}, 0, len(normalizedIDs)+2)
	args = append(args, parentSessionID)
	for _, taskID := range normalizedIDs {
		args = append(args, taskID)
	}
	if beforeSeq > 0 {
		args = append(args, beforeSeq)
	}
	args = append(args, limit)

	tx, err := sqliteutil.BeginReadTx(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("agentmailbox: begin task read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("agentmailbox: query task messages: %w", err)
	}
	defer rows.Close()
	out := make([]Message, 0, limit)
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agentmailbox: read task messages: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) Ack(ctx context.Context, parentSessionID, consumer string, seq int64) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	consumer, err := normalizeConsumer(consumer)
	if err != nil {
		return err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil
	}
	if seq < 0 {
		return ErrAckBeyondHighMark
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("agentmailbox: begin ack: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	high, err := readHighWaterTx(ctx, tx, parentSessionID)
	if err != nil {
		return fmt.Errorf("agentmailbox: read ack high-water mark: %w", err)
	}
	if seq > high {
		return ErrAckBeyondHighMark
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_mailbox_cursors (parent_session_id, consumer, acked_seq, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(parent_session_id, consumer) DO UPDATE SET
	acked_seq = excluded.acked_seq,
	updated_at = excluded.updated_at
WHERE excluded.acked_seq > agent_mailbox_cursors.acked_seq`,
		parentSessionID, consumer, seq, formatMailboxTime(time.Now().UTC())); err != nil {
		return fmt.Errorf("agentmailbox: update cursor: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("agentmailbox: commit ack: %w", err)
	}
	return nil
}

func (s *SQLiteStore) Cursor(ctx context.Context, parentSessionID, consumer string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	consumer, err := normalizeConsumer(consumer)
	if err != nil {
		return 0, err
	}
	var seq int64
	err = s.db.QueryRowContext(ctx, `SELECT acked_seq FROM agent_mailbox_cursors WHERE parent_session_id = ? AND consumer = ?`,
		trimSpace(parentSessionID), consumer).Scan(&seq)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("agentmailbox: read cursor: %w", err)
	}
	return seq, nil
}

func (s *SQLiteStore) HighWater(ctx context.Context, parentSessionID string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	parentSessionID = trimSpace(parentSessionID)
	var high int64
	err := s.db.QueryRowContext(ctx, `
SELECT high_water FROM agent_mailbox_high_water WHERE parent_session_id = ?`,
		parentSessionID).Scan(&high)
	if err != nil && err != sql.ErrNoRows {
		return 0, fmt.Errorf("agentmailbox: read high-water mark: %w", err)
	}
	var last int64
	if err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(MAX(seq), 0) FROM agent_mailbox_messages WHERE parent_session_id = ?`,
		parentSessionID).Scan(&last); err != nil {
		return 0, fmt.Errorf("agentmailbox: read message high-water mark: %w", err)
	}
	if last > high {
		high = last
	}
	return high, nil
}

func readMessageTx(ctx context.Context, tx *sql.Tx, parentSessionID, messageID string) (Message, bool, error) {
	row := tx.QueryRowContext(ctx, `
	SELECT parent_session_id, seq, message_id, origin_turn_id, execution_generation, task_id, child_id, display_name,
	kind, status, summary, result_ref, result_body, partial, error_class, retryable, created_at
FROM agent_mailbox_messages
WHERE parent_session_id = ? AND message_id = ?`, parentSessionID, messageID)
	msg, err := scanMessage(row)
	if err == sql.ErrNoRows {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, err
	}
	return msg, true, nil
}

type mailboxScanner interface {
	Scan(dest ...any) error
}

func scanMessage(scanner mailboxScanner) (Message, error) {
	var (
		msg       Message
		kind      string
		status    string
		partial   int
		retryable int
		createdAt string
	)
	if err := scanner.Scan(
		&msg.ParentSessionID, &msg.Seq, &msg.MessageID, &msg.OriginTurnID, &msg.ExecutionGeneration, &msg.TaskID,
		&msg.ChildID, &msg.DisplayName, &kind, &status, &msg.Summary, &msg.ResultRef,
		&msg.ResultBody, &partial, &msg.ErrorClass, &retryable, &createdAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return Message{}, err
		}
		return Message{}, fmt.Errorf("agentmailbox: scan message: %w", err)
	}
	msg.Kind = Kind(kind)
	msg.Status = Status(status)
	msg.Partial = partial != 0
	msg.Retryable = retryable != 0
	parsed, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return Message{}, fmt.Errorf("agentmailbox: parse created_at: %w", err)
	}
	msg.CreatedAt = parsed.UTC()
	return msg, nil
}

func formatMailboxTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
