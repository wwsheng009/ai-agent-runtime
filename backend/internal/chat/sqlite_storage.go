package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/planmode"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
)

// SQLiteSessionStorage keeps the immutable transcript separate from the
// bounded prompt projection. Normal Load calls only materialize the projection.
//
// Schema evolution uses PRAGMA user_version so already-migrated databases skip
// CREATE TABLE / ALTER TABLE inspection on every chat start. Bump
// sqliteSessionSchemaVersion whenever the on-disk schema shape changes.
// v2: session_messages.identity_hash（role+content 身份指纹 + 索引），支撑
// checkpoint 投影重建的 O(1) 快速路径（P0-3）。
// v3: sessions 清理谓词索引（expires_at,id）/（updated_at,id）。没有索引时
// Cleanup 退化为全表扫描 + 临时 B 树排序，在 WASM SQLite 上会长时间占满
// 单连接；更糟的是“选得出、删不掉”的脏行会让循环无限重扫（见 Cleanup 注释）。
// v8: persist compact refresh intents with the replacement projection.
// v9: independently retry checkpoint and fact delivery after a crash.
const sqliteSessionSchemaVersion = 9

// v10 is opt-in for fresh stores only. A v9 reader cannot resolve references.
const sqlitePromptRefVersion = 10

// sqliteSessionSelectColumns is the metadata projection used by session reads.
// last_activity_at is derived from the newest canonical message instead of
// sessions.updated_at: the latter is a row-maintenance timestamp (idle sweep,
// metadata sync, TTL bookkeeping) and must not drive user-visible recency.
const sqliteSessionSelectColumns = `id, user_id, session_generation, state, title, title_source, summary, message_count,
	head_offset, tags_json, metadata_json, created_at, updated_at, expires_at,
	(SELECT m.created_at
	   FROM session_messages m
	  WHERE m.session_id = sessions.id
	    AND LOWER(TRIM(COALESCE(m.role, ''))) <> 'system'
	  ORDER BY m.seq DESC
	  LIMIT 1) AS last_activity_at`

type SQLiteSessionStorage struct {
	db              *sql.DB
	cfg             PersistentSessionStorageConfig
	promptRefSchema bool

	// 只读查询连接池（WAL 读并发，见 sqlite_storage_read_pool.go）。
	// readPoolDegraded=true 表示读池已降级/未启用：所有读回落写池 s.db。
	readPoolMu       sync.Mutex
	readDB           *sql.DB
	readPoolOpen     bool
	readPoolDegraded bool
	// readDSN 仅供测试注入非法 DSN 以验证降级路径，生产恒为空。
	readDSN string

	snapshotMu      sync.Mutex
	snapshotDB      *sql.DB
	snapshotOpenErr error
	snapshotStats   sessionSnapshotCounters
	// snapshotDSNOverride 仅供测试注入非法 DSN 以验证降级路径，生产恒为空。
	snapshotDSNOverride string
	// snapshotAfterCopyHook 仅供测试注入复制后故障以验证一致性门禁，生产恒为 nil。
	snapshotAfterCopyHook func(context.Context, *sql.Conn, string)
	// memoryPurgeRequired is changed by runtime wiring and snapshotted into
	// session_purge_journal when a fence is created.
	memoryPurgeRequired atomic.Bool

	// checkpoint 投影重建的归因计数（P0-3 步骤 0）：见 CanonicalRebuildStats。
	canonicalFullLoads      atomic.Int64
	canonicalFastProofs     atomic.Int64
	canonicalBackfilledRows atomic.Int64
	// canonicalFastAppendStarts 统计 canonical append 起点由 identity_hash
	// 点查快路径直接证明、因而跳过完整 tail 读取/解码的次数。
	canonicalFastAppendStarts atomic.Int64
	// canonicalBoundedRebuilds 统计「以已存投影为基线、只追加缺失尾部」的次数。
	// 这些 checkpoint 保住了压缩边界，没有解码整段 canonical。
	canonicalBoundedRebuilds atomic.Int64
	// canonicalBoundedFallbacks 统计投影与 canonical 尾部无法对齐、因而保留
	// 原投影（不追加）的次数：模型视图可能落后，但压缩摘要不会被冲掉。
	canonicalBoundedFallbacks atomic.Int64
	// forceLegacyProjectionRebuild 仅供测试/基准注入：跳过 identity_hash 快速
	// 路径，强制 default 分支走全量 canonical 解码，用于 A/B 对比与差分验证。
	forceLegacyProjectionRebuild bool
}

type encodedSessionMessage struct {
	message types.Message
	payload []byte
	size    int
}

type promptProjectionRow struct {
	position int
	encoded  encodedSessionMessage
}

type artifactWriteTracker struct {
	paths []string
}

type artifactWriteTrackerContextKey struct{}

func (s *SQLiteSessionStorage) beginWriteTx(ctx context.Context) (context.Context, *sql.Tx, *artifactWriteTracker, error) {
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return ctx, nil, nil, err
	}
	tracker := &artifactWriteTracker{}
	return context.WithValue(ctx, artifactWriteTrackerContextKey{}, tracker), tx, tracker, nil
}

func trackCreatedArtifact(ctx context.Context, relativePath string) {
	tracker, _ := ctx.Value(artifactWriteTrackerContextKey{}).(*artifactWriteTracker)
	if tracker != nil && relativePath != "" {
		tracker.paths = append(tracker.paths, relativePath)
	}
}

func (s *SQLiteSessionStorage) rollbackWriteTx(tx *sql.Tx, tracker *artifactWriteTracker) {
	if tx != nil {
		_ = tx.Rollback()
	}
	if tracker == nil {
		return
	}
	baseDir := s.cfg.Dir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Dir(s.cfg.Path)
	}
	artifactRoot := filepath.Join(baseDir, "session-artifacts")
	for _, relativePath := range tracker.paths {
		target := filepath.Join(baseDir, relativePath)
		if pathWithin(artifactRoot, target) {
			_ = os.Remove(target)
		}
	}
}

func NewSQLiteSessionStorage(cfg PersistentSessionStorageConfig) (*SQLiteSessionStorage, error) {
	return NewSQLiteSessionStorageContext(context.Background(), cfg)
}

// NewSQLiteSessionStorageContext opens the sqlite session store, honoring ctx
// while acquiring the database. A concurrent aicli/runtime-server process can
// hold the write lock for longer than busy_timeout; without a cancellable
// open, a request whose ctx expires would still block for the full retry
// sequence (sqliteLockRetries x backoff, ~15s+) on a shared database.
func NewSQLiteSessionStorageContext(ctx context.Context, cfg PersistentSessionStorageConfig) (*SQLiteSessionStorage, error) {
	cfg = normalizePersistentSessionStorageConfig(cfg)
	if strings.TrimSpace(cfg.Path) == "" {
		return nil, fmt.Errorf("sqlite session storage path cannot be empty")
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
		return nil, fmt.Errorf("create sqlite session directory: %w", err)
	}
	store, err := openSQLiteSessionStorageDB(cfg)
	if err != nil {
		return nil, fmt.Errorf("open sqlite session storage %s: %w", cfg.Path, err)
	}
	store, err = openSQLiteSessionStorageWithLockRetry(ctx, store)
	if err != nil {
		return nil, fmt.Errorf("open sqlite session storage %s: %w", cfg.Path, err)
	}
	if cfg.ImportLegacyJSON {
		if err := store.importLegacyJSONFiles(ctx); err != nil {
			_ = store.db.Close()
			return nil, err
		}
	}
	return store, nil
}

// openSQLiteSessionStorageDB opens a single-connection sql.DB handle for the
// session history database. The single connection guarantees that connection
// scoped PRAGMAs (busy_timeout, ...) applied in init apply to every query.
func openSQLiteSessionStorageDB(cfg PersistentSessionStorageConfig) (*SQLiteSessionStorage, error) {
	// 打开前对账 -wal/-shm：主库被带外替换或 WAL 被截断后，残留的陈旧 -shm
	// 会被 SQLite 采信为权威 wal-index，首次写入即可能撕裂 B 树（见
	// internal/sqliteutil 的 ReconcileOrphanedSidecars 文档）。删除失败说明
	// sidecar 仍被活跃会话映射，属于正常形态。
	if _, err := sqliteutil.ReconcileOrphanedSidecarsDSN(cfg.Path); err != nil {
		logpkg.Debugf("[session-storage] reconcile sidecars failed: %v", err)
	}
	db, err := sql.Open("sqlite3", cfg.Path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return &SQLiteSessionStorage{db: db, cfg: cfg}, nil
}

// openSQLiteSessionStorageWithLockRetry runs init, retrying transient
// "database is locked" failures with backoff. A concurrent aicli/runtime
// process can hold the write lock longer than busy_timeout (migration, large
// session flush, WAL checkpoint); without retry this makes a whole
// startup fail. A failed connection is replaced with a fresh one per attempt.
func openSQLiteSessionStorageWithLockRetry(ctx context.Context, store *SQLiteSessionStorage) (*SQLiteSessionStorage, error) {
	var lastLockErr error
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			// 等待数据库锁释放时打日志：并发 aicli/runtime-server 进程
			// 可能长时间持有写锁（迁移、大会话 flush、checkpoint），
			// 没有日志时加载会表现为“长时间无响应”且无从定位。
			if s := logpkg.S(); s != nil {
				s.Infof("[sqlite-lock] session storage locked, retrying open (attempt %d/%d, wait %v) path=%s error=%v",
					attempt, sqliteLockRetries, sqliteLockRetryWait(attempt-1), store.cfg.Path, lastLockErr)
			}
			select {
			case <-time.After(sqliteLockRetryWait(attempt - 1)):
			case <-ctx.Done():
				_ = store.db.Close()
				return store, ctx.Err()
			}
		}
		if err := store.init(ctx); err == nil {
			return store, nil
		} else if ctx.Err() != nil {
			// ctx 已过期（例如请求级 5s deadline）：立即退出，不再占用
			// 重试窗口，让上层把超时翻译成明确的 503 而非无限挂起。
			_ = store.db.Close()
			return store, ctx.Err()
		} else if !isSQLiteLockedError(err) || attempt >= sqliteLockRetries {
			_ = store.db.Close()
			return store, err
		} else {
			lastLockErr = err
		}
		reopened, err := openSQLiteSessionStorageDB(store.cfg)
		if err != nil {
			_ = store.db.Close()
			return store, err
		}
		_ = store.db.Close()
		store = reopened
	}
}

func (s *SQLiteSessionStorage) Dir() string {
	if s == nil {
		return ""
	}
	return s.cfg.Dir
}

func (s *SQLiteSessionStorage) Path() string {
	if s == nil {
		return ""
	}
	return s.cfg.Path
}

// Snapshot creates a compact, transactionally consistent database image.
// VACUUM INTO includes committed WAL contents without loading the database into
// Go memory, which makes it suitable for live debug exports.
//
// P2.13：走专用快照连接池与有界超时；destination 以 O_EXCL 预留，失败只清理
// 本次自建文件。VACUUM INTO 要求目标不存在，因此预留后立即删除空文件，再由
// SQLite 创建（归属权凭据仍用于失败清理）。
func (s *SQLiteSessionStorage) Snapshot(ctx context.Context, destinationPath string) (err error) {
	if s == nil || s.db == nil {
		return fmt.Errorf("sqlite session storage is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.cfg.SessionSnapshotTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.cfg.SessionSnapshotTimeout)
		defer cancel()
	}
	start := time.Now()
	destination, err := reserveSnapshotDestination(destinationPath)
	if err != nil {
		s.recordSnapshotResult("", start, false, "", nil, err)
		return err
	}
	committed := false
	degraded := false
	defer func() {
		if !committed {
			destination.removeIfOwned()
		}
		s.recordSnapshotResult("", start, degraded, destination.path, nil, err)
	}()
	sourcePath, err := filepath.Abs(s.cfg.Path)
	if err != nil {
		return fmt.Errorf("resolve sqlite session storage path: %w", err)
	}
	if strings.EqualFold(filepath.Clean(sourcePath), filepath.Clean(destination.path)) {
		return fmt.Errorf("sqlite snapshot destination must differ from source")
	}
	// VACUUM INTO 的目标必须不存在：释放预留文件，归属权仍属于本次调用。
	if err := os.Remove(destination.path); err != nil {
		return fmt.Errorf("prepare sqlite snapshot destination: %w", err)
	}
	var connection *sql.Conn
	connection, degraded, err = s.snapshotConnection(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()
	if _, err := connection.ExecContext(ctx, "VACUUM INTO ?", destination.path); err != nil {
		return fmt.Errorf("create sqlite session snapshot: %w", err)
	}
	committed = true
	return nil
}

// SnapshotSession writes a database containing only the requested session.
// A dedicated connection and read transaction keep the three copied tables at
// one committed source revision without materializing rows in Go memory.
//
// P2.13 加固：专用快照池（失败降级主池并计数）、全程 deadline、O_EXCL
// 归属权、容量预检、复制后行数/字节一致性校验、user_version 复制与结构化
// 遥测。事务不变量（D6/F8）：本事务只读 main、只写 snapshot.*；禁止在此
// 事务内写主库，也不能用 PRAGMA query_only 代替（会禁止写 destination）。
func (s *SQLiteSessionStorage) SnapshotSession(ctx context.Context, sessionID, destinationPath string) (err error) {
	if s == nil || s.db == nil {
		return fmt.Errorf("sqlite session storage is closed")
	}
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return ErrInvalidSession
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.cfg.SessionSnapshotTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.cfg.SessionSnapshotTimeout)
		defer cancel()
	}
	start := time.Now()
	destination, err := reserveSnapshotDestination(destinationPath)
	if err != nil {
		s.recordSnapshotResult(sessionID, start, false, "", nil, err)
		return err
	}
	committed := false
	degraded := false
	var consistency snapshotConsistency
	defer func() {
		if !committed {
			destination.removeIfOwned()
		}
		s.recordSnapshotResult(sessionID, start, degraded, destination.path, &consistency, err)
	}()
	var connection *sql.Conn
	connection, degraded, err = s.snapshotConnection(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()
	if err := s.preflightSnapshotSize(ctx, connection, sessionID); err != nil {
		return err
	}
	attached := false
	cleanupCtx, cancelCleanup := snapshotCleanupContext()
	defer cancelCleanup()
	defer func() {
		if attached {
			_, _ = connection.ExecContext(cleanupCtx, "ROLLBACK")
			_, _ = connection.ExecContext(cleanupCtx, "DETACH DATABASE snapshot")
		}
	}()
	if _, err := connection.ExecContext(ctx, "ATTACH DATABASE ? AS snapshot", destination.path); err != nil {
		return fmt.Errorf("attach sqlite session snapshot: %w", err)
	}
	attached = true
	if _, err := connection.ExecContext(ctx, "BEGIN"); err != nil {
		return fmt.Errorf("begin sqlite session snapshot: %w", err)
	}
	var exists int
	if err := connection.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return ErrSessionNotFound
		}
		return fmt.Errorf("check snapshotted session: %w", err)
	}
	if _, err := connection.ExecContext(ctx, sqliteSessionSnapshotSchema); err != nil {
		return fmt.Errorf("create sqlite session snapshot schema: %w", err)
	}
	if err := s.copySQLiteSessionSnapshot(ctx, connection, sessionID); err != nil {
		return err
	}
	if s.snapshotAfterCopyHook != nil {
		s.snapshotAfterCopyHook(ctx, connection, sessionID)
	}
	if consistency, err = verifySQLiteSessionSnapshot(ctx, connection, sessionID); err != nil {
		return err
	}
	if err := copyMainUserVersionToSnapshot(ctx, connection); err != nil {
		return err
	}
	if _, err := connection.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit sqlite session snapshot: %w", err)
	}
	committed = true
	if _, err := connection.ExecContext(ctx, "DETACH DATABASE snapshot"); err != nil {
		return fmt.Errorf("detach sqlite session snapshot: %w", err)
	}
	attached = false
	return nil
}

func (s *SQLiteSessionStorage) CloseStorage() error {
	if s == nil || s.db == nil {
		return nil
	}
	// 先关快照池：其读事务会阻止主库的 TRUNCATE checkpoint 越过它
	// （P2.13/D7、审查 R6），且快照池只服务快照，关闭无副作用。
	s.closeSnapshotPool()
	// 再关读池：读池连接同样是 WAL 读者，不释放会让下面的 TRUNCATE
	// checkpoint 拿不到独占窗口（与快照池同一理由）。
	s.closeReadPool()
	if runtimeJournalUsesWAL() {
		ctx, cancel := context.WithTimeout(context.Background(), s.cfg.BusyTimeout)
		defer cancel()
		// 关闭路径只做 PASSIVE checkpoint：冲刷 WAL 但不申请独占、不截断
		// wal-index。TRUNCATE（“关库即截断 WAL”）没有持久性收益，却是驱动层
		// 并发缺陷的高发点，已整体移除。
		// 关闭路径上用短 busy_timeout，避免为了一次 checkpoint 等待整个写锁预算。
		shortWait := s.cfg.BusyTimeout
		if shortWait > time.Second {
			shortWait = time.Second
		}
		if shortWait > 0 {
			_, _ = s.db.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout=%d", shortWait.Milliseconds()))
		}
		var busy, logFrames, checkpointed int
		// PASSIVE 返回 (busy, log, checkpointed)：读者未释放时 busy=1（不算故障，
		// 只是没能推进到最新帧），计数供排障。
		if err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
			s.snapshotStats.checkpointBlocked.Add(1)
		} else if busy != 0 {
			s.snapshotStats.checkpointBlocked.Add(1)
		}
	}
	closeErr := s.db.Close()
	if closeErr != nil {
		return closeErr
	}
	return nil
}

func (s *SQLiteSessionStorage) userVersion(ctx context.Context) (int, error) {
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read sqlite session schema version: %w", err)
	}
	return version, nil
}

func (s *SQLiteSessionStorage) init(ctx context.Context) error {
	// busy_timeout must be set before any other PRAGMA/query so a concurrent
	// aicli process holding the write lock does not fail the open path.
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout=%d", s.cfg.BusyTimeout.Milliseconds())); err != nil {
		return fmt.Errorf("configure sqlite session storage: %w", err)
	}
	version, err := s.userVersion(ctx)
	if err != nil {
		return err
	}
	// Fast path: already-migrated DBs only need per-connection PRAGMAs.
	// Skip durable one-time settings (auto_vacuum / journal_mode / wal limits)
	// that are already persisted on the database file.
	if version > sqlitePromptRefVersion {
		return fmt.Errorf("unsupported sqlite session schema version %d", version)
	}
	if version >= sqliteSessionSchemaVersion {
		s.promptRefSchema = version == sqlitePromptRefVersion
		if err := s.applyConnectionPRAGMAs(ctx); err != nil {
			return err
		}
		return nil
	}
	if err := s.applyBootstrapPRAGMAs(ctx); err != nil {
		return err
	}
	fresh := false
	if version == 0 && s.cfg.WritePromptReferences {
		if err := s.db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM sqlite_master)`).Scan(&fresh); err != nil {
			return fmt.Errorf("check empty session database: %w", err)
		}
	}
	if err := s.migrateSchema(ctx); err != nil {
		return err
	}
	return s.finalizeSessionSchema(ctx, fresh)
}

func (s *SQLiteSessionStorage) applyConnectionPRAGMAs(ctx context.Context) error {
	pragmas := []string{
		"PRAGMA synchronous=NORMAL",
		fmt.Sprintf("PRAGMA busy_timeout=%d", s.cfg.BusyTimeout.Milliseconds()),
		fmt.Sprintf("PRAGMA cache_size=-%d", s.cfg.SQLiteCacheKiB),
		"PRAGMA temp_store=FILE",
		// Keep mmap disabled by default so large session DBs do not pin hundreds
		// of MB of virtual address space into every short-lived aicli process.
		"PRAGMA mmap_size=0",
		"PRAGMA foreign_keys=ON",
	}
	return execSQLitePRAGMAs(ctx, s.db, pragmas)
}

func (s *SQLiteSessionStorage) applyBootstrapPRAGMAs(ctx context.Context) error {
	// Full setup used for first open / schema migration. Durable settings are
	// persisted on the file; subsequent opens use applyConnectionPRAGMAs.
	//
	// 不再设置 auto_vacuum：在线页回收（incremental_vacuum）会移动页并重写
	// ptrmap，是异常退出/并发写后 ptrmap、freelist 错乱的高风险来源；文件空间
	// 回收改为离线 compaction（独占访问时手动 VACUUM）。win7compat 构建下
	// journal_mode 退回回滚日志（见 sqlite_journal_policy_win7.go）。
	pragmas := []string{
		"PRAGMA journal_mode=" + runtimeJournalMode(),
		"PRAGMA synchronous=NORMAL",
		fmt.Sprintf("PRAGMA busy_timeout=%d", s.cfg.BusyTimeout.Milliseconds()),
		fmt.Sprintf("PRAGMA cache_size=-%d", s.cfg.SQLiteCacheKiB),
		"PRAGMA temp_store=FILE",
		"PRAGMA mmap_size=0",
		"PRAGMA foreign_keys=ON",
	}
	if runtimeJournalUsesWAL() {
		pragmas = append(pragmas,
			"PRAGMA wal_autocheckpoint=256",
			"PRAGMA journal_size_limit=16777216",
		)
	}
	return execSQLitePRAGMAs(ctx, s.db, pragmas)
}

func execSQLitePRAGMAs(ctx context.Context, db *sql.DB, pragmas []string) error {
	for _, statement := range pragmas {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("configure sqlite session storage: %w", err)
		}
	}
	return nil
}

func (s *SQLiteSessionStorage) migrateSchema(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, sqliteSessionSchema)
	if err != nil {
		return fmt.Errorf("initialize sqlite session storage: %w", err)
	}
	columns := []struct {
		name       string
		definition string
	}{
		{name: "preview_json", definition: "BLOB"},
		{name: "role", definition: "TEXT NOT NULL DEFAULT ''"},
		{name: "tool_call_count", definition: "INTEGER NOT NULL DEFAULT -1"},
		{name: "tool_result", definition: "INTEGER NOT NULL DEFAULT -1"},
		{name: "content_part_count", definition: "INTEGER NOT NULL DEFAULT -1"},
		// v2：role+content 身份指纹（惰性回填），用于跳过投影重建的全量解码。
		{name: "identity_hash", definition: "BLOB"},
		// v4: turn identity supports exact terminal capture ranges.
		{name: "turn_id", definition: "TEXT NOT NULL DEFAULT ''"},
	}
	for _, column := range columns {
		if err := ensureSQLiteColumn(ctx, s.db, "session_messages", column.name, column.definition); err != nil {
			return err
		}
	}
	// v5: deletion fence prevents new canonical turns/receipts while a
	// cross-store purge is being drained. These columns belong to sessions,
	// not session_messages; keep them separate so v4 databases migrate cleanly.
	for _, column := range []struct {
		name       string
		definition string
	}{
		{name: "purge_state", definition: "TEXT NOT NULL DEFAULT 'active'"},
		{name: "delete_generation", definition: "INTEGER NOT NULL DEFAULT 0"},
		{name: "session_generation", definition: "INTEGER NOT NULL DEFAULT 0"},
		{name: "purge_generation", definition: "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := ensureSQLiteColumn(ctx, s.db, "sessions", column.name, column.definition); err != nil {
			return err
		}
	}
	// v7 separates the canonical incarnation from its deletion token. Legacy
	// delete_generation values represented both; preserve them as the best
	// available incarnation value while the journal's generation remains the
	// compatibility purge-generation value.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE sessions
		SET session_generation = CASE
			WHEN session_generation > 0 THEN session_generation
			WHEN delete_generation > 0 THEN delete_generation
			ELSE 1
		END;
	`); err != nil {
		return fmt.Errorf("backfill canonical session generations: %w", err)
	}
	// identity_hash 的等值查找（新消息判定）必须走索引：否则每次 checkpoint
	// 退化为对全会话行数的扫描。
	if _, err := s.db.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_session_messages_identity
		ON session_messages(session_id, identity_hash)
	`); err != nil {
		return fmt.Errorf("create session_messages identity index: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_session_messages_turn
		ON session_messages(session_id, turn_id, seq)
	`); err != nil {
		return fmt.Errorf("create session_messages turn index: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS session_canonical_revisions (
			session_id TEXT PRIMARY KEY,
			revision INTEGER NOT NULL DEFAULT 1
		);
	CREATE TABLE IF NOT EXISTS session_compact_refresh_outbox (
		operation_id TEXT PRIMARY KEY,
		project_key TEXT NOT NULL,
		user_id TEXT NOT NULL,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		session_generation INTEGER NOT NULL,
		phase TEXT NOT NULL,
		reason TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_compact_refresh_destination
		ON session_compact_refresh_outbox(project_key, user_id);
	CREATE INDEX IF NOT EXISTS idx_compact_refresh_session
		ON session_compact_refresh_outbox(session_id);
	CREATE TABLE IF NOT EXISTS session_compact_ledger_outbox (
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		session_generation INTEGER NOT NULL,
		user_id TEXT NOT NULL,
		operation_id TEXT NOT NULL,
		destination TEXT NOT NULL,
		payload BLOB NOT NULL,
		PRIMARY KEY (session_id, session_generation, operation_id)
	);
	CREATE TABLE IF NOT EXISTS session_turn_capture_receipts (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			session_generation INTEGER NOT NULL DEFAULT 0,
			turn_id TEXT NOT NULL,
			message_seq_start INTEGER NOT NULL,
			message_seq_end INTEGER NOT NULL,
			canonical_revision INTEGER NOT NULL,
			range_hash TEXT NOT NULL,
			trace_id TEXT NOT NULL DEFAULT '',
			user_message_id TEXT NOT NULL DEFAULT '',
			assistant_message_id TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL DEFAULT 'success',
			steps INTEGER NOT NULL DEFAULT 0,
			usage_json TEXT NOT NULL DEFAULT '{}',
			state TEXT NOT NULL DEFAULT 'captured',
			created_at TEXT NOT NULL,
			materialized_at TEXT,
			last_error TEXT,
			attempt_count INTEGER NOT NULL DEFAULT 0,
			retry_at TEXT,
			UNIQUE(session_id, turn_id, canonical_revision, range_hash)
		);
		CREATE INDEX IF NOT EXISTS idx_session_capture_receipts_pending
			ON session_turn_capture_receipts(state, retry_at, created_at);
		CREATE INDEX IF NOT EXISTS idx_session_capture_receipts_session
			ON session_turn_capture_receipts(session_id, turn_id, canonical_revision);
	`); err != nil {
		return fmt.Errorf("create turn capture receipt schema: %w", err)
	}
	if err := ensureSQLiteColumn(ctx, s.db, "session_turn_capture_receipts",
		"session_generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE session_turn_capture_receipts
		SET session_generation = (
			SELECT session_generation FROM sessions
			WHERE sessions.id = session_turn_capture_receipts.session_id
		)
		WHERE session_generation <= 0
		  AND EXISTS (SELECT 1 FROM sessions
		              WHERE sessions.id = session_turn_capture_receipts.session_id);
	`); err != nil {
		return fmt.Errorf("backfill capture receipt session generations: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS session_purge_journal (
			session_id TEXT PRIMARY KEY,
			generation INTEGER NOT NULL,
			session_generation INTEGER NOT NULL DEFAULT 0,
			purge_generation INTEGER NOT NULL DEFAULT 0,
			reason TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'draining',
			memory_required INTEGER NOT NULL DEFAULT 0,
			memory_ack_generation INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_session_purge_journal_pending
			ON session_purge_journal(state, updated_at);
		CREATE TRIGGER IF NOT EXISTS trg_session_messages_reject_purging_insert
		BEFORE INSERT ON session_messages
		WHEN COALESCE((SELECT purge_state FROM sessions WHERE id = NEW.session_id), 'active') <> 'active'
		BEGIN
			SELECT RAISE(ABORT, 'session is fenced for deletion');
		END;
		CREATE TRIGGER IF NOT EXISTS trg_session_prompt_reject_purging_insert
		BEFORE INSERT ON session_prompt_messages
		WHEN COALESCE((SELECT purge_state FROM sessions WHERE id = NEW.session_id), 'active') <> 'active'
		BEGIN
			SELECT RAISE(ABORT, 'session is fenced for deletion');
		END;
		CREATE TRIGGER IF NOT EXISTS trg_session_capture_reject_purging_insert
		BEFORE INSERT ON session_turn_capture_receipts
		WHEN COALESCE((SELECT purge_state FROM sessions WHERE id = NEW.session_id), 'active') <> 'active'
		BEGIN
			SELECT RAISE(ABORT, 'session is fenced for deletion');
		END;
	`); err != nil {
		return fmt.Errorf("create session purge fence schema: %w", err)
	}
	if err := ensureSQLiteColumn(ctx, s.db, "session_purge_journal",
		"session_generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := ensureSQLiteColumn(ctx, s.db, "session_purge_journal",
		"purge_generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE session_purge_journal
		SET session_generation = CASE
			WHEN session_generation > 0 THEN session_generation
			WHEN generation > 0 THEN generation
			ELSE 1
		END,
		purge_generation = CASE
			WHEN purge_generation > 0 THEN purge_generation
			WHEN generation > 0 THEN generation
			ELSE 1
		END,
		state = CASE WHEN state = 'complete' THEN 'purged' ELSE state END
		WHERE session_generation <= 0 OR state = 'complete';
	`); err != nil {
		return fmt.Errorf("backfill session purge journal generations: %w", err)
	}
	return nil
}

const sqliteSessionSchema = `
CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    state TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    title_source TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    message_count INTEGER NOT NULL DEFAULT 0,
    head_offset INTEGER NOT NULL DEFAULT 0,
    tags_json BLOB NOT NULL DEFAULT '[]',
    metadata_json BLOB NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    expires_at TEXT,
    purge_state TEXT NOT NULL DEFAULT 'active',
    delete_generation INTEGER NOT NULL DEFAULT 0,
    session_generation INTEGER NOT NULL DEFAULT 0,
    purge_generation INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_sessions_user_updated
ON sessions(user_id, updated_at DESC, id);
CREATE INDEX IF NOT EXISTS idx_sessions_state_updated
ON sessions(state, updated_at DESC, id);
-- v3: 清理谓词复合索引。Cleanup 拆成两条查询后都整段命中这里，且都是
-- covering + 免排序：
--   expires_at < ?                      → 前缀范围 + 覆盖列
--   expires_at IS NULL AND updated_at<? → 等值前缀 + 范围 + 覆盖列
-- 没有它时旧查询只能 SCAN sessions + USE TEMP B-TREE FOR ORDER BY。
CREATE INDEX IF NOT EXISTS idx_sessions_expires
ON sessions(expires_at, updated_at, id);

CREATE TABLE IF NOT EXISTS session_messages (
    session_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    payload_json BLOB,
    artifact_path TEXT,
	preview_json BLOB,
	role TEXT NOT NULL DEFAULT '',
	turn_id TEXT NOT NULL DEFAULT '',
	tool_call_count INTEGER NOT NULL DEFAULT -1,
	tool_result INTEGER NOT NULL DEFAULT -1,
	content_part_count INTEGER NOT NULL DEFAULT -1,
    byte_count INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    identity_hash BLOB,
    created_at TEXT NOT NULL,
    PRIMARY KEY(session_id, seq),
    FOREIGN KEY(session_id) REFERENCES sessions(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS session_prompt_messages (
    session_id TEXT NOT NULL,
    position INTEGER NOT NULL,
    payload_json BLOB NOT NULL,
    byte_count INTEGER NOT NULL,
    PRIMARY KEY(session_id, position),
    FOREIGN KEY(session_id) REFERENCES sessions(id) ON DELETE CASCADE
);
`

const sqliteSessionSnapshotSchema = `
CREATE TABLE snapshot.sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    state TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    title_source TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    message_count INTEGER NOT NULL DEFAULT 0,
    head_offset INTEGER NOT NULL DEFAULT 0,
    tags_json BLOB NOT NULL DEFAULT '[]',
    metadata_json BLOB NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    expires_at TEXT,
    purge_state TEXT NOT NULL DEFAULT 'active',
    delete_generation INTEGER NOT NULL DEFAULT 0,
    session_generation INTEGER NOT NULL DEFAULT 0,
    purge_generation INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE snapshot.session_messages (
    session_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    payload_json BLOB,
    artifact_path TEXT,
    preview_json BLOB,
    role TEXT NOT NULL DEFAULT '',
    turn_id TEXT NOT NULL DEFAULT '',
    tool_call_count INTEGER NOT NULL DEFAULT -1,
    tool_result INTEGER NOT NULL DEFAULT -1,
    content_part_count INTEGER NOT NULL DEFAULT -1,
    byte_count INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    identity_hash BLOB,
    created_at TEXT NOT NULL,
    PRIMARY KEY(session_id, seq)
);
CREATE TABLE snapshot.session_prompt_messages (
    session_id TEXT NOT NULL,
    position INTEGER NOT NULL,
    payload_json BLOB NOT NULL,
    byte_count INTEGER NOT NULL,
    PRIMARY KEY(session_id, position)
);
`

func (s *SQLiteSessionStorage) copySQLiteSessionSnapshot(ctx context.Context, connection *sql.Conn, sessionID string) error {
	promptSource := `SELECT session_id, position, payload_json, byte_count FROM main.session_prompt_messages WHERE session_id = ?`
	if s.promptRefSchema {
		if err := s.preparePromptSnapshot(ctx, connection, sessionID); err != nil {
			return err
		}
		promptSource = `SELECT p.session_id, p.position, ` + resolvedPromptPayload + `, p.byte_count` + resolvedPromptSource
	}
	statements := []string{
		`INSERT INTO snapshot.sessions(
			id, user_id, state, title, title_source, summary, message_count, head_offset,
			tags_json, metadata_json, created_at, updated_at, expires_at,
			purge_state, delete_generation, session_generation, purge_generation
		) SELECT id, user_id, state, title, title_source, summary, message_count, head_offset,
		         tags_json, metadata_json, created_at, updated_at, expires_at,
		         purge_state, delete_generation, session_generation, purge_generation
		  FROM main.sessions WHERE id = ?`,
		`INSERT INTO snapshot.session_messages(
			session_id, seq, payload_json, artifact_path, preview_json, role, turn_id,
			tool_call_count, tool_result, content_part_count, byte_count, sha256, identity_hash, created_at
		) SELECT session_id, seq, payload_json, artifact_path, preview_json, role, turn_id,
		         tool_call_count, tool_result, content_part_count, byte_count, sha256, identity_hash, created_at
		  FROM main.session_messages WHERE session_id = ?`,
		`INSERT INTO snapshot.session_prompt_messages(session_id, position, payload_json, byte_count) ` + promptSource,
	}
	for _, statement := range statements {
		if _, err := connection.ExecContext(ctx, statement, sessionID); err != nil {
			return fmt.Errorf("copy sqlite session snapshot rows: %w", err)
		}
	}
	return nil
}

func ensureSQLiteColumn(ctx context.Context, db *sql.DB, table, column, definition string) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return fmt.Errorf("inspect sqlite table %s: %w", table, err)
	}
	found := false
	for rows.Next() {
		var cid int
		var name, dataType string
		var notNull, primaryKey int
		var defaultValue interface{}
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return err
		}
		if strings.EqualFold(name, column) {
			found = true
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+definition); err != nil {
		return fmt.Errorf("add sqlite column %s.%s: %w", table, column, err)
	}
	return nil
}

func (s *SQLiteSessionStorage) Save(ctx context.Context, session *Session) error {
	_, err := s.save(ctx, session, nil)
	return err
}

func (s *SQLiteSessionStorage) SaveWithTurnCapture(ctx context.Context, session *Session, receipt TurnCaptureReceipt) (TurnCaptureReceipt, error) {
	return s.save(ctx, session, &receipt)
}

// Keep storage-owned versions and one-shot flags private until COMMIT.
// History is read-only; unlike Clone this does not copy the transcript.
func stageSQLiteWrite(live *Session) *Session {
	staged := *live
	staged.Metadata.Context = maps.Clone(live.Metadata.Context)
	return &staged
}

func (s *SQLiteSessionStorage) save(ctx context.Context, session *Session, receipt *TurnCaptureReceipt) (TurnCaptureReceipt, error) {
	if session == nil {
		return TurnCaptureReceipt{}, ErrInvalidSession
	}
	if err := ctx.Err(); err != nil {
		return TurnCaptureReceipt{}, err
	}
	if strings.TrimSpace(session.ID) == "" {
		session.ID = generateSessionID()
	} else {
		// 写入边界最后一道防线：读取侧始终先 sanitizeSessionID，这里若原样
		// 落库就会产生“写得进、读不出”的脏行，进而卡死清理循环。
		normalized, err := normalizeSessionIDForWrite(session.ID)
		if err != nil {
			return TurnCaptureReceipt{}, err
		}
		if normalized != session.ID {
			if logger := logpkg.S(); logger != nil {
				logger.Warnf("[session-history] normalizing unaddressable session id on save: %q -> %q", session.ID, normalized)
			}
			session.ID = normalized
		}
	}
	if session.CreatedAt.IsZero() {
		session.CreatedAt = time.Now()
	}
	if !session.PreserveUpdatedAt {
		session.UpdatedAt = time.Now()
	}

	ctx, tx, tracker, err := s.beginWriteTx(ctx)
	if err != nil {
		return TurnCaptureReceipt{}, fmt.Errorf("begin save session: %w", err)
	}
	live := session
	session = stageSQLiteWrite(live)
	committed := false
	var storedProjection []types.Message
	defer func() {
		if !committed {
			s.rollbackWriteTx(tx, tracker)
		}
	}()

	exists, err := sessionExistsTx(ctx, tx, session.ID)
	if err != nil {
		return TurnCaptureReceipt{}, err
	}
	if exists {
		if err := ensureSessionActiveTx(ctx, tx, session.ID); err != nil {
			return TurnCaptureReceipt{}, err
		}
		if err := ensureCanonicalRevisionTx(ctx, tx, session.ID); err != nil {
			return TurnCaptureReceipt{}, err
		}
		if err := s.updateSessionTx(ctx, tx, session, &storedProjection); err != nil {
			return TurnCaptureReceipt{}, err
		}
	} else {
		if err := s.createSessionTx(ctx, tx, session, &storedProjection); err != nil {
			return TurnCaptureReceipt{}, err
		}
	}
	if err := insertCompactIntentsTx(ctx, tx, session); err != nil {
		return TurnCaptureReceipt{}, err
	}
	if receipt != nil {
		committedReceipt, err := s.insertTurnCaptureReceiptTx(ctx, tx, session.ID, *receipt)
		if err != nil {
			return TurnCaptureReceipt{}, err
		}
		*receipt = committedReceipt
	}
	if err := tx.Commit(); err != nil {
		return TurnCaptureReceipt{}, fmt.Errorf("commit save session: %w", err)
	}
	committed = true
	s.bindCommittedIntents(session)
	applyStoredPromptProjection(session, storedProjection)
	*live = *session
	if receipt == nil {
		return TurnCaptureReceipt{}, nil
	}
	return *receipt, nil
}

func (s *SQLiteSessionStorage) Update(ctx context.Context, session *Session) error {
	_, err := s.update(ctx, session, nil)
	return err
}

func (s *SQLiteSessionStorage) UpdateWithTurnCapture(ctx context.Context, session *Session, receipt TurnCaptureReceipt) (TurnCaptureReceipt, error) {
	return s.update(ctx, session, &receipt)
}

func (s *SQLiteSessionStorage) update(ctx context.Context, session *Session, receipt *TurnCaptureReceipt) (TurnCaptureReceipt, error) {
	if session == nil || strings.TrimSpace(session.ID) == "" {
		return TurnCaptureReceipt{}, ErrInvalidSession
	}
	if err := ctx.Err(); err != nil {
		return TurnCaptureReceipt{}, err
	}
	normalized, err := normalizeSessionIDForWrite(session.ID)
	if err != nil {
		return TurnCaptureReceipt{}, err
	}
	if normalized != session.ID {
		if logger := logpkg.S(); logger != nil {
			logger.Warnf("[session-history] normalizing unaddressable session id on update: %q -> %q", session.ID, normalized)
		}
		session.ID = normalized
	}
	ctx, tx, tracker, err := s.beginWriteTx(ctx)
	if err != nil {
		return TurnCaptureReceipt{}, fmt.Errorf("begin update session: %w", err)
	}
	live := session
	session = stageSQLiteWrite(live)
	committed := false
	var storedProjection []types.Message
	defer func() {
		if !committed {
			s.rollbackWriteTx(tx, tracker)
		}
	}()
	exists, err := sessionExistsTx(ctx, tx, session.ID)
	if err != nil {
		return TurnCaptureReceipt{}, err
	}
	if !exists {
		return TurnCaptureReceipt{}, ErrSessionNotFound
	}
	if err := ensureSessionActiveTx(ctx, tx, session.ID); err != nil {
		return TurnCaptureReceipt{}, err
	}
	if err := ensureCanonicalRevisionTx(ctx, tx, session.ID); err != nil {
		return TurnCaptureReceipt{}, err
	}
	if err := s.updateSessionTx(ctx, tx, session, &storedProjection); err != nil {
		return TurnCaptureReceipt{}, err
	}
	if err := insertCompactIntentsTx(ctx, tx, session); err != nil {
		return TurnCaptureReceipt{}, err
	}
	if receipt != nil {
		committedReceipt, err := s.insertTurnCaptureReceiptTx(ctx, tx, session.ID, *receipt)
		if err != nil {
			return TurnCaptureReceipt{}, err
		}
		*receipt = committedReceipt
	}
	if err := tx.Commit(); err != nil {
		return TurnCaptureReceipt{}, fmt.Errorf("commit update session: %w", err)
	}
	committed = true
	s.bindCommittedIntents(session)
	applyStoredPromptProjection(session, storedProjection)
	*live = *session
	if receipt == nil {
		return TurnCaptureReceipt{}, nil
	}
	return *receipt, nil
}

// A semantic checkpoint has two inputs for one transaction. Align the
// unabridged transcript against the *previous* projection, then install the
// replacement independently. The summary is not a canonical user turn.
func canonicalWriteSource(session *Session) *Session {
	if session.compactionTranscript == nil {
		return session
	}
	source := *session
	source.History = session.compactionTranscript
	source.compactionTranscript = nil
	source.HistoryReplaced = false
	return &source
}

// The host may filter or rebuild a candidate after preflight. Check the final
// batch against the pre-replacement transcript, including on the first Save.
func validateCompactInputs(session *Session, incoming historyguard.RequestProgress) error {
	source := session.writeSource
	if !session.HistoryReplaced || source == nil || len(source.inputs) == 0 {
		return nil
	}
	if err := source.inputs.ValidateReplacement(session.compactionTranscript, session.visibleHistory()); err != nil {
		return err
	}
	for id, done := range source.inputs {
		consumed, known := incoming.Inputs[id]
		if !done && (!known || consumed) {
			return fmt.Errorf("compaction cannot consume pending input")
		}
		if done && known && !consumed {
			return fmt.Errorf("compaction cannot rearm consumed input")
		}
	}
	return nil
}

func (s *SQLiteSessionStorage) createSessionTx(ctx context.Context, tx *sql.Tx, session *Session, storedProjection *[]types.Message) error {
	if session.HistoryReplaced {
		if err := validateCompactInputs(session, session.RequestProgress()); err != nil {
			return err
		}
	}
	session.Metadata.HistoryRevision, session.Metadata.HistoryFloor = 1, 0
	if err := s.upsertSessionMetadataTx(ctx, tx, session, 0); err != nil {
		return err
	}
	if err := ensureCanonicalRevisionTx(ctx, tx, session.ID); err != nil {
		return err
	}
	transcript := canonicalWriteSource(session).History
	for index := range transcript {
		if err := s.insertCanonicalMessageTx(ctx, tx, session.ID, index+1, transcript[index]); err != nil {
			return err
		}
	}
	count := len(transcript)
	session.CanonicalMessageCount = count
	session.HistoryLoaded = true
	session.Metadata.TotalTurns = count
	projection, err := s.buildPromptProjection(session.History)
	if err != nil {
		return err
	}
	if err := s.replacePromptMessagesTx(ctx, tx, session.ID, count, projection); err != nil {
		return err
	}
	*storedProjection = encodedMessages(projection)
	return s.upsertSessionMetadataTx(ctx, tx, session, count)
}

func (s *SQLiteSessionStorage) updateSessionTx(ctx context.Context, tx *sql.Tx, session *Session, storedProjection *[]types.Message) error {
	promptEncoder := newPromptPayloadEncoder()
	stored, err := loadSQLiteSessionMetadataTx(ctx, tx, session.ID)
	if err != nil {
		return err
	}
	count := stored.CanonicalMessageCount
	saved, incoming := stored.RequestProgress(), session.RequestProgress()
	version := stored.Metadata.HistoryRevision
	rewriting := session.HistoryReplaced || session.HistoryTruncated || incoming.WindowID > saved.WindowID
	// Zero is a real version for a legacy row, never a wildcard.
	if session.Metadata.HistoryRevision < stored.Metadata.HistoryFloor ||
		(rewriting && session.Metadata.HistoryRevision != version) ||
		(session.SessionGeneration > 0 && session.SessionGeneration != stored.SessionGeneration) {
		return fmt.Errorf("stale session source: reload session history")
	}
	session.SessionGeneration = stored.SessionGeneration
	if source := session.writeSource; source != nil {
		// Check the source, never the candidate: pending transcript rows and
		// a growing retained tail can both inflate CanonicalMessageCount.
		// A throttled checkpoint may be ahead of storage, never behind it.
		if source.window != saved.WindowID || source.revision < saved.Revision ||
			source.historyRevision != version ||
			source.epoch < contextIntValue(stored.Metadata.Context, agent.PromptCacheEpochSessionContextKey) {
			return fmt.Errorf("stale session source: reload session window")
		}
		// A previously written row may have been admitted without appending
		// a row or completing a request. Neither count alone detects this.
		for id, done := range saved.Inputs {
			if local, known := source.inputs[id]; !known || (done && !local) {
				return fmt.Errorf("stale session source: reload input consumption")
			}
		}
		if err := validateCompactInputs(session, incoming); err != nil {
			return err
		}
	}
	if session.HistoryReplaced && session.compactionTranscript != nil {
		// A competing replacement, clear or append invalidates this candidate.
		// Check before writing even one pending transcript row.
		if incoming.WindowID != saved.WindowID+1 {
			return fmt.Errorf("stale compaction source: reload session window")
		}
	} else if saved.WindowID > incoming.WindowID {
		if count == 0 || session.HistoryTruncated || session.HistoryReplaced {
			return fmt.Errorf("stale session window: reload before writing")
		}
		// A display sync may carry additional user rows. Preserve the stored
		// window; the bounded projection logic below appends only new rows.
		session.SetContext(historyguard.RequestProgressKey, saved)
		session.SetContext(agent.PromptCacheEpochSessionContextKey, contextIntValue(stored.Metadata.Context, agent.PromptCacheEpochSessionContextKey))
	} else if saved.WindowID == incoming.WindowID {
		if session.withdrawPrompt {
			// A failed send withdraws one admission, not the entire window.
			if session.HistoryTruncateAnchor == nil || saved.Inputs[types.MessageID(*session.HistoryTruncateAnchor)] {
				return fmt.Errorf("cannot withdraw a consumed input")
			}
		} else if session.HistoryTruncated {
			session.advanceWindow(session.visibleHistory())
		} else if merged := saved.Merge(incoming); merged.Revision > 0 || merged.WindowID > 0 || len(merged.Inputs) > 0 {
			session.SetContext(historyguard.RequestProgressKey, merged)
		}
	}
	projectionRewritten := false
	if session.HistoryLoaded {
		// A deliberate rewind (backtrack / checkpoint restore) hands over a
		// shorter history and marks it as truncated. Delete the canonical rows
		// it removed *before* the projection logic below: otherwise the
		// stale-window guard treats the shorter history as an outdated view,
		// keeps the rows in session_messages, and the next GET /history or
		// Load() resurrects the removed messages on screen.
		truncated, err := s.truncateCanonicalToHistoryTx(ctx, tx, session, &count)
		if err != nil {
			return err
		}
		if truncated {
			if _, err := tx.ExecContext(ctx, `
UPDATE session_canonical_revisions
SET revision = revision + 1
WHERE session_id = ?
`, session.ID); err != nil {
				return fmt.Errorf("advance canonical revision after truncate: %w", err)
			}
			// A confirmed rewind is authoritative: the caller already replaced the
			// visible history with the exact prefix that must remain. This is
			// deliberately not routed through the generic projection repair path,
			// which treats a compacted projection as a stored base to append from
			// and would resurrect the turns the rewind just removed.
			clampCompactionSummaryAfterTruncate(session, count)
			projection, err := s.buildPromptProjection(session.History)
			if err != nil {
				return err
			}
			if err := s.replacePromptMessagesTx(ctx, tx, session.ID, count, projection); err != nil {
				return err
			}
			*storedProjection = encodedMessages(projection)
		} else {
			transcript := canonicalWriteSource(session)
			promptRows, prefixMatches, err := s.loadMatchingPromptRowsTx(ctx, tx, session.ID, transcript.History, promptEncoder)
			if err != nil {
				return err
			}
			appendFrom, err := s.canonicalAppendStartTx(ctx, tx, transcript, promptRows, prefixMatches, count)
			if err != nil {
				return err
			}
			// A compacted prefix may contain only a summary and rewritten
			// references (no exact canonical anchor). None of that already
			// stored projection is a new transcript row.
			currentPromptCount := len(promptRows)
			if prefixMatches && appendFrom < currentPromptCount && types.IsCompactionMessage(transcript.History[0]) {
				appendFrom = currentPromptCount
			}
			if appendFrom < len(transcript.History) {
				incoming, err := encodeMessages(transcript.History[appendFrom:])
				if err != nil {
					return err
				}
				for index := range incoming {
					count++
					if err := s.insertCanonicalEncodedTx(ctx, tx, session.ID, count, incoming[index]); err != nil {
						return err
					}
				}
			}
			// A match against the pre-compaction window proves nothing about
			// the prefix of the new prompt.
			prefixMatches = prefixMatches && !session.HistoryReplaced
			switch {
			case prefixMatches && len(session.History) > currentPromptCount:
				// The projection grows from its own end: prefixMatches already proved
				// that promptRows is the stored prefix of the caller's history.
				for index := currentPromptCount; index < len(session.History); index++ {
					seq := count - len(session.History) + index + 1
					promptRows, err = s.appendPromptMessageTx(ctx, tx, session.ID, seq, promptRows, session.History[index], promptEncoder)
					if err != nil {
						return err
					}
				}
				*storedProjection = promptRowMessages(promptRows)
			case prefixMatches && len(session.History) == currentPromptCount:
				// Metadata-only updates do not rewrite the bounded prompt projection.
				*storedProjection = session.History
			default:
				// The caller-supplied history may either be:
				//   (a) a stale/shorter in-memory projection that is merely a window
				//       of the canonical transcript (e.g. a CLI exit sync racing an
				//       actor persist) — rebuilding from it would silently drop the
				//       newest turn, so rebuild from the canonical transcript, or
				//   (b) a deliberate replacement containing messages that do NOT
				//       exist in the canonical transcript (e.g. a compaction
				//       summary) — honor the caller's replacement.
				//
				// Deciding between the two used to require decoding the whole
				// canonical transcript (6472 rows / ~2s per checkpoint on a
				// production session, 14% of the profile). identity_hash answers the
				// same question with indexed point queries whenever the incoming
				// history provably reaches the newest canonical row (see
				// incomingHistoryReachesNewestFastTx); the full path is kept as the
				// fallback for stale windows and for pre-v2 rows that have not been
				// backfilled yet.
				source := session.History
				if session.HistoryReplaced {
					// 压缩替换是一等事实：调用者刚把历史重写成"摘要 + 保留尾巴"，
					// canonical 转录对压缩只增不减（见 truncateCanonicalToHistoryTx
					// 注释）。任何"从 canonical 重建"都会把压缩前的消息带回投影，
					// 下一次 Load/恢复就重新发送全量历史。这里无条件信任调用者；
					// 一次性标志在本次 Update 成功后清除。
				} else {
					// 首选：若已存投影携带压缩边界（context_stage=compaction），
					// 这次同步只能在该投影上追加，绝不整段覆盖。
					//
					// 为什么必须在 proven 之前判断：proven 只证明「调用方的历史到达了
					// canonical 最新行」，**不证明它就是模型视图**。典型反例是 CLI 把
					// 展示用全量历史（ResumeHistory，可达 18k 条）同步回来 —— 它确实
					// 到达最新行，但它是给人看的、没有压缩边界。直接采用就会用全量历史
					// 覆盖 48 行的「摘要 + 尾巴」，压缩摘要随即消失（canonical 里没有
					// 摘要行），模型丢失压缩前上下文并对整段原始历史重复压缩。
					bounded, boundedApplied := s.rebuildProjectionFromStoredBaseTx(ctx, tx, session, transcript.History[appendFrom:])
					if boundedApplied {
						if err := preserveCompactionWindowTx(ctx, tx, session, bounded); err != nil {
							return err
						}
						source = bounded
						s.canonicalBoundedRebuilds.Add(1)
					} else {
						proven := false
						if !s.forceLegacyProjectionRebuild {
							proven, err = s.incomingHistoryReachesNewestFastTx(ctx, tx, session.ID, session.History)
							if err != nil {
								// 证据查询失败不改变语义：按未证明处理，回退全量路径。
								proven = false
							}
						}
						// A fast proof that the newest message matches is not
						// sufficient when the caller holds a stale window: the
						// window can end with a genuinely new message while
						// omitting canonical rows in the middle. Replacing the
						// projection with that window then silently drops those
						// rows. Verify the bounded canonical suffix before
						// trusting the fast path; otherwise fall back to the
						// full transcript.
						explicitReplacement := incomingHistoryDeclaresProjectionReplacement(session)
						if proven && !explicitReplacement {
							suffix, suffixErr := s.incomingHistoryIsCanonicalSuffixTx(ctx, tx, session.ID, session.History)
							if suffixErr != nil || !suffix {
								proven = false
							}
						}
						if proven {
							s.canonicalFastProofs.Add(1)
						} else {
							canonical, loadErr := s.loadCanonicalMessagesTx(ctx, tx, session.ID)
							if loadErr != nil || len(canonical) == 0 {
								canonical = session.History
							}
							source = canonical
							if explicitReplacement || incomingHistoryIsCanonicalSuffix(session.History, canonical) {
								source = session.History
							}
							s.canonicalFullLoads.Add(1)
							// 本次回退已经把整段 canonical 读进内存，顺手补齐 identity_hash：
							// 旧库只需要付一次全量成本，之后的 checkpoint 走点查快速路径。
							s.backfillCanonicalIdentityHashesBestEffort(ctx, tx, session.ID)
						}
					}
				}
				projectionRewritten = true
				projection, err := s.buildPromptProjection(source)
				if err != nil {
					return err
				}
				if err := s.replacePromptMessagesTx(ctx, tx, session.ID, count, projection); err != nil {
					return err
				}
				*storedProjection = encodedMessages(projection)
			}
		}
	}
	current := session.RequestProgress()
	if count != stored.CanonicalMessageCount || rewriting || projectionRewritten || current.Revision != saved.Revision ||
		!maps.Equal(current.Inputs, saved.Inputs) || session.HeadOffset != stored.HeadOffset ||
		contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey) != contextIntValue(stored.Metadata.Context, agent.PromptCacheEpochSessionContextKey) {
		version++
	}
	session.Metadata.HistoryRevision = version
	session.Metadata.HistoryFloor = stored.Metadata.HistoryFloor
	if session.HistoryTruncated || (current.WindowID > saved.WindowID && !session.HistoryReplaced) {
		session.Metadata.HistoryFloor = version
		if !session.withdrawPrompt {
			if err := discardCompactIntentsTx(ctx, tx, session.ID); err != nil {
				return err
			}
		}
	}
	session.CanonicalMessageCount = count
	session.Metadata.TotalTurns = count
	if !session.PreserveUpdatedAt {
		session.UpdatedAt = time.Now()
	}
	// Mirror the boundary of the selected projection, not a stale display
	// transcript. A deliberate rewind owns its own (possibly absent)
	// boundary even if the canonical cutoff could not be proven.
	metadataView := *session
	if !session.HistoryTruncated {
		metadataView.History = *storedProjection
	}
	if err := s.upsertSessionMetadataTx(ctx, tx, &metadataView, count); err != nil {
		return err
	}
	session.Metadata = metadataView.Metadata
	session.UpdatedAt = metadataView.UpdatedAt
	// The rewind has been persisted: keep the flag one-shot so a later write of
	// the same in-memory session (e.g. an exit sync holding a stale window) can
	// never truncate canonical rows again.
	session.HistoryTruncated = false
	session.withdrawPrompt = false
	session.HistoryTruncateAnchor = nil
	session.HistoryTruncateKeepAnchor = false
	session.HistoryTruncateSearchLimit = 0
	return nil
}

// A stale full-history sync must not restore the old provider window or
// request counts while the model is still using the newer checkpoint.
func preserveCompactionWindowTx(ctx context.Context, tx *sql.Tx, session *Session, projection []types.Message) error {
	if session.HistoryTruncated {
		return nil
	}
	selected, ok := latestCompactBoundaryContext(projection)
	incoming, _ := latestCompactBoundaryContext(session.History)
	if !ok || selected == incoming {
		return nil
	}
	stored, err := loadSQLiteSessionMetadataTx(ctx, tx, session.ID)
	if err != nil {
		return err
	}
	const epoch = agent.PromptCacheEpochSessionContextKey
	storedEpoch := contextIntValue(stored.Metadata.Context, epoch)
	incomingEpoch := contextIntValue(session.Metadata.Context, epoch)
	if storedEpoch > incomingEpoch {
		session.SetContext(epoch, stored.Metadata.Context[epoch])
		if progress, ok := stored.GetContext(historyguard.RequestProgressKey); ok {
			session.SetContext(historyguard.RequestProgressKey, progress)
		}
		session.HeadOffset = stored.HeadOffset
	} else if storedEpoch == incomingEpoch {
		// A UI snapshot may have observed the checkpoint but missed later
		// replies. Counters advance independently per provider/model; never
		// add overlapping snapshots or erase a newer count on another model.
		progress := stored.RequestProgress().Merge(session.RequestProgress())
		if len(progress.Models) > 0 || progress.WindowID > 0 || len(progress.Inputs) > 0 {
			session.SetContext(historyguard.RequestProgressKey, progress)
		}
	}
	return nil
}

// clampCompactionSummaryAfterTruncate keeps a retained compaction checkpoint
// consistent with the canonical rows that survived a rewind. Without this, the
// summary still claims to cover the removed tail; messages appended after the
// rewind receive sequence numbers inside that stale interval and the compact
// resume view treats them as pre-compaction content, hiding the new turns.
func clampCompactionSummaryAfterTruncate(session *Session, cutoff int) {
	if session == nil || cutoff < 0 {
		return
	}
	for index := range session.History {
		message := &session.History[index]
		if !strings.EqualFold(strings.TrimSpace(message.Metadata.GetString(types.MetadataKeyContextStage, "")), "compaction") {
			continue
		}
		if ended := metadataLooseInt(message.Metadata["segment_end"]); ended > cutoff {
			message.Metadata.Set("segment_end", cutoff)
		}
	}
}

// truncateCanonicalToHistoryTx physically removes the canonical rows (and the
// message_count that tracks them) behind a deliberate history rewind.
//
// A shorter in-memory history alone is ambiguous: it is either a stale window
// that raced a concurrent persist (see incomingHistoryReachesNewest, e.g. a CLI
// exit sync) or an intentional truncation. Only the latter sets
// Session.HistoryTruncated. The preferred mapping is an exact prefix of the
// stored transcript. A compacted visible history starts with a summary that does
// not exist in session_messages, so it is not a canonical prefix; for that shape
// the caller supplies HistoryTruncateAnchor and the canonical cutoff is located
// by stable message identity. A non-prefix replacement without an anchor keeps
// the legacy fail-safe behavior (canonical transcript untouched).
func (s *SQLiteSessionStorage) truncateCanonicalToHistoryTx(ctx context.Context, tx *sql.Tx, session *Session, count *int) (bool, error) {
	if session == nil || count == nil || !session.HistoryTruncated || !session.HistoryLoaded {
		return false, nil
	}
	if *count <= len(session.History) {
		return false, nil
	}
	prefix, cutoff, err := s.canonicalPrefixTx(ctx, tx, session.ID, len(session.History))
	if err != nil {
		return false, err
	}
	prefixMatches := len(prefix) == len(session.History)
	for index := 0; prefixMatches && index < len(prefix); index++ {
		if !messageIdentityEqual(session.History[index], prefix[index]) {
			prefixMatches = false
		}
	}
	if prefixMatches {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM session_messages WHERE session_id = ? AND seq > ?
		`, session.ID, cutoff); err != nil {
			return false, fmt.Errorf("truncate canonical transcript: %w", err)
		}
		// The retained rows keep their seq, so the last retained seq (cutoff) is
		// the highest allocated seq after the truncation. It is not
		// len(session.History) as soon as the transcript has a hole: session-dedupe
		// deletes surplus rows by primary key, and resetting the counter to the row
		// count would make the next append re-use a seq that is still stored — the
		// insert then fails on the (session_id, seq) primary key.
		*count = cutoff
		return true, nil
	}

	anchor := session.HistoryTruncateAnchor
	if anchor == nil {
		return false, nil
	}
	if canonicalMessageID(*anchor) == "" {
		return false, fmt.Errorf("backtrack anchor has no stable message id")
	}
	anchorSeq, found, err := s.canonicalAnchorSeqTx(ctx, tx, session, canonicalMessageID(*anchor))
	if err != nil {
		return false, err
	}
	if !found {
		return false, fmt.Errorf("backtrack anchor message %q was not found in the canonical transcript", canonicalMessageID(*anchor))
	}
	cut, err := s.deleteCanonicalFromAnchorTx(ctx, tx, session.ID, anchorSeq, session.HistoryTruncateKeepAnchor)
	if err != nil {
		return false, err
	}
	*count = cut
	return true, nil
}

// canonicalAnchorSeqTx locates the canonical row for a rewind anchor by stable
// message id. The search is bounded to the canonical tail because a compacted
// visible history only spans a bounded suffix of session_messages; the actor
// supplies that bound from the pre-rewind visible length.
func (s *SQLiteSessionStorage) canonicalAnchorSeqTx(ctx context.Context, tx *sql.Tx, session *Session, messageID string) (int, bool, error) {
	if session == nil || strings.TrimSpace(messageID) == "" {
		return 0, false, nil
	}
	limit := session.HistoryTruncateSearchLimit
	if limit < len(session.History)+1 {
		limit = len(session.History) + 1
	}
	if limit <= 0 {
		limit = 1
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT seq, preview_json, payload_json, artifact_path, byte_count, sha256
		FROM session_messages
		WHERE session_id = ?
		ORDER BY seq DESC
		LIMIT ?
	`, session.ID, limit)
	if err != nil {
		return 0, false, fmt.Errorf("query canonical backtrack anchor: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var seq, byteCount int
		var preview, inline []byte
		var artifact sql.NullString
		var digest string
		if err := rows.Scan(&seq, &preview, &inline, &artifact, &byteCount, &digest); err != nil {
			return 0, false, fmt.Errorf("scan canonical backtrack anchor: %w", err)
		}
		if previewID := storedCanonicalMessageID(preview); previewID != "" {
			if previewID == messageID {
				return seq, true, nil
			}
			continue
		}
		if len(inline) == 0 && !artifact.Valid {
			continue
		}
		payload, readErr := s.readCanonicalPayload(inline, artifact, byteCount, digest)
		if readErr != nil {
			continue
		}
		var message types.Message
		if json.Unmarshal(payload, &message) != nil {
			continue
		}
		if canonicalMessageID(message) == messageID {
			return seq, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	return 0, false, nil
}

// storedCanonicalMessageID extracts the stable identity from the canonical
// preview payload. Preview JSON keeps metadata for ordinary messages; oversized
// messages may have been reduced to a minimal preview without message_id, in
// which case canonicalAnchorSeqTx falls back to the full payload.
func storedCanonicalMessageID(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	var probe struct {
		Metadata types.Metadata `json:"metadata"`
	}
	if json.Unmarshal(payload, &probe) != nil {
		return ""
	}
	if id := strings.TrimSpace(probe.Metadata.GetString(types.MetadataKeyMessageID, "")); id != "" {
		return id
	}
	return strings.TrimSpace(probe.Metadata.GetString(types.MetadataKeyLegacyMessageID, ""))
}

// deleteCanonicalFromAnchorTx removes the anchor row (or everything after it
// when keepAnchor is set) and returns the highest surviving sequence number.
func (s *SQLiteSessionStorage) deleteCanonicalFromAnchorTx(ctx context.Context, tx *sql.Tx, sessionID string, anchorSeq int, keepAnchor bool) (int, error) {
	statement := `DELETE FROM session_messages WHERE session_id = ? AND seq >= ?`
	if keepAnchor {
		statement = `DELETE FROM session_messages WHERE session_id = ? AND seq > ?`
	}
	if _, err := tx.ExecContext(ctx, statement, sessionID, anchorSeq); err != nil {
		return 0, fmt.Errorf("truncate canonical transcript at anchor seq=%d: %w", anchorSeq, err)
	}
	var cutoff int
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(seq), 0) FROM session_messages WHERE session_id = ?
	`, sessionID).Scan(&cutoff); err != nil {
		return 0, fmt.Errorf("read canonical cutoff after anchor truncation: %w", err)
	}
	return cutoff, nil
}

// canonicalPrefixTx loads the leading canonical rows (up to limit, in transcript
// order) and reports the sequence number of the last loaded row so callers can
// cut the transcript exactly behind it. Rows are returned raw: the duplicate
// collapsing applied by the projection rebuild path would hide mismatches in a
// prefix comparison.
func (s *SQLiteSessionStorage) canonicalPrefixTx(ctx context.Context, tx *sql.Tx, sessionID string, limit int) ([]types.Message, int, error) {
	if limit < 0 {
		return nil, 0, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT seq, payload_json, artifact_path, byte_count, sha256
		FROM session_messages
		WHERE session_id = ?
		ORDER BY seq ASC
		LIMIT ?
	`, sessionID, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("query canonical prefix: %w", err)
	}
	defer rows.Close()
	messages := make([]types.Message, 0, limit)
	cutoff := 0
	for rows.Next() {
		var sequence, byteCount int
		var inline []byte
		var artifact sql.NullString
		var digest string
		if err := rows.Scan(&sequence, &inline, &artifact, &byteCount, &digest); err != nil {
			return nil, 0, fmt.Errorf("scan canonical prefix: %w", err)
		}
		payload, err := s.readCanonicalPayload(inline, artifact, byteCount, digest)
		if err != nil {
			return nil, 0, err
		}
		var message types.Message
		if err := json.Unmarshal(payload, &message); err != nil {
			return nil, 0, fmt.Errorf("decode canonical prefix: %w", err)
		}
		messages = append(messages, message)
		cutoff = sequence
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return messages, cutoff, nil
}

// canonicalAppendStartTx decides where the canonical append of the caller's
// history begins.
//
// Length arithmetic alone is not trustworthy here: callers may hand over a
// history that is not a byte-exact view of the canonical transcript. The agent
// loop strips transient system messages before persisting a run, the CLI can
// mirror a prompt projection that is one message ahead of session_messages, and
// an exit sync may race an actor persist. "Append the last N messages" then
// re-inserts rows that are already stored — which resumes as duplicated
// assistant turns — or skips rows that are still missing.
//
// The canonical transcript is therefore aligned by message identity: only the
// trailing run of history messages that are not stored yet is appended. When no
// stored message anchors the alignment (compaction replacement, rewritten
// history, ...) the legacy delta heuristics are kept.
func (s *SQLiteSessionStorage) canonicalAppendStartTx(ctx context.Context, tx *sql.Tx, session *Session, promptRows []promptProjectionRow, prefixMatches bool, canonicalCount int) (int, error) {
	history := session.History
	if len(history) == 0 {
		return 0, nil
	}
	legacyStart := legacyCanonicalAppendStart(session, promptRows, prefixMatches, canonicalCount)
	if start, handled, err := s.canonicalAppendStartFastTx(ctx, tx, session, prefixMatches, canonicalCount, legacyStart); err != nil {
		return 0, err
	} else if handled {
		return start, nil
	}
	// One extra row keeps a truncated read detectable: a tail that is exhausted
	// without an anchor is not trustworthy enough to override the legacy path.
	tail, err := s.loadCanonicalTailMessages(ctx, tx, session.ID, len(history)+1)
	if err != nil {
		return 0, err
	}
	if len(tail) == 0 {
		// No canonical rows yet: every message of the caller's history is new.
		return 0, nil
	}
	start, anchored := identityAlignedAppendStart(history, tail)
	if !anchored {
		// First-turn healing: the durable transcript produced by a run is
		// system-stripped, so a fresh session whose canonical transcript holds
		// only the instruction seed shares no identity with the incoming
		// history. The legacy arithmetic then skips the leading user message
		// (or the whole history) and the prompt projection accepts messages
		// that session_messages never stores — /history readers (the web
		// console) permanently lose the user prompt. When absence is provable
		// (canonical fully covered by the tail) and the incoming window is a
		// dialogue continuation (opens at a user turn), append it in full.
		if healed, ok := unanchoredContinuationAppendStart(history, tail, canonicalCount, legacyStart); ok {
			return healed, nil
		}
		if !prefixMatches && canonicalCount > 0 && legacyStart >= len(history) {
			// The caller's window shares no message with the stored transcript
			// tail and no heuristic dares to append: either a deliberate
			// replacement, or a stall that used to be completely invisible
			// (the transcript lagged minutes behind without an error). Keep the
			// second shape observable instead of silent.
			if s := logpkg.S(); s != nil {
				s.Infof("[session-history] canonical append unresolved session=%s history=%d canonical=%d prompt_rows=%d",
					session.ID, len(history), canonicalCount, len(promptRows))
			}
		}
		return legacyStart, nil
	}
	return start, nil
}

// maxCanonicalAppendIdentityProbes bounds the number of point queries the
// indexed fast path may spend. A larger suffix is better served by one bounded
// tail read plus full decode than by N independent index lookups.
const maxCanonicalAppendIdentityProbes = 8

// canonicalAppendStartFastTx proves the common checkpoint shape with indexed
// identity_hash lookups instead of loading and decoding the entire canonical
// tail:
//   - the prompt projection prefix proves history[0:legacyStart] is stored;
//   - the newest canonical row must be the last prefix message;
//   - every suffix message must be absent from canonical.
//
// Any uncertainty returns handled=false and lets the existing full-tail path
// decide. In particular, an incomplete identity_hash backfill, a replacement
// history, extra canonical rows after the prefix anchor, or a stored suffix
// message all fall back unchanged.
func (s *SQLiteSessionStorage) canonicalAppendStartFastTx(ctx context.Context, tx *sql.Tx, session *Session, prefixMatches bool, canonicalCount, legacyStart int) (int, bool, error) {
	if s == nil || session == nil || !prefixMatches || session.HistoryReplaced {
		return 0, false, nil
	}
	history := session.History
	if legacyStart <= 0 || legacyStart > len(history) || canonicalCount < legacyStart {
		return 0, false, nil
	}
	if len(history)-legacyStart > maxCanonicalAppendIdentityProbes {
		return 0, false, nil
	}
	complete, err := s.canonicalIdentityHashesCompleteTx(ctx, tx, session.ID)
	if err != nil || !complete {
		// A failed/partial proof is not a write failure: the full-tail path
		// remains authoritative and preserves the existing behavior.
		return 0, false, nil
	}
	var newest []byte
	err = tx.QueryRowContext(ctx, `
		SELECT identity_hash FROM session_messages
		WHERE session_id = ?
		ORDER BY seq DESC
		LIMIT 1
	`, session.ID).Scan(&newest)
	if err == sql.ErrNoRows || err != nil || len(newest) == 0 {
		return 0, false, nil
	}
	if !bytes.Equal(newest, canonicalMessageIdentityHash(history[legacyStart-1])) {
		return 0, false, nil
	}
	for index := legacyStart; index < len(history); index++ {
		want := canonicalMessageIdentityHash(history[index])
		var exists int
		err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM session_messages
			WHERE session_id = ? AND identity_hash = ?
			LIMIT 1
		`, session.ID, want).Scan(&exists)
		if err == nil {
			// The suffix message is already stored (or an older row has the
			// same identity). Fall back to the full identity/range alignment.
			return 0, false, nil
		}
		if err != sql.ErrNoRows {
			return 0, false, nil
		}
	}
	s.canonicalFastAppendStarts.Add(1)
	return legacyStart, true, nil
}

// unanchoredContinuationAppendStart heals the first-turn shape: the agent loop
// persists a run without its leading instruction messages, so the incoming
// history opens at the user turn while the canonical transcript may hold only
// the instruction seed written before the request. identityAlignedAppendStart
// cannot anchor such a history, and the legacy heuristics then start behind the
// user message (declaredDelta / prompt-projection prefix), so the user prompt is
// silently skipped and only visible in the prompt projection.
//
// The heal appends the whole incoming history, but only when its absence from
// canonical is provable: the tail must cover the entire canonical transcript
// (otherwise "no anchor" could mean a match older than the bounded tail) and the
// incoming window must open at a user turn (a dialogue continuation).
// A compaction summary has the user role but is not a new user turn.
func unanchoredContinuationAppendStart(history, tail []types.Message, canonicalCount, legacyStart int) (int, bool) {
	if canonicalCount <= 0 || len(tail) < canonicalCount {
		return 0, false
	}
	if len(history) == 0 || !isUserTurnMessage(history[0]) || types.IsCompactionMessage(history[0]) {
		return 0, false
	}
	if legacyStart <= 0 {
		return 0, false
	}
	return 0, true
}

// legacyCanonicalAppendStart preserves the pre-alignment heuristics for the
// cases where the canonical transcript cannot anchor the incoming history.
func legacyCanonicalAppendStart(session *Session, promptRows []promptProjectionRow, prefixMatches bool, canonicalCount int) int {
	history := session.History
	if len(history) == 0 {
		return 0
	}
	if prefixMatches && len(history) > len(promptRows) {
		return len(promptRows)
	}
	if declaredDelta := session.CanonicalMessageCount - canonicalCount; declaredDelta > 0 && declaredDelta <= len(history) {
		return len(history) - declaredDelta
	}
	return len(history)
}

// identityAlignedAppendStart walks the history from its newest message
// backwards and stops at the first message that already exists in the canonical
// tail. Everything after that anchor is new and must be appended; everything at
// or before it is already stored, so appending it again would duplicate a turn.
//
// The walk runs twice. The identity pass matches id *and* substance, so a
// message that was rewritten in place (retry) is appended instead of being
// collapsed into its stored row. The counted pass then covers the live
// persistence path, which rebuilds messages (streaming assembly, active-turn
// compaction, CLI sync) and mints fresh ids for identical content: it matches by
// substance alone, but each canonical row only backs one history message, so
// repeated short content (tool results, "继续", the empty assistant placeholder
// a transcript ends with while a turn streams) anchors only as often as it is
// actually stored. Anything the canonical tail cannot back that way is new and
// stays behind the anchor.
//
// anchored is false when no message of the history exists in the canonical
// tail: the history is then a replacement/compaction view rather than an append
// and the caller must fall back to the legacy heuristics.
func identityAlignedAppendStart(history, canonicalTail []types.Message) (int, bool) {
	if len(history) == 0 || len(canonicalTail) == 0 {
		return 0, false
	}
	// P3 fail-loud 观测（session-message-identity-protocol-20261017 §5）：统计
	// 本窗口内无 message_id 的行数。协议落地后新行必有 id，该计数应为 0；
	// 非零即存在绕过创建时授予的写入路径（或存量未 backfill 的行），观测窗
	// 据此决定启发式能否退役。
	missingIDs := 0
	for index := range history {
		if canonicalMessageID(history[index]) == "" {
			missingIDs++
		}
	}
	if missingIDs > 0 {
		observeIdentityMissing(missingIDs, len(history))
	}
	storedIDs := make(map[canonicalMessageIdentity]struct{}, len(canonicalTail))
	for index := range canonicalTail {
		if id := canonicalMessageID(canonicalTail[index]); id != "" {
			storedIDs[canonicalMessageIdentityOf(canonicalTail[index])] = struct{}{}
		}
	}
	incomingIDs := make(map[string]struct{}, len(history))
	for index := range history {
		if id := canonicalMessageID(history[index]); id != "" {
			incomingIDs[id] = struct{}{}
		}
	}
	openUserTurns := openUserTurnSubstance(canonicalTail, incomingIDs)
	// The backward walk anchors a message only when a canonical row backs it:
	// identity (id+substance) always does; substance does through a QUOTA the
	// walk consumes, so each stored row backs at most one history message.
	// Without the quota a rebuilt turn whose tool result repeats a stored one
	// byte-for-byte (same query, same response pool) anchored on the OLD row
	// and the whole new turn was silently dropped from the transcript
	// (live-fire 2026-10-17: a second web_search turn stored 1 row instead of
	// 3). A message that CARRIES an id that no stored row matches is treated
	// as new without a substance fallback: a fresh id on identical content is
	// a rebuilt transcript's marker for "this is the new copy" (the counted
	// pass below keeps covering the no-id paths).
	//
	// Quotas are consumed newest-first here; the counted pass below still runs
	// for the anchored=false fallback and keeps its FIRST-claimant order.
	substanceQuota := make(map[canonicalMessageSubstance]int, len(canonicalTail))
	for index := range canonicalTail {
		substanceQuota[canonicalMessageSubstanceOf(canonicalTail[index])]++
	}
	for index := len(history) - 1; index >= 0; index-- {
		if messageAnchorsCanonical(history[index], storedIDs, substanceQuota) {
			return index + 1, true
		}
		// A rebuilt transcript re-emits the prompt of the turn that is still
		// being persisted with a freshly minted identity (pre-turn compaction,
		// resume seed, retry). The id no longer matches the stored row, but the
		// turn it belongs to is still open, so appending it would store the same
		// user turn twice.
		if isUserTurnMessage(history[index]) {
			if _, ok := openUserTurns[canonicalMessageSubstanceOf(history[index])]; ok {
				return index + 1, true
			}
		}
	}
	// Counted substance pass: every canonical row backs at most one history
	// message, so a message whose content is only present as often as it is
	// stored stays matched even when its id was reissued, while the surplus at
	// the end of the history is what actually gets appended. Rows go to the
	// FIRST history claimant: with the backward pass anchoring on identity
	// only, a rebuilt turn that repeats a stored row byte-for-byte (same
	// query, same response pool) keeps its tool rows behind the anchor and is
	// appended instead of being collapsed (live-fire 2026-10-17: a second
	// web_search turn stored 1 row instead of 3).
	quota := make(map[canonicalMessageSubstance]int, len(canonicalTail))
	for index := range canonicalTail {
		quota[canonicalMessageSubstanceOf(canonicalTail[index])]++
	}
	lastStored := -1
	for index := range history {
		key := canonicalMessageSubstanceOf(history[index])
		if quota[key] == 0 {
			continue
		}
		quota[key]--
		lastStored = index
	}
	if lastStored == 0 && isUserTurnMessage(history[0]) && canonicalMessageID(history[0]) != "" && types.TurnID(history[0]) != "" {
		for _, stored := range canonicalTail {
			if types.TurnID(stored) == types.TurnID(history[0]) && canonicalMessageSubstanceOf(stored) == canonicalMessageSubstanceOf(history[0]) {
				return 1, true
			}
		}
		return 0, true
	}
	if lastStored < 0 {
		return len(history), false
	}
	return lastStored + 1, true
}

// openUserTurnSubstance returns the substance keys of canonical user turns that
// are still unanswered: every message stored after them is a request-scoped
// context layer (fact ledger, recall, correction, ...) that the context manager
// rebuilds for each provider request, so no substantive reply was recorded.
//
// Only turns whose identity the caller's transcript no longer carries are
// reported. When the caller still sends the stored message id, the alignment
// already anchors on that row and a second message with the same content is a
// deliberate repeat (the new turn the user just sent); when the id is gone
// instead, the content is a rebuild artifact of the turn that is still being
// persisted (pre-turn compaction, resume seed, retry), and appending it would
// store the same user turn twice.
//
// A genuine repetition after a reply is unaffected either way: the reply is a
// substantive message and closes the turn before it.
func openUserTurnSubstance(canonicalTail []types.Message, incomingIDs map[string]struct{}) map[canonicalMessageSubstance]struct{} {
	open := make(map[canonicalMessageSubstance]struct{})
	for index := len(canonicalTail) - 1; index >= 0; index-- {
		message := canonicalTail[index]
		if isUserTurnMessage(message) {
			if _, retained := incomingIDs[canonicalMessageID(message)]; retained && canonicalMessageID(message) != "" {
				continue
			}
			open[canonicalMessageSubstanceOf(message)] = struct{}{}
			continue
		}
		if types.IsRequestScopedContextMessage(message) {
			// Request-scoped layers never answer the turn they follow.
			continue
		}
		// A substantive message (assistant reply, tool result, ...) answers every
		// turn before it, so nothing older can still be open.
		break
	}
	return open
}

func isUserTurnMessage(message types.Message) bool {
	return strings.EqualFold(strings.TrimSpace(message.Role), "user")
}

// messageAnchorsCanonical reports whether the backward walk may ANCHOR one
// history message on a canonical row. Only an id+substance identity match
// anchors: a repeated payload that merely matches by substance belongs to an
// earlier turn's row, which the walk must PASS to reach the real anchor
// (live-fire 2026-10-17: a second web_search turn whose tool result repeated
// the first turn's row anchored on the repeat and silently dropped the new
// turn's rows from the transcript). The substance quota bounds that
// pass-through: an id-less message consumes one unit so a stored row cannot
// back unlimited rebuilt copies; when the quota is exhausted the message is
// simply not anchored (the counted pass below keeps the same one-row-per-
// message contract for the no-anchor fallback). An id-bearing message whose
// id matches no stored row does not substance-fallback: a fresh id on
// identical content marks the rebuilt copy as the new one.
func messageAnchorsCanonical(message types.Message, storedIDs map[canonicalMessageIdentity]struct{}, substanceQuota map[canonicalMessageSubstance]int) bool {
	if id := canonicalMessageID(message); id != "" {
		_, ok := storedIDs[canonicalMessageIdentityOf(message)]
		if ok {
			return true
		}
		return false
	}
	key := canonicalMessageSubstanceOf(message)
	if quota := substanceQuota[key]; quota > 0 {
		substanceQuota[key] = quota - 1
	}
	return false
}

func canonicalMessageID(message types.Message) string {
	return strings.TrimSpace(types.MessageID(message))
}

// canonicalMessageIdentity matches a message only against the stored row with
// the same id *and* the same substance: a caller that rewrote a message in
// place (retry) keeps its id but must still be appended rather than dropped.
type canonicalMessageIdentity struct {
	id        string
	substance canonicalMessageSubstance
}

func canonicalMessageIdentityOf(message types.Message) canonicalMessageIdentity {
	return canonicalMessageIdentity{
		id:        canonicalMessageID(message),
		substance: canonicalMessageSubstanceOf(message),
	}
}

// canonicalMessageSubstanceKey identifies a message by its renderable content,
// used for rows and histories that predate message identities.
func canonicalMessageSubstanceKey(message types.Message) string {
	substance := canonicalMessageSubstanceOf(message)
	return substance.role + "\x00" + substance.content + "\x00" + substance.toolSignature
}

// canonicalMessageSubstance is the allocation-free comparable form of
// canonicalMessageSubstanceKey. Its string fields reference the message's
// existing storage; Go map equality compares the bytes without concatenating a
// new full-content key for every history/tail entry on every checkpoint.
type canonicalMessageSubstance struct {
	role          string
	content       string
	toolSignature string
}

func canonicalMessageSubstanceOf(message types.Message) canonicalMessageSubstance {
	return canonicalMessageSubstance{
		role:          strings.ToLower(strings.TrimSpace(message.Role)),
		content:       message.Content,
		toolSignature: toolCallSignature(message),
	}
}

func toolCallSignature(message types.Message) string {
	if len(message.ToolCalls) == 0 {
		return ""
	}
	var builder strings.Builder
	for index := range message.ToolCalls {
		builder.WriteString(strings.TrimSpace(message.ToolCalls[index].ID))
		builder.WriteByte('\x1f')
		builder.WriteString(strings.TrimSpace(message.ToolCalls[index].Name))
		builder.WriteByte('\n')
	}
	return builder.String()
}

// loadCanonicalTailMessages reads the newest limit canonical messages and
// returns them in transcript order. The bounded read keeps identity alignment
// proportional to the caller's history window instead of the whole transcript.
func (s *SQLiteSessionStorage) loadCanonicalTailMessages(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sessionID string, limit int) ([]types.Message, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT payload_json, artifact_path, byte_count, sha256
		FROM session_messages
		WHERE session_id = ?
		ORDER BY seq DESC
		LIMIT ?
	`, sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("query canonical message tail: %w", err)
	}
	defer rows.Close()
	messages := make([]types.Message, 0, limit)
	for rows.Next() {
		var inline []byte
		var artifact sql.NullString
		var byteCount int
		var digest string
		if err := rows.Scan(&inline, &artifact, &byteCount, &digest); err != nil {
			return nil, fmt.Errorf("scan canonical message tail: %w", err)
		}
		payload, err := s.readCanonicalPayload(inline, artifact, byteCount, digest)
		if err != nil {
			return nil, err
		}
		var message types.Message
		if err := json.Unmarshal(payload, &message); err != nil {
			return nil, fmt.Errorf("decode canonical message tail: %w", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(messages)-1; left < right; left, right = left+1, right-1 {
		messages[left], messages[right] = messages[right], messages[left]
	}
	return messages, nil
}

// collapseDuplicateTranscriptRows removes transcript rows that repeat the
// message identity of the row directly before them.
//
// Sessions written before canonicalAppendStartTx aligned appends by identity
// can contain the same message twice (same message id, adjacent seq): the
// caller history was appended by length arithmetic, so an already stored
// assistant reply was inserted again and every resume replayed it — the
// duplicated turns reported for `aicli resume`. Message ids are unique per
// logical message, so collapsing the repeats restores the transcript view
// without touching the stored rows; the next write persists the repaired prompt
// projection.
//
// Only rows that are indistinguishable are collapsed (same id and same
// substance): a rewritten retry keeps its identity but must stay visible, and
// rows without a message id are never collapsed at all because identical
// content can be a legitimate repetition.
//
// The rebuilt-prompt duplicates are not repaired here: a deliberate repetition
// carries distinct identities just like the rebuild artifact does, so a reader
// cannot tell them apart. The write path prevents the artifact instead (see
// openUserTurnSubstance).
func collapseDuplicateTranscriptRows(messages []types.Message, sequences []int) ([]types.Message, []int) {
	if len(messages) < 2 {
		return messages, sequences
	}
	kept := 0
	collapsed := false
	for index := range messages {
		if index > 0 && duplicateMessageIdentity(messages[index-1], messages[index]) {
			collapsed = true
			continue
		}
		messages[kept] = messages[index]
		if sequences != nil {
			sequences[kept] = sequences[index]
		}
		kept++
	}
	if !collapsed {
		return messages, sequences
	}
	messages = messages[:kept]
	if sequences != nil {
		sequences = sequences[:kept]
	}
	return messages, sequences
}

// collapseDuplicateMessages is collapseDuplicateTranscriptRows for callers that
// do not track sequence numbers.
func collapseDuplicateMessages(messages []types.Message) []types.Message {
	collapsed, _ := collapseDuplicateTranscriptRows(messages, nil)
	return collapsed
}

func duplicateMessageIdentity(previous, current types.Message) bool {
	id := canonicalMessageID(current)
	return id != "" &&
		id == canonicalMessageID(previous) &&
		canonicalMessageSubstanceOf(previous) == canonicalMessageSubstanceOf(current)
}

// SQLiteSessionExistsReadOnly probes a history file without creating a store,
// running migrations, importing JSON or loading the transcript. A match still
// has to go through SessionManager.Get for normal load and expiration checks.
func SQLiteSessionExistsReadOnly(ctx context.Context, path, sessionID string) (bool, error) {
	db, err := sqliteutil.OpenReadOnly(ctx, path)
	if err != nil {
		return false, err
	}
	defer db.Close()
	tx, err := sqliteutil.BeginReadTx(ctx, db)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	return sessionExistsTx(ctx, tx, sanitizeSessionID(sessionID))
}

func sessionExistsTx(ctx context.Context, tx *sql.Tx, sessionID string) (bool, error) {
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check session existence: %w", err)
	}
	return true, nil
}

func ensureSessionActiveTx(ctx context.Context, tx *sql.Tx, sessionID string) error {
	var state string
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(purge_state, 'active')
		FROM sessions WHERE id = ?
	`, sessionID).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		return fmt.Errorf("read session purge state: %w", err)
	}
	if state != "active" {
		return fmt.Errorf("%w: session=%s state=%s", ErrSessionPurgeInProgress, sessionID, state)
	}
	return nil
}

func canonicalMessageCountTx(ctx context.Context, tx *sql.Tx, sessionID string) (int, error) {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT message_count FROM sessions WHERE id = ?`, sessionID).Scan(&count); err != nil {
		return 0, fmt.Errorf("load canonical message count: %w", err)
	}
	return count, nil
}

func (s *SQLiteSessionStorage) upsertSessionMetadataTx(ctx context.Context, tx *sql.Tx, session *Session, count int) error {
	if err := s.preserveActorOwnedSessionContextTx(ctx, tx, session); err != nil {
		return err
	}
	// compact 边界镜像：装载了 history 的写入同步刷新 ContextCompactBoundary，
	// 使 checkpoint 边界在 canonical 层（metadata context）持久存在；元数据壳
	// 写入（HistoryLoaded=false）不动该键，避免壳快照覆盖/误删最新边界。
	syncCompactBoundaryContext(session)
	tagsJSON, err := json.Marshal(session.Metadata.Tags)
	if err != nil {
		return fmt.Errorf("encode session tags: %w", err)
	}
	var expiresAt interface{}
	if session.ExpiresAt != nil {
		expiresAt = session.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	var sessionGeneration, purgeGeneration int64
	var purgeState string
	var stored SessionMetadata
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(session_generation, 0), COALESCE(purge_generation, 0),
		       COALESCE(purge_state, 'active'), title, title_source
		FROM sessions WHERE id = ?
	`, session.ID).Scan(&sessionGeneration, &purgeGeneration, &purgeState, &stored.Title, &stored.TitleSource)
	switch {
	case err == nil:
		preserveStoredTitle(&session.Metadata, stored)
		if purgeState != "active" {
			return fmt.Errorf("%w: session=%s state=%s", ErrSessionPurgeInProgress, session.ID, purgeState)
		}
		if sessionGeneration <= 0 {
			sessionGeneration = 1
		}
	case errors.Is(err, sql.ErrNoRows):
		var journalState string
		err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(session_generation, 0), COALESCE(purge_generation, generation),
			       state
			FROM session_purge_journal WHERE session_id = ?
		`, session.ID).Scan(&sessionGeneration, &purgeGeneration, &journalState)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read prior session generation: %w", err)
		}
		if err == nil && journalState != "purged" && journalState != "complete" {
			return fmt.Errorf("%w: session=%s state=%s", ErrSessionPurgeInProgress, session.ID, journalState)
		}
		sessionGeneration++
		if sessionGeneration <= 0 {
			sessionGeneration = 1
		}
		// A new incarnation starts with no active purge token. The journal keeps
		// the previous purge generation and is only advanced on the next purge.
		purgeGeneration = 0
	default:
		return fmt.Errorf("read session generation: %w", err)
	}
	session.SessionGeneration = sessionGeneration
	metadataJSON, err := json.Marshal(session.Metadata)
	if err != nil {
		return fmt.Errorf("encode session metadata: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sessions (
			id, user_id, state, title, title_source, summary, message_count,
			head_offset, tags_json, metadata_json, created_at, updated_at, expires_at,
			delete_generation, session_generation, purge_generation
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			user_id = excluded.user_id,
			state = excluded.state,
			title = excluded.title,
			title_source = excluded.title_source,
			summary = excluded.summary,
			message_count = excluded.message_count,
			head_offset = excluded.head_offset,
			tags_json = excluded.tags_json,
			metadata_json = excluded.metadata_json,
			updated_at = excluded.updated_at,
			expires_at = excluded.expires_at
	`, session.ID, session.UserID, session.State, session.Metadata.Title,
		session.Metadata.TitleSource, session.Metadata.Summary, count,
		session.HeadOffset, tagsJSON, metadataJSON,
		session.CreatedAt.UTC().Format(time.RFC3339Nano),
		session.UpdatedAt.UTC().Format(time.RFC3339Nano), expiresAt,
		sessionGeneration, sessionGeneration, purgeGeneration)
	if err != nil {
		return fmt.Errorf("save session metadata: %w", err)
	}
	return nil
}

// preserveActorOwnedSessionContextTx carries over actor-owned session context
// keys that the incoming write omits. Plan mode is written mid-turn by the
// session actor (enter_plan_mode / exit_plan_mode) while host-side writers
// persist their own snapshot of the same row; without this guard the last host
// write erases plan_mode and the next turn silently loses plan-mode gating
// (observed live 2026-09-18: plan_mode=active at 15:16:31Z, clobbered to
// bypass_permissions at 15:16:32Z). planmode.Clear writes an explicit inactive
// state instead of deleting the key, so an omitted key never encodes a
// legitimate plan transition and preserving it cannot resurrect an exited mode.
func (s *SQLiteSessionStorage) preserveActorOwnedSessionContextTx(ctx context.Context, tx *sql.Tx, session *Session) error {
	if session == nil || strings.TrimSpace(session.ID) == "" {
		return nil
	}
	if session.Metadata.Context != nil {
		if _, ok := session.Metadata.Context[planmode.ContextKey]; ok {
			return nil
		}
	}
	var storedJSON []byte
	if err := tx.QueryRowContext(ctx, `SELECT metadata_json FROM sessions WHERE id = ?`, session.ID).Scan(&storedJSON); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return fmt.Errorf("load stored session metadata: %w", err)
	}
	var stored struct {
		Context map[string]interface{} `json:"context"`
	}
	if err := json.Unmarshal(storedJSON, &stored); err != nil || len(stored.Context) == 0 {
		return nil
	}
	value, ok := stored.Context[planmode.ContextKey]
	if !ok {
		return nil
	}
	if session.Metadata.Context == nil {
		session.Metadata.Context = make(map[string]interface{}, 1)
	}
	session.Metadata.Context[planmode.ContextKey] = value
	return nil
}

func (s *SQLiteSessionStorage) Load(ctx context.Context, sessionID string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return nil, ErrInvalidSession
	}
	// Pin metadata, prompt and the optional canonical repairs to one WAL
	// snapshot. Never borrow a second connection while holding this read tx.
	tx, err := sqliteutil.BeginReadTx(ctx, s.readPoolHandle())
	if err != nil {
		return nil, fmt.Errorf("begin session snapshot: %w", err)
	}
	defer tx.Rollback()
	session, err := loadSQLiteSessionMetadataTx(ctx, tx, sessionID)
	if err == sql.ErrNoRows {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	history, err := s.readPromptMessages(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}
	// Legacy self-heal: projections persisted before the fixed caps were
	// removed were trimmed to a tail window without any compaction summary.
	// Rebuild the model-visible history from the canonical transcript so those
	// sessions regain the request messages the cap silently dropped. Sessions
	// with a real compaction checkpoint are left untouched.
	if healed, healErr := s.healLegacyTruncatedProjection(ctx, tx, session, history); healErr != nil {
		logpkg.Debugf("[session-history] legacy projection self-heal skipped: session=%s err=%v", sessionID, healErr)
	} else if healed != nil {
		history = healed
	}
	if healed, healErr := s.healCompactedToolProjection(ctx, tx, sessionID, history); healErr != nil {
		logpkg.Debugf("[session-history] tool projection repair skipped: session=%s err=%v", sessionID, healErr)
	} else {
		history = healed
	}
	session.History = history
	session.HistoryLoaded = true
	if session.HeadOffset > len(history) {
		session.HeadOffset = len(history)
	}
	// Lazy legacy-title repair: compaction no longer edits titles and derived
	// titles are sticky, so repair persisted " · compact #N" markers and
	// compaction-summary titles on load. The repaired title is persisted on
	// the next Update (the same lazy-migration model used elsewhere).
	if needsLegacyTitleRepair(session.Metadata.TitleSource, session.Metadata.Title) {
		session.refreshDerivedTitle()
	}
	return session, nil
}

// LoadMetadata 只读 sessions 单行（含 state 与计数），不触碰 session_prompt_messages。
// 只需要「存在性 + 状态」的调用方（诊断审计、P2-9 对账）走这里，避免为一次判定
// 反序列化整段历史：会话库连接池恒为单连接，大会话上的一次 Load 会让启动期历史
// 分页与 /web/api/status 快照相互饿死。存在性/状态语义与 Load 完全一致。
func (s *SQLiteSessionStorage) LoadMetadata(ctx context.Context, sessionID string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sessionID == "" {
		return nil, ErrInvalidSession
	}
	// 只读：走读池（WAL 下与写并发；读池不可用时自动回落写池）。
	session, err := scanSQLiteSession(s.readPoolHandle().QueryRowContext(ctx, `
		SELECT `+sqliteSessionSelectColumns+`
		FROM sessions WHERE id = ?
	`, sessionID))
	if err == sql.ErrNoRows {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load sqlite session: %w", err)
	}
	return session, nil
}

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanSQLiteSession(row rowScanner) (*Session, error) {
	var session Session
	var state string
	var sessionGeneration int64
	var title, titleSource, summary string
	var tagsJSON, metadataJSON []byte
	var createdAt, updatedAt string
	var expiresAt, lastActivityAt sql.NullString
	if err := row.Scan(
		&session.ID, &session.UserID, &sessionGeneration, &state, &title, &titleSource, &summary,
		&session.CanonicalMessageCount, &session.HeadOffset, &tagsJSON,
		&metadataJSON, &createdAt, &updatedAt, &expiresAt, &lastActivityAt,
	); err != nil {
		return nil, err
	}
	session.SessionGeneration = sessionGeneration
	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &session.Metadata); err != nil {
			return nil, fmt.Errorf("decode session metadata: %w", err)
		}
	}
	session.State = SessionState(state)
	session.Metadata.Title = title
	session.Metadata.TitleSource = titleSource
	session.Metadata.Summary = summary
	session.Metadata.TotalTurns = session.CanonicalMessageCount
	if len(tagsJSON) > 0 {
		_ = json.Unmarshal(tagsJSON, &session.Metadata.Tags)
	}
	session.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	session.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	session.MetadataHasConversation = lastActivityAt.Valid
	session.LastActivityAt = session.CreatedAt
	if lastActivityAt.Valid {
		session.LastActivityAt, _ = time.Parse(time.RFC3339Nano, lastActivityAt.String)
	}
	if expiresAt.Valid && strings.TrimSpace(expiresAt.String) != "" {
		parsed, err := time.Parse(time.RFC3339Nano, expiresAt.String)
		if err != nil {
			return nil, fmt.Errorf("decode session expiry: %w", err)
		}
		session.ExpiresAt = &parsed
	}
	return &session, nil
}

func (s *SQLiteSessionStorage) loadPromptMessages(ctx context.Context, sessionID string) ([]types.Message, error) {
	return s.readPromptMessages(ctx, s.readPoolHandle(), sessionID)
}

func (s *SQLiteSessionStorage) readPromptMessages(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sessionID string) ([]types.Message, error) {
	// 只读：走读池（不受并发写阻塞）。
	//
	// 先取行数只为预分配 history 的容量：大会话下 append 增长会把整个
	// []types.Message 反复复制（2,146 行 ≈ 每个 Message 结构体 100+ 字节）。
	// COUNT(*) 走 (session_id, position) 主键前缀，成本可忽略。
	var rowCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM session_prompt_messages WHERE session_id = ?
	`, sessionID).Scan(&rowCount); err != nil {
		return nil, fmt.Errorf("count prompt projection: %w", err)
	}
	history, err := s.decodePromptMessages(ctx, db, sessionID, rowCount)
	if err != nil {
		return nil, err
	}
	// Only resume collapses legacy duplicate rows. Projection rebuilds must
	// retain the original positions and multiplicities.
	return collapseDuplicateMessages(history), nil
}

func (s *SQLiteSessionStorage) decodePromptMessages(ctx context.Context, db promptQueryer, sessionID string, rowCount int) ([]types.Message, error) {
	rows, err := s.queryPromptRows(ctx, db, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query prompt projection: %w", err)
	}
	defer rows.Close()
	history := make([]types.Message, 0, rowCount)
	for rows.Next() {
		// sql.RawBytes 直接引用驱动的行缓冲，不额外分配/拷贝 —— 该切片只在
		// 下一次 rows.Next() 之前有效，而这里紧接着就把它解码掉，不保留引用。
		//
		// 实测（大会话 2,146 行 / 11.56 MB）：`var payload []byte` 的逐行拷贝
		// 在 Scan 阶段产生 325 MB（约 29.7% 的 Load 成本），是整个冷启动
		// 分配峰值的第三大来源。改 RawBytes 后这部分归零。
		if err := rows.scan(); err != nil {
			return nil, fmt.Errorf("scan prompt projection: %w", err)
		}
		var message types.Message
		if err := json.Unmarshal(rows.payload, &message); err != nil {
			return nil, fmt.Errorf("decode prompt projection: %w", err)
		}
		history = append(history, message)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return history, nil
}

// healLegacyTruncatedProjection restores the model-visible history of sessions
// whose stored prompt projection was truncated by the removed fixed caps
// (HotHistoryMessages / HotHistoryBytes / MaxHotMessageBytes). Those messages
// still exist in the canonical transcript.
//
// A projection that is an exact identity tail of the canonical transcript and
// carries no compaction summary is a legacy cap artifact, not a model-driven
// compaction result: rebuild it from canonical. The healed projection is
// persisted on the next write through the normal identity-aligned rebuild
// path. Returns nil when no heal is needed.
func (s *SQLiteSessionStorage) healLegacyTruncatedProjection(ctx context.Context, tx *sql.Tx, session *Session, projection []types.Message) ([]types.Message, error) {
	if session == nil || len(projection) == 0 {
		return nil, nil
	}
	if session.CanonicalMessageCount <= len(projection) {
		return nil, nil
	}
	// 逐条比对 canonical 尾部以确认是否 cap 残留。
	//
	// 性能记录（勿重复踩坑）：
	//   - 曾尝试"只读尾部 len(projection) 行"（ORDER BY seq DESC LIMIT）来降低
	//     解码量，实测在 compact 后的大会话上反而产生 558 MB 累计分配
	//     （loadCanonicalTailReadOnly 87.7%），而原来的全量读取只有 78 MB。
	//     原因是 Load 会被反复调用（每个状态查询一次），每次都要重新读尾部；
	//     而全量读取只在确认是 cap 残留后才发生（极少数会话、一次性）。
	//   - 也尝试过用"投影长度 == 旧上限"或"canonical 规模"做廉价指纹，
	//     均被数据否证：需要自愈的会话投影长度是 1~201，不需要自愈的
	//     canonical 最小只有 10 行。
	//
	// 因此保留最直白的实现：先排除 compaction 投影（绝大多数大会话在此返回），
	// 再对剩余极少数会话做一次全量读取。
	for index := range projection {
		if strings.EqualFold(strings.TrimSpace(projection[index].Metadata.GetString("context_stage", "")), "compaction") {
			return nil, nil
		}
	}
	canonical, err := s.loadCanonicalMessagesTx(ctx, tx, session.ID)
	if err != nil {
		return nil, err
	}
	if !isLegacyCapTrimmedTail(projection, canonical) {
		return nil, nil
	}
	return canonical, nil
}

// isLegacyCapTrimmedTail reports whether projection is exactly the newest
// len(projection) messages of canonical (by role+content identity) and starts
// after the transcript's first message. The removed caps always kept the newest
// messages, so their artifacts are exactly such tails; append-only growth keeps
// them aligned with the transcript tail. A non-prefix replacement (compaction
// summary, rewritten middle) is not a tail and is left untouched.
func isLegacyCapTrimmedTail(projection, canonical []types.Message) bool {
	if len(projection) == 0 || len(canonical) <= len(projection) {
		return false
	}
	start := len(canonical) - len(projection)
	if start <= 0 {
		return false
	}
	for offset := range projection {
		if !messageIdentityEqual(projection[offset], canonical[start+offset]) {
			return false
		}
	}
	return true
}

// loadCanonicalMessagesTx reads the full canonical transcript (session_messages)
// in sequence order. It is used to rebuild the bounded prompt projection from
// the source of truth instead of a caller-supplied history that may be stale or
// shorter than the stored projection (e.g. a CLI exit sync with an outdated
// in-memory projection that would otherwise drop the newest turn).
func (s *SQLiteSessionStorage) loadCanonicalMessagesTx(ctx context.Context, tx *sql.Tx, sessionID string) ([]types.Message, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT payload_json, artifact_path, byte_count, sha256
		FROM session_messages
		WHERE session_id = ?
		ORDER BY seq ASC
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query canonical messages for projection rebuild: %w", err)
	}
	defer rows.Close()
	return s.scanCanonicalMessages(rows)
}

// loadCanonicalMessagesReadOnly is the read-pool variant used by the legacy
// projection self-heal on the Load path (no write transaction available).
func (s *SQLiteSessionStorage) loadCanonicalMessagesReadOnly(ctx context.Context, sessionID string) ([]types.Message, error) {
	rows, err := s.readPoolHandle().QueryContext(ctx, `
		SELECT payload_json, artifact_path, byte_count, sha256
		FROM session_messages
		WHERE session_id = ?
		ORDER BY seq ASC
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query canonical messages: %w", err)
	}
	defer rows.Close()
	return s.scanCanonicalMessages(rows)
}

func (s *SQLiteSessionStorage) scanCanonicalMessages(rows *sql.Rows) ([]types.Message, error) {
	var messages []types.Message
	for rows.Next() {
		var inline []byte
		var artifact sql.NullString
		var byteCount int
		var digest string
		if err := rows.Scan(&inline, &artifact, &byteCount, &digest); err != nil {
			return nil, fmt.Errorf("scan canonical message for projection rebuild: %w", err)
		}
		payload, err := s.readCanonicalPayload(inline, artifact, byteCount, digest)
		if err != nil {
			return nil, err
		}
		var message types.Message
		if err := json.Unmarshal(payload, &message); err != nil {
			return nil, fmt.Errorf("decode canonical message for projection rebuild: %w", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The rebuild input is normalized as well so the repaired projection is
	// persisted on the next write of the same transaction.
	return collapseDuplicateMessages(messages), nil
}

// loadPromptProjectionMessagesTx 读取当前持久化的 prompt 投影（模型可见的完整
// 历史），不参与任何 prefix 比对。
//
// 与 loadMatchingPromptRowsTx 的区别是关键的：后者只要首条消息与入参不一致就
// 整体返回空（用于判断"投影是否就是调用方这份历史"），而本函数回答的是另一个
// 问题——"表里现在到底存着什么"。有界重建必须以已存投影为基线，否则压缩摘要
// （只存在于投影、canonical 里没有）会在重建时被抹掉。
func (s *SQLiteSessionStorage) loadPromptProjectionMessagesTx(ctx context.Context, tx *sql.Tx, sessionID string) ([]types.Message, error) {
	return s.decodePromptMessages(ctx, tx, sessionID, 0)
}

// rebuildProjectionFromStoredBaseTx 以**已存的 prompt 投影**为基线，只把 canonical
// 中尚未进入投影的最新尾部追加进去，返回重建后的模型可见历史。
//
// 这是 default 分支的首选路径，替代"整段 canonical 重建"。两者的区别是本质性的：
//   - session_messages 是事实来源（append-only、无压缩边界、可到 18k 条）；
//   - session_prompt_messages 是模型视图（「一条 compaction 摘要 + 保留尾巴」，有界）。
//
// 用前者重建后者必然冲掉压缩边界：canonical 里**没有**摘要行（摘要只在投影里），
// 所以任何"从 canonical 重建"都会把摘要删掉，模型随即丢失压缩前的上下文，并对
// 整段原始历史重新做一次昂贵的压缩。同时投影会失去上限（实测 724 行 → 18,528 行），
// 经 applyStoredPromptProjection 挂回 session.History 后在 Go 堆里常驻 157 MB
// （gc=1 后仍 inuse）。
//
// 返回 (source, true) 表示可以用该 source 直接写投影；(nil, false) 表示无法在有界
// 前提下安全推进，调用方保留原有语义（继续走全量路径）。
//
// 判定顺序：
//  1. 投影为空 → 无法作为基线，交回调用方（新建/空会话没有压缩边界可保）；
//  2. 用 identity 对齐已存投影与 canonical 尾部，只取投影尚未覆盖的最新消息；
//  3. 若无法锚定（投影与 canonical 尾部无共同消息），保守保留原投影不动 ——
//     模型可能暂时看不到最新一轮，但压缩摘要绝不丢失，且不会把内存放大。
//     这条路径会计入 canonicalBoundedFallbacks 供观测。
func (s *SQLiteSessionStorage) rebuildProjectionFromStoredBaseTx(
	ctx context.Context,
	tx *sql.Tx,
	session *Session,
	appendedRows []types.Message,
) ([]types.Message, bool) {
	if session == nil {
		return nil, false
	}
	// base 必须来自**表里已存的投影**，不能依赖 promptRows：loadMatchingPromptRowsTx
	// 在第一条消息就对不上时整体返回空（调用方递来的是全量/过期窗口，首条必然不同），
	// 而压缩摘要恰恰只存在于这份投影中。用 promptRows 当基线等于在事故现场又把
	// 基线丢掉一次。
	base, err := s.loadPromptProjectionMessagesTx(ctx, tx, session.ID)
	if err != nil || len(base) == 0 {
		return nil, false
	}
	// 只在投影**携带压缩边界**时接管。没有 compaction 行的投影是普通的增长型
	// 投影，整段重建不会丢失任何语义，交回原有路径（proven / 全量）以免改变
	// 它们已锁定的行为。
	checkpoint := -1
	for index := len(base) - 1; index >= 0; index-- {
		if strings.EqualFold(strings.TrimSpace(base[index].Metadata.GetString("context_stage", "")), "compaction") {
			checkpoint = index
			break
		}
	}
	if checkpoint < 0 {
		return nil, false
	}
	// If no row has been appended since compaction, the last retained
	// request may PRECEDE an entire batch of omitted tools. It is not a
	// canonical cursor. Only rows inserted by this transaction are new.
	tailID := base[checkpoint].Metadata.GetString("replacement_tail_message_id", "")
	if checkpoint == len(base)-1 || (tailID != "" && tailID == types.MessageID(base[len(base)-1])) {
		return append(base, appendedRows...), true
	}
	// Load heals in memory. Reapply the same proof to the persisted base
	// before appending, or the next ordinary update would undo the repair.
	if healed, healErr := s.healCompactedToolProjection(ctx, tx, session.ID, base); healErr == nil {
		base = healed
	}
	// One extra row makes a truncated tail detectable (same convention as
	// canonicalAppendStartTx): a tail exhausted without an anchor is not
	// trustworthy enough to decide what is missing.
	tail, err := s.loadCanonicalTailMessages(ctx, tx, session.ID, len(session.History)+1)
	if err != nil || len(tail) == 0 {
		// Read failure or empty transcript: keep the stored projection intact.
		s.canonicalBoundedFallbacks.Add(1)
		return base, true
	}
	// 定位 base 的**最后一条**消息在 canonical 尾部中的位置：base 的保留段是
	// 转录的一个后缀（摘要行只存在于投影、不在 canonical，所以 base 不是转录的
	// 连续子序列，不能用 identityAlignedAppendStart 的方向）。
	//
	// 注意：identityAlignedAppendStart(history, tail) 返回的是 history 里的下标
	// （"从 history 的哪里开始追加到 canonical"），直接拿它当 tail 的下标会把
	// 已存在于投影的消息再追加一遍 —— 实测会把 21 行膨胀成 200 行。
	lastIndex := projectionTailIndex(base[len(base)-1], tail)
	if lastIndex < 0 {
		// 投影的尾部在转录中找不到：无法安全判断缺了什么，保留原投影不动。
		s.canonicalBoundedFallbacks.Add(1)
		return base, true
	}
	if lastIndex == len(tail)-1 {
		// 投影已经覆盖到转录最新一行：无需追加。
		return base, true
	}
	// 只追加转录中位于投影末尾之后的新消息。
	appended := make([]types.Message, 0, len(base)+len(tail)-lastIndex-1)
	appended = append(appended, base...)
	appended = append(appended, tail[lastIndex+1:]...)
	return appended, true
}

// Tool-only assistant rows often have empty content, and different tools can
// return identical text. Matching either by role and text can skip entire
// batches between checkpoints, leaving a call paired with another call's output.
func projectionTailIndex(last types.Message, tail []types.Message) int {
	fallback := -1
	for i := len(tail) - 1; i >= 0; i-- {
		row := tail[i]
		if !messageIdentityEqual(last, row) || last.ToolCallID != row.ToolCallID {
			continue
		}
		if transcriptCommitMessageEqual(last, row) {
			return i
		}
		// Admission can reissue the user message ID for the same turn.
		// Prefer the original ID when both copies exist.
		if fallback < 0 && last.Role == "user" && types.TurnID(last) != "" && types.TurnID(last) == types.TurnID(row) {
			fallback = i
		}
	}
	return fallback
}

// incomingHistoryReachesNewest reports whether the caller-supplied history ends
// at the newest canonical message (or at a message absent from the canonical
// transcript, e.g. a compaction summary). When false, the incoming history is a
// stale/truncated window of the canonical transcript that would regress the
// projection's newest message, so the projection must be rebuilt from the
// canonical instead. Messages are compared by role+content identity because
// reconstructed in-memory copies carry fresh timestamps/IDs that would make a
// structural comparison unreliable.
func incomingHistoryReachesNewest(incoming, canonical []types.Message) bool {
	if len(incoming) == 0 {
		return false
	}
	last := incoming[len(incoming)-1]
	for index := len(canonical) - 1; index >= 0; index-- {
		if messageIdentityEqual(last, canonical[index]) {
			// Found the last occurrence of this message in the canonical
			// transcript. Only if it is the transcript's newest message does
			// the incoming history represent a current view worth honoring.
			return index == len(canonical)-1
		}
	}
	// The last incoming message is absent from the canonical transcript: it is
	// a brand-new message (e.g. a compaction summary or a fresh append), so
	// honor the caller's replacement.
	return true
}

// incomingHistoryIsCanonicalSuffixTx performs the bounded read used by the
// fast projection path. One extra canonical row makes a stale window visible;
// the full path then reuses incomingHistoryIsCanonicalSuffix on the decoded
// transcript.
func (s *SQLiteSessionStorage) incomingHistoryIsCanonicalSuffixTx(ctx context.Context, tx *sql.Tx, sessionID string, incoming []types.Message) (bool, error) {
	if len(incoming) == 0 {
		return true, nil
	}
	tail, err := s.loadCanonicalTailMessages(ctx, tx, sessionID, len(incoming)+1)
	if err != nil {
		return false, err
	}
	return incomingHistoryIsCanonicalSuffix(incoming, tail), nil
}

// incomingHistoryIsCanonicalSuffix reports whether incoming is a contiguous
// suffix of canonical. A caller may omit a leading system seed, but it must
// not omit any row in the middle: a stale window that merely ends with a new
// message is not allowed to replace the stored prompt projection.
func incomingHistoryIsCanonicalSuffix(incoming, canonical []types.Message) bool {
	if len(incoming) == 0 {
		return true
	}
	// The leading system prompt is a stable model-view prefix, not necessarily
	// a canonical transcript row (the store may seed it only in the prompt
	// projection). Align the conversational body, while still requiring every
	// non-system row in the middle to be present.
	body := incoming
	for len(body) > 0 && strings.EqualFold(strings.TrimSpace(body[0].Role), "system") {
		body = body[1:]
	}
	if len(body) == 0 {
		return true
	}
	start := len(canonical) - len(body)
	if start < 0 {
		return false
	}
	for index := range body {
		if !transcriptCommitMessageEqual(body[index], canonical[start+index]) {
			return false
		}
	}
	return true
}

// incomingHistoryDeclaresProjectionReplacement reports whether the caller has
// explicitly declared that its history is a deliberate replacement rather than
// an append-only view of canonical. Compaction summaries and rewind writes keep
// this authority even when the replacement is not a canonical prefix.
func incomingHistoryDeclaresProjectionReplacement(session *Session) bool {
	if session == nil {
		return false
	}
	if session.HistoryReplaced || session.HistoryTruncated {
		return true
	}
	for _, message := range session.History {
		stage := strings.ToLower(strings.TrimSpace(message.Metadata.GetString(types.MetadataKeyContextStage, "")))
		if stage == "compaction" {
			return true
		}
	}
	return false
}

func transcriptCommitMessageEqual(a, b types.Message) bool {
	if left, right := canonicalMessageID(a), canonicalMessageID(b); left != "" && right != "" && left != right {
		return false
	}
	return canonicalMessageSubstanceOf(a) == canonicalMessageSubstanceOf(b)
}

func messageIdentityEqual(a, b types.Message) bool {
	return a.Role == b.Role && a.Content == b.Content
}

func encodeMessages(messages []types.Message) ([]encodedSessionMessage, error) {
	encoded := make([]encodedSessionMessage, 0, len(messages))
	for index := range messages {
		payload, err := json.Marshal(messages[index])
		if err != nil {
			return nil, fmt.Errorf("encode message %d: %w", index, err)
		}
		encoded = append(encoded, encodedSessionMessage{
			message: messages[index],
			payload: payload,
			size:    len(payload),
		})
	}
	return encoded, nil
}

func encodedMessages(messages []encodedSessionMessage) []types.Message {
	result := make([]types.Message, len(messages))
	for index := range messages {
		result[index] = messages[index].message
	}
	return result
}

func promptRowMessages(rows []promptProjectionRow) []types.Message {
	result := make([]types.Message, len(rows))
	for index := range rows {
		result[index] = rows[index].encoded.message
	}
	return result
}

func applyStoredPromptProjection(session *Session, projection []types.Message) {
	if session == nil {
		return
	}
	// Consume the one-shot replacement only after the transaction commits.
	session.ClearHistoryReplaced()
	if !session.HistoryLoaded {
		return
	}
	session.History = projection
	if session.HeadOffset > len(session.History) {
		session.HeadOffset = len(session.History)
	}
}

func (s *SQLiteSessionStorage) loadMatchingPromptRowsTx(ctx context.Context, tx *sql.Tx, sessionID string, history []types.Message, encoder *promptPayloadEncoder) ([]promptProjectionRow, bool, error) {
	if encoder == nil {
		encoder = newPromptPayloadEncoder()
	}
	rows, err := s.queryPromptRows(ctx, tx, sessionID)
	if err != nil {
		return nil, false, fmt.Errorf("query current prompt projection: %w", err)
	}
	defer rows.Close()
	result := make([]promptProjectionRow, 0, min(len(history), 16))
	for rows.Next() {
		if err := rows.scan(); err != nil {
			return nil, false, fmt.Errorf("scan current prompt projection: %w", err)
		}
		index := len(result)
		if index >= len(history) {
			return nil, false, rows.verifyRemainingRefs()
		}
		incoming, err := encoder.encode(history[index])
		if err != nil {
			return nil, false, fmt.Errorf("encode message %d: %w", index, err)
		}
		if !bytes.Equal(rows.payload, incoming) {
			return nil, false, rows.verifyRemainingRefs()
		}
		result = append(result, promptProjectionRow{
			position: rows.position,
			encoded: encodedSessionMessage{
				message: history[index],
				size:    rows.size,
			},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return result, true, nil
}

func (s *SQLiteSessionStorage) loadPromptRowsTx(ctx context.Context, tx *sql.Tx, sessionID string) ([]promptProjectionRow, error) {
	rows, err := s.queryPromptRows(ctx, tx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query prompt projection rows: %w", err)
	}
	defer rows.Close()
	var result []promptProjectionRow
	for rows.Next() {
		var row promptProjectionRow
		if err := rows.scan(); err != nil {
			return nil, fmt.Errorf("scan prompt projection row: %w", err)
		}
		if err := json.Unmarshal(rows.payload, &row.encoded.message); err != nil {
			return nil, fmt.Errorf("decode prompt projection row: %w", err)
		}
		row.position, row.encoded.size = rows.position, rows.size
		result = append(result, row)
	}
	return result, rows.Err()
}

// appendPromptMessageTx appends one message to the persisted prompt projection.
//
// The projection is lossless and has no fixed message/byte budget: dropping
// request messages or truncating tool payloads here silently removed context
// the model had already seen, and the truncated history could never reach the
// compaction trigger. Context pressure is resolved by model-driven compaction
// (see internal/compactruntime), not by this storage layer.
func (s *SQLiteSessionStorage) appendPromptMessageTx(ctx context.Context, tx *sql.Tx, sessionID string, seq int, rows []promptProjectionRow, message types.Message, encoder *promptPayloadEncoder) ([]promptProjectionRow, error) {
	if encoder == nil {
		encoder = newPromptPayloadEncoder()
	}
	payload, err := encoder.encode(message)
	if err != nil {
		return nil, err
	}
	nextPosition := 0
	if len(rows) > 0 {
		nextPosition = rows[len(rows)-1].position + 1
	}
	args := s.promptInsertArgs(sessionID, nextPosition, seq, message, payload)
	if err := checkPromptInsert(tx.ExecContext(ctx, s.promptInsertSQL(), args...)); err != nil {
		return nil, fmt.Errorf("append prompt projection: %w", err)
	}
	return append(rows, promptProjectionRow{
		position: nextPosition,
		encoded:  encodedSessionMessage{message: message, size: len(payload)},
	}), nil
}

func (s *SQLiteSessionStorage) replacePromptMessagesTx(ctx context.Context, tx *sql.Tx, sessionID string, lastSeq int, messages []encodedSessionMessage) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_prompt_messages WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("clear prompt projection: %w", err)
	}
	statement, err := tx.PrepareContext(ctx, s.promptInsertSQL())
	if err != nil {
		return fmt.Errorf("prepare prompt projection insert: %w", err)
	}
	defer statement.Close()
	for index := range messages {
		seq := lastSeq - len(messages) + index + 1
		args := s.promptInsertArgs(sessionID, index, seq, messages[index].message, messages[index].payload)
		if err := checkPromptInsert(statement.ExecContext(ctx, args...)); err != nil {
			return fmt.Errorf("insert prompt projection message %d: %w", index, err)
		}
	}
	return nil
}

func (s *SQLiteSessionStorage) insertCanonicalMessageTx(ctx context.Context, tx *sql.Tx, sessionID string, seq int, message types.Message) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode canonical message %d: %w", seq, err)
	}
	return s.insertCanonicalEncodedTx(ctx, tx, sessionID, seq, encodedSessionMessage{
		message: message,
		payload: payload,
		size:    len(payload),
	})
}

func (s *SQLiteSessionStorage) insertCanonicalEncodedTx(ctx context.Context, tx *sql.Tx, sessionID string, seq int, encoded encodedSessionMessage) error {
	sum := sha256.Sum256(encoded.payload)
	digest := hex.EncodeToString(sum[:])
	var inlinePayload interface{} = encoded.payload
	var artifactPath interface{}
	if encoded.size > s.cfg.MaxInlineMessageBytes {
		relativePath, created, err := s.writeMessageArtifact(sessionID, digest, encoded.payload)
		if err != nil {
			return err
		}
		if created {
			trackCreatedArtifact(ctx, relativePath)
		}
		inlinePayload = nil
		artifactPath = relativePath
	}
	preview, err := s.encodePreviewMessage(encoded.message)
	if err != nil {
		return err
	}
	// preview_json is only a render/listing fast path. When it is byte-for-byte
	// identical to the canonical payload it adds no information: readers already
	// fall back to payload_json when preview_json is NULL/empty. Keep the
	// bounded preview only for messages that actually needed truncation.
	var previewPayload interface{} = preview.payload
	if bytes.Equal(preview.payload, encoded.payload) {
		previewPayload = nil
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO session_messages(
			session_id, seq, payload_json, artifact_path, preview_json, byte_count, sha256, created_at,
			role, turn_id, tool_call_count, tool_result, content_part_count, identity_hash
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, sessionID, seq, inlinePayload, artifactPath, previewPayload, encoded.size, digest,
		time.Now().UTC().Format(time.RFC3339Nano), encoded.message.Role, types.TurnID(encoded.message), len(encoded.message.ToolCalls),
		boolToSQLiteInt(strings.EqualFold(strings.TrimSpace(encoded.message.Role), "tool")), len(encoded.message.ContentParts),
		canonicalMessageIdentityHash(encoded.message))
	if err != nil {
		return fmt.Errorf("insert canonical message %d: %w", seq, err)
	}
	return nil
}

func boolToSQLiteInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (s *SQLiteSessionStorage) writeMessageArtifact(sessionID, digest string, payload []byte) (string, bool, error) {
	baseDir := s.cfg.Dir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Dir(s.cfg.Path)
	}
	relativePath := filepath.Join("session-artifacts", sanitizeSessionID(sessionID), digest+".json")
	absolutePath := filepath.Join(baseDir, relativePath)
	if _, err := os.Stat(absolutePath); err == nil {
		return relativePath, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(absolutePath), 0o755); err != nil {
		return "", false, fmt.Errorf("create session artifact directory: %w", err)
	}
	temporaryPath := absolutePath + ".tmp"
	if err := os.WriteFile(temporaryPath, payload, 0o600); err != nil {
		return "", false, fmt.Errorf("write session message artifact: %w", err)
	}
	if err := os.Rename(temporaryPath, absolutePath); err != nil {
		_ = os.Remove(temporaryPath)
		if _, statErr := os.Stat(absolutePath); statErr == nil {
			return relativePath, false, nil
		}
		return "", false, fmt.Errorf("publish session message artifact: %w", err)
	}
	return relativePath, true, nil
}

// buildPromptProjection encodes the full model-visible history in transcript
// order, losslessly.
//
// This used to be a bounded "hot" projection that kept only the newest
// HotHistoryMessages / HotHistoryBytes and truncated oversized messages. That
// cap silently removed request messages and tool payloads, and because the
// model never saw a history beyond the cap, the auto-compaction trigger
// (window × ratio) could never fire. The projection is now the source of
// truth; only model-driven compaction rewrites it.
func (s *SQLiteSessionStorage) buildPromptProjection(messages []types.Message) ([]encodedSessionMessage, error) {
	if len(messages) == 0 {
		return nil, nil
	}
	projection := make([]encodedSessionMessage, 0, len(messages))
	for index := range messages {
		encoded, err := encodePromptMessage(messages[index])
		if err != nil {
			return nil, err
		}
		projection = append(projection, encoded)
	}
	return projection, nil
}

// encodePromptMessage serializes one message for the prompt projection without
// truncation. Tool calls, tool results and content parts must survive verbatim:
// a truncated projection removes exactly the context that model-driven
// compaction is supposed to summarize.
func encodePromptMessage(message types.Message) (encodedSessionMessage, error) {
	payload, err := json.Marshal(message)
	if err != nil {
		return encodedSessionMessage{}, fmt.Errorf("encode prompt message: %w", err)
	}
	return encodedSessionMessage{message: message, payload: payload, size: len(payload)}, nil
}

// promptPayloadEncoder serializes projection messages into a reusable buffer.
// Steady checkpoint validation compares the caller's history prefix with the
// stored projection row by row. json.Encoder has the same output contract as
// json.Marshal, while the reused buffer avoids allocating a fresh payload for
// every stored row. Callers must copy or use each payload before the next
// encode; projection writes consume it synchronously.
type promptPayloadEncoder struct {
	buffer  bytes.Buffer
	encoder *json.Encoder
}

func newPromptPayloadEncoder() *promptPayloadEncoder {
	encoder := &promptPayloadEncoder{}
	encoder.encoder = json.NewEncoder(&encoder.buffer)
	return encoder
}

func (e *promptPayloadEncoder) encode(message types.Message) ([]byte, error) {
	if e == nil {
		return nil, fmt.Errorf("prompt payload encoder is nil")
	}
	e.buffer.Reset()
	if err := e.encoder.Encode(message); err != nil {
		return nil, fmt.Errorf("encode prompt message: %w", err)
	}
	payload := e.buffer.Bytes()
	if n := len(payload); n > 0 && payload[n-1] == '\n' {
		payload = payload[:n-1]
	}
	return payload, nil
}

// maxCanonicalPreviewBytes bounds the canonical row preview_json column only.
// The preview is a UI/listing convenience and is never replayed into a model
// request, so it may be truncated; the prompt projection must not be.
const maxCanonicalPreviewBytes = 128 * 1024

func (s *SQLiteSessionStorage) encodePreviewMessage(message types.Message) (encodedSessionMessage, error) {
	payload, err := json.Marshal(message)
	if err != nil {
		return encodedSessionMessage{}, fmt.Errorf("encode hot message: %w", err)
	}
	if len(payload) <= maxCanonicalPreviewBytes {
		return encodedSessionMessage{message: message, payload: payload, size: len(payload)}, nil
	}

	bounded := *message.Clone()
	originalBytes := len(payload)
	contentBudget := maxCanonicalPreviewBytes / 2
	if contentBudget < 1024 {
		contentBudget = 1024
	}
	bounded.Content = truncateUTF8Middle(bounded.Content, contentBudget)
	for index := range bounded.ContentParts {
		part := &bounded.ContentParts[index]
		part.Text = truncateUTF8Middle(part.Text, contentBudget/2)
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(part.ImageURL)), "data:") {
			part.ImageURL = ""
		}
	}
	for index := range bounded.ToolCalls {
		arguments, marshalErr := json.Marshal(bounded.ToolCalls[index].Args)
		if marshalErr == nil && len(arguments) > contentBudget/2 {
			bounded.ToolCalls[index].Args = map[string]interface{}{
				"_session_storage_omitted": true,
				"_byte_count":              len(arguments),
			}
		}
		if len(bounded.ToolCalls[index].RawInput) > contentBudget/2 {
			bounded.ToolCalls[index].RawInput = truncateUTF8Middle(bounded.ToolCalls[index].RawInput, contentBudget/2)
		}
	}
	if bounded.Metadata == nil {
		bounded.Metadata = types.NewMetadata()
	}
	bounded.Metadata["session_storage_truncated"] = true
	bounded.Metadata["session_storage_original_bytes"] = originalBytes
	payload, err = json.Marshal(bounded)
	if err != nil {
		return encodedSessionMessage{}, fmt.Errorf("encode bounded hot message: %w", err)
	}
	if len(payload) > maxCanonicalPreviewBytes {
		minimal := types.Message{
			Role:       truncateUTF8Middle(bounded.Role, 256),
			Content:    truncateUTF8Middle(bounded.Content, max(maxCanonicalPreviewBytes-2048, 256)),
			ToolCallID: truncateUTF8Middle(bounded.ToolCallID, 512),
			Metadata: types.Metadata{
				"session_storage_truncated":      true,
				"session_storage_original_bytes": originalBytes,
			},
		}
		if stage := bounded.Metadata.GetString("context_stage", ""); stage != "" {
			minimal.Metadata["context_stage"] = truncateUTF8Middle(stage, 256)
		}
		// Prompt-cache freeze flags must survive hot-message bounding. Losing them
		// lets later Build/trim paths reclassify turn-context items into the tail.
		if bounded.Metadata.GetBool("context_snapshot", false) {
			minimal.Metadata["context_snapshot"] = true
		}
		if turnID := strings.TrimSpace(bounded.Metadata.GetString("context_turn_id", "")); turnID != "" {
			minimal.Metadata["context_turn_id"] = truncateUTF8Middle(turnID, 256)
		}
		toolCallLimit := min(len(bounded.ToolCalls), 16)
		rawInputBudget := max(maxCanonicalPreviewBytes/4/max(toolCallLimit, 1), 64)
		minimal.ToolCalls = make([]types.ToolCall, 0, toolCallLimit)
		for index := 0; index < toolCallLimit; index++ {
			minimal.ToolCalls = append(minimal.ToolCalls, types.ToolCall{
				ID:       truncateUTF8Middle(bounded.ToolCalls[index].ID, 512),
				Type:     truncateUTF8Middle(bounded.ToolCalls[index].Type, 128),
				Name:     truncateUTF8Middle(bounded.ToolCalls[index].Name, 512),
				Args:     map[string]interface{}{"_session_storage_omitted": true},
				RawInput: truncateUTF8Middle(bounded.ToolCalls[index].RawInput, rawInputBudget),
			})
		}
		bounded = minimal
		payload, err = json.Marshal(bounded)
		if err != nil {
			return encodedSessionMessage{}, fmt.Errorf("encode minimal hot message: %w", err)
		}
	}
	if len(payload) > maxCanonicalPreviewBytes {
		bounded.ToolCalls = nil
		bounded.Content = truncateUTF8Middle(bounded.Content, max(maxCanonicalPreviewBytes-1024, 64))
		payload, err = json.Marshal(bounded)
		if err != nil {
			return encodedSessionMessage{}, fmt.Errorf("encode final hot message: %w", err)
		}
	}
	return encodedSessionMessage{message: bounded, payload: payload, size: len(payload)}, nil
}

func truncateUTF8Middle(value string, maxBytes int) string {
	if maxBytes <= 0 || len(value) <= maxBytes {
		return value
	}
	marker := "\n...[session storage omitted middle content]...\n"
	if maxBytes <= len(marker)+8 {
		return string([]rune(value)[:min(len([]rune(value)), maxBytes/4)])
	}
	available := maxBytes - len(marker)
	headBytes := available / 2
	tailBytes := available - headBytes
	head := value[:headBytes]
	for !utf8.ValidString(head) && len(head) > 0 {
		head = head[:len(head)-1]
	}
	tail := value[len(value)-tailBytes:]
	for !utf8.ValidString(tail) && len(tail) > 0 {
		tail = tail[1:]
	}
	return head + marker + tail
}

func (s *SQLiteSessionStorage) AddMessage(ctx context.Context, sessionID string, message interface{}) error {
	msg, ok := message.(types.Message)
	if !ok {
		return ErrInvalidMessageType
	}
	return s.AddMessageWithLimit(ctx, sessionID, msg, 0)
}

func (s *SQLiteSessionStorage) AddMessageWithLimit(ctx context.Context, sessionID string, message types.Message, maxHistory int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, tx, tracker, err := s.beginWriteTx(ctx)
	if err != nil {
		return fmt.Errorf("begin append session message: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			s.rollbackWriteTx(tx, tracker)
		}
	}()
	session, err := loadSQLiteSessionMetadataTx(ctx, tx, sessionID)
	if err == sql.ErrNoRows {
		return ErrSessionNotFound
	}
	if err != nil {
		return err
	}
	if err := ensureSessionActiveTx(ctx, tx, sessionID); err != nil {
		return err
	}
	promptRows, err := s.loadPromptRowsTx(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	session.History = make([]types.Message, 0, len(promptRows))
	for index := range promptRows {
		session.History = append(session.History, promptRows[index].encoded.message)
	}
	session.HistoryLoaded = true
	count := session.CanonicalMessageCount + 1
	// AddMessage stamps the message and turn IDs. Persist that exact value
	// on both paths, even if the caller passed a nil metadata map.
	session.AddMessage(message)
	message = session.History[len(session.History)-1]
	if err := s.insertCanonicalMessageTx(ctx, tx, sessionID, count, message); err != nil {
		return err
	}
	session.Metadata.HistoryRevision++
	session.CanonicalMessageCount = count
	session.Metadata.TotalTurns = count
	_ = maxHistory // Fixed history caps are removed; only compaction may shrink history.
	projectionRows, projectionErr := s.appendPromptMessageTx(ctx, tx, sessionID, count, promptRows, message, newPromptPayloadEncoder())
	if projectionErr != nil {
		return projectionErr
	}
	session.History = make([]types.Message, 0, len(projectionRows))
	for index := range projectionRows {
		session.History = append(session.History, projectionRows[index].encoded.message)
	}
	if session.HeadOffset > len(session.History) {
		session.HeadOffset = len(session.History)
	}
	if err := s.upsertSessionMetadataTx(ctx, tx, session, count); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit append session message: %w", err)
	}
	committed = true
	return nil
}

func loadSQLiteSessionMetadataTx(ctx context.Context, tx *sql.Tx, sessionID string) (*Session, error) {
	return scanSQLiteSession(tx.QueryRowContext(ctx, `
		SELECT `+sqliteSessionSelectColumns+`
		FROM sessions WHERE id = ?
	`, sanitizeSessionID(sessionID)))
}

func (s *SQLiteSessionStorage) GetRecentMessages(ctx context.Context, sessionID string, limit int) ([]types.Message, error) {
	page, err := s.GetMessagePage(ctx, sessionID, 0, limit)
	if err != nil {
		return nil, err
	}
	return page.Messages, nil
}

// GetMessagePage returns a render-oriented history page: repeated rows written
// by the pre-fix append arithmetic are collapsed so resume/history views do
// not replay them.
func (s *SQLiteSessionStorage) GetMessagePage(ctx context.Context, sessionID string, beforeSeq, limit int) (*SessionHistoryPage, error) {
	return s.getMessagePage(ctx, sessionID, beforeSeq, limit, true)
}

// GetCanonicalMessagePage returns raw canonical rows without the render-time
// duplicate collapse. Turn capture receipts hash every stored seq in their
// range, so canonical consumers must observe the full ledger.
func (s *SQLiteSessionStorage) GetCanonicalMessagePage(ctx context.Context, sessionID string, beforeSeq, limit int) (*SessionHistoryPage, error) {
	return s.getMessagePage(ctx, sessionID, beforeSeq, limit, false)
}

func (s *SQLiteSessionStorage) getMessagePage(ctx context.Context, sessionID string, beforeSeq, limit int, collapseDuplicates bool) (*SessionHistoryPage, error) {
	if limit <= 0 || limit > s.cfg.HistoryPageMessages {
		limit = s.cfg.HistoryPageMessages
	}
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return nil, ErrInvalidSession
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT message_count FROM sessions WHERE id = ?`, sessionID).Scan(&total); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrSessionNotFound
		}
		return nil, fmt.Errorf("load history page message count: %w", err)
	}
	upperBound := total + 1
	if beforeSeq > 0 && beforeSeq < upperBound {
		upperBound = beforeSeq
	}
	// 只读：走读池（列表预览同样不得被写事务排队）。
	rows, err := s.readPoolHandle().QueryContext(ctx, `
		SELECT seq, payload_json, artifact_path, preview_json, byte_count, sha256
		FROM session_messages
		WHERE session_id = ? AND seq < ?
		ORDER BY seq DESC
		LIMIT ?
	`, sessionID, upperBound, limit)
	if err != nil {
		return nil, fmt.Errorf("query canonical messages: %w", err)
	}
	defer rows.Close()
	messages := make([]types.Message, 0, limit)
	sequences := make([]int, 0, limit)
	usedBytes := 0
	for rows.Next() {
		var sequence int
		var inline []byte
		var artifact sql.NullString
		var preview []byte
		var byteCount int
		var digest string
		if err := rows.Scan(&sequence, &inline, &artifact, &preview, &byteCount, &digest); err != nil {
			return nil, fmt.Errorf("scan canonical message: %w", err)
		}
		payload := preview
		remainingBytes := s.cfg.HistoryPageBytes - usedBytes
		if byteCount <= remainingBytes || len(preview) == 0 {
			payload, err = s.readCanonicalPayload(inline, artifact, byteCount, digest)
			if err != nil {
				return nil, err
			}
		} else if len(messages) > 0 && len(preview) > remainingBytes {
			break
		}
		var message types.Message
		if err := json.Unmarshal(payload, &message); err != nil {
			return nil, fmt.Errorf("decode canonical message: %w", err)
		}
		messages = append(messages, message)
		sequences = append(sequences, sequence)
		usedBytes += len(payload)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(messages)-1; left < right; left, right = left+1, right-1 {
		messages[left], messages[right] = messages[right], messages[left]
		sequences[left], sequences[right] = sequences[right], sequences[left]
	}
	if collapseDuplicates {
		// History pages are a render path too: repeats of the same message
		// identity must not be shown twice. The stored rows stay untouched, so
		// paging keeps its seq cursors.
		messages, sequences = collapseDuplicateTranscriptRows(messages, sequences)
	}
	page := &SessionHistoryPage{Messages: messages, Total: total}
	if len(sequences) > 0 {
		page.FirstSeq = sequences[0]
		page.LastSeq = sequences[len(sequences)-1]
		page.HasMore = page.FirstSeq > 1
		if page.HasMore {
			page.NextBeforeSeq = page.FirstSeq
		}
	}
	return page, nil
}

func (s *SQLiteSessionStorage) MessageCount(ctx context.Context, sessionID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT message_count FROM sessions WHERE id = ?`, sanitizeSessionID(sessionID)).Scan(&count)
	if err == sql.ErrNoRows {
		return 0, ErrSessionNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("load session message count: %w", err)
	}
	return count, nil
}

func (s *SQLiteSessionStorage) StreamMessages(ctx context.Context, sessionID string, visit func(seq int, message types.Message) error) error {
	if visit == nil {
		return fmt.Errorf("history visitor cannot be nil")
	}
	sessionID = sanitizeSessionID(sessionID)
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return ErrSessionNotFound
		}
		return fmt.Errorf("check streamed session existence: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, payload_json, artifact_path, byte_count, sha256
		FROM session_messages WHERE session_id = ? ORDER BY seq ASC
	`, sessionID)
	if err != nil {
		return fmt.Errorf("stream canonical messages: %w", err)
	}
	defer rows.Close()
	var previous types.Message
	havePrevious := false
	for rows.Next() {
		var sequence, byteCount int
		var inline []byte
		var artifact sql.NullString
		var digest string
		if err := rows.Scan(&sequence, &inline, &artifact, &byteCount, &digest); err != nil {
			return fmt.Errorf("scan streamed canonical message: %w", err)
		}
		payload, err := s.readCanonicalPayload(inline, artifact, byteCount, digest)
		if err != nil {
			return err
		}
		var message types.Message
		if err := json.Unmarshal(payload, &message); err != nil {
			return fmt.Errorf("decode streamed canonical message %d: %w", sequence, err)
		}
		// Visitors consume the transcript (exports, rebuilds): skip the repeats
		// written by the pre-fix append arithmetic exactly like the readers
		// above, and only when the rows are indistinguishable — a rewritten
		// retry keeps its id but must still reach the visitor.
		if havePrevious && duplicateMessageIdentity(previous, message) {
			continue
		}
		previous, havePrevious = message, true
		if err := visit(sequence, message); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return nil
}

func (s *SQLiteSessionStorage) StreamMessageJSON(ctx context.Context, sessionID string, visit func(seq int, info CanonicalMessageInfo, payload io.Reader) error) error {
	if visit == nil {
		return fmt.Errorf("canonical JSON visitor cannot be nil")
	}
	sessionID = sanitizeSessionID(sessionID)
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return ErrSessionNotFound
		}
		return fmt.Errorf("check streamed session existence: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, payload_json, artifact_path, preview_json, byte_count, sha256,
		       role, tool_call_count, tool_result, content_part_count
		FROM session_messages WHERE session_id = ? ORDER BY seq ASC
	`, sessionID)
	if err != nil {
		return fmt.Errorf("stream canonical message JSON: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sequence, byteCount, toolCalls, toolResult, contentParts int
		var inline, preview []byte
		var artifact sql.NullString
		var digest, role string
		if err := rows.Scan(&sequence, &inline, &artifact, &preview, &byteCount, &digest,
			&role, &toolCalls, &toolResult, &contentParts); err != nil {
			return fmt.Errorf("scan canonical message JSON: %w", err)
		}
		info := CanonicalMessageInfo{
			Role:             role,
			RoleKnown:        strings.TrimSpace(role) != "",
			ToolCallCount:    max(toolCalls, 0),
			ToolResult:       toolResult == 1,
			ContentPartCount: max(contentParts, 0),
			StatsKnown:       toolCalls >= 0 && toolResult >= 0 && contentParts >= 0,
		}
		if !info.StatsKnown && len(preview) > 0 {
			var message types.Message
			if err := json.Unmarshal(preview, &message); err == nil {
				info.Role = message.Role
				info.RoleKnown = strings.TrimSpace(message.Role) != ""
			}
		}
		if len(inline) > 0 {
			if err := validateCanonicalPayload(inline, byteCount, digest); err != nil {
				return fmt.Errorf("validate canonical message %d: %w", sequence, err)
			}
			if err := visit(sequence, info, bytes.NewReader(inline)); err != nil {
				return err
			}
			continue
		}
		if !artifact.Valid || strings.TrimSpace(artifact.String) == "" {
			return fmt.Errorf("canonical message %d payload is missing", sequence)
		}
		if err := s.streamCanonicalArtifact(ctx, artifact.String, byteCount, digest,
			func(reader io.Reader) error { return visit(sequence, info, reader) }); err != nil {
			return fmt.Errorf("stream canonical message %d artifact: %w", sequence, err)
		}
	}
	return rows.Err()
}

func (s *SQLiteSessionStorage) streamCanonicalArtifact(ctx context.Context, relativePath string, byteCount int, digest string, visit func(io.Reader) error) error {
	baseDir := s.cfg.Dir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Dir(s.cfg.Path)
	}
	file, err := os.Open(filepath.Join(baseDir, relativePath))
	if err != nil {
		return err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil {
		return err
	} else if byteCount > 0 && info.Size() != int64(byteCount) {
		return fmt.Errorf("canonical message artifact size mismatch")
	}
	hasher := sha256.New()
	reader := io.TeeReader(&contextBoundReader{ctx: ctx, reader: file}, hasher)
	if err := visit(reader); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return err
	}
	if digest != "" && hex.EncodeToString(hasher.Sum(nil)) != digest {
		return fmt.Errorf("canonical message artifact checksum mismatch")
	}
	return nil
}

type contextBoundReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextBoundReader) Read(payload []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(payload)
}

func (s *SQLiteSessionStorage) readCanonicalPayload(inline []byte, artifact sql.NullString, byteCount int, digest string) ([]byte, error) {
	if len(inline) > 0 {
		if err := validateCanonicalPayload(inline, byteCount, digest); err != nil {
			return nil, err
		}
		return inline, nil
	}
	if !artifact.Valid || strings.TrimSpace(artifact.String) == "" {
		return nil, fmt.Errorf("canonical message payload is missing")
	}
	baseDir := s.cfg.Dir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Dir(s.cfg.Path)
	}
	payload, err := os.ReadFile(filepath.Join(baseDir, artifact.String))
	if err != nil {
		return nil, fmt.Errorf("read canonical message artifact: %w", err)
	}
	if err := validateCanonicalPayload(payload, byteCount, digest); err != nil {
		return nil, err
	}
	return payload, nil
}

func validateCanonicalPayload(payload []byte, byteCount int, digest string) error {
	if byteCount > 0 && len(payload) != byteCount {
		return fmt.Errorf("canonical message payload size mismatch")
	}
	sum := sha256.Sum256(payload)
	if digest != "" && hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("canonical message payload checksum mismatch")
	}
	return nil
}

func (s *SQLiteSessionStorage) GetMessages(ctx context.Context, sessionID string) ([]interface{}, error) {
	messages, err := s.GetRecentMessages(ctx, sessionID, s.cfg.HistoryPageMessages)
	if err != nil {
		return nil, err
	}
	result := make([]interface{}, len(messages))
	for index := range messages {
		result[index] = messages[index]
	}
	return result, nil
}

func (s *SQLiteSessionStorage) List(ctx context.Context, userID string) ([]*Session, error) {
	return s.listMetadata(ctx, `WHERE user_id = ?`, []interface{}{userID}, 0, 0)
}

func (s *SQLiteSessionStorage) ListMetadataPage(ctx context.Context, userID string, limit, offset int) ([]*Session, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return s.listMetadata(ctx, `WHERE user_id = ?`, []interface{}{userID}, limit, offset)
}

func (s *SQLiteSessionStorage) ListWithState(ctx context.Context, userID string, state SessionState) ([]*Session, error) {
	return s.listMetadata(ctx, `WHERE user_id = ? AND state = ?`, []interface{}{userID, state}, 0, 0)
}

func (s *SQLiteSessionStorage) ListByTags(ctx context.Context, userID string, tags []string) ([]*Session, error) {
	if len(tags) == 0 {
		return nil, ErrInvalidTags
	}
	sessions, err := s.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	filtered := sessions[:0]
	for _, session := range sessions {
		matches := true
		for _, tag := range tags {
			if !session.HasTag(tag) {
				matches = false
				break
			}
		}
		if matches {
			filtered = append(filtered, session)
		}
	}
	return filtered, nil
}

func (s *SQLiteSessionStorage) ListAll(ctx context.Context, limit, offset int) ([]*Session, error) {
	return s.listMetadata(ctx, "", nil, limit, offset)
}

func (s *SQLiteSessionStorage) listMetadata(ctx context.Context, where string, args []interface{}, limit, offset int) ([]*Session, error) {
	query := `
		SELECT ` + sqliteSessionSelectColumns + `
		FROM sessions ` + where + ` ORDER BY COALESCE(last_activity_at, created_at) DESC, id ASC`
	if limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, limit, max(offset, 0))
	}
	// 只读：走读池（列表是最高频的读，不能被写事务排队）。
	rows, err := s.readPoolHandle().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list sqlite sessions: %w", err)
	}
	defer rows.Close()
	var sessions []*Session
	for rows.Next() {
		session, err := scanSQLiteSession(rows)
		if err != nil {
			return nil, fmt.Errorf("scan sqlite session listing: %w", err)
		}
		session.History = nil
		session.HistoryLoaded = false
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func (s *SQLiteSessionStorage) ListPreviews(ctx context.Context, userID string, limit, offset int) ([]*SessionPreview, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	// 只读：走读池（列表预览不得被写事务排队）。
	rows, err := s.readPoolHandle().QueryContext(ctx, `
		SELECT s.id, s.user_id, s.state, s.title, s.summary, s.message_count,
		       s.tags_json, s.created_at, s.updated_at,
		       COALESCE(
		           (SELECT m.created_at
		              FROM session_messages m
		             WHERE m.session_id = s.id
		               AND LOWER(COALESCE(m.role, '')) <> 'system'
		             ORDER BY m.seq DESC
		             LIMIT 1),
		           s.created_at
		       ) AS last_activity_at
		FROM sessions s WHERE s.user_id = ?
		ORDER BY last_activity_at DESC, s.id ASC LIMIT ? OFFSET ?
	`, userID, limit, max(offset, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	previews := make([]*SessionPreview, 0, limit)
	for rows.Next() {
		var preview SessionPreview
		var state, createdAt, updatedAt, lastActivityAt string
		var tagsJSON []byte
		if err := rows.Scan(&preview.ID, &preview.UserID, &state, &preview.Title,
			&preview.Summary, &preview.MessageCount, &tagsJSON, &createdAt, &updatedAt, &lastActivityAt); err != nil {
			return nil, fmt.Errorf("scan sqlite session preview: %w", err)
		}
		preview.State = SessionState(state)
		preview.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
		preview.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
		preview.LastActivityAt, _ = time.Parse(time.RFC3339Nano, lastActivityAt)
		if len(tagsJSON) > 0 {
			if err := json.Unmarshal(tagsJSON, &preview.Tags); err != nil {
				return nil, fmt.Errorf("decode sqlite session preview tags: %w", err)
			}
		}
		previews = append(previews, &preview)
	}
	return previews, rows.Err()
}

// SetSessionPurgeMemoryRequired controls whether newly-created purge journal
// entries wait for the separate memory store. Existing journal rows retain
// their original requirement so changing runtime wiring cannot weaken a
// deletion that is already draining.
func (s *SQLiteSessionStorage) SetSessionPurgeMemoryRequired(required bool) {
	if s == nil {
		return
	}
	s.memoryPurgeRequired.Store(required)
}

func purgeRecordFromRow(
	sessionID, state, reason string,
	sessionGeneration, purgeGeneration, memoryAckGeneration int64,
	memoryRequired int,
	updatedAt string,
) SessionPurgeRecord {
	updated, _ := time.Parse(time.RFC3339Nano, updatedAt)
	return SessionPurgeRecord{
		SessionID:          sessionID,
		SessionGeneration:  sessionGeneration,
		PurgeGeneration:    purgeGeneration,
		Generation:         purgeGeneration,
		Reason:             reason,
		State:              state,
		MemoryRequired:     memoryRequired != 0,
		MemoryAcknowledged: memoryAckGeneration == purgeGeneration && purgeGeneration > 0,
		UpdatedAt:          updated,
	}
}

// BeginSessionPurge atomically fences the canonical session and records the
// generation that the memory side must acknowledge. Repeating the call while
// the same session is draining returns the existing journal row.
func (s *SQLiteSessionStorage) BeginSessionPurge(ctx context.Context, sessionID, reason string) (SessionPurgeRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return SessionPurgeRecord{}, ErrInvalidSession
	}
	if err := ctx.Err(); err != nil {
		return SessionPurgeRecord{}, err
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return SessionPurgeRecord{}, fmt.Errorf("begin session purge fence: %w", err)
	}
	defer tx.Rollback()

	var purgeState string
	var sessionGeneration, currentPurgeGeneration int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(purge_state, 'active'),
		       COALESCE(session_generation, delete_generation, 0),
		       COALESCE(purge_generation, 0)
		FROM sessions WHERE id = ?
	`, sessionID).Scan(&purgeState, &sessionGeneration, &currentPurgeGeneration); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SessionPurgeRecord{}, ErrSessionNotFound
		}
		return SessionPurgeRecord{}, fmt.Errorf("read session purge state: %w", err)
	}

	if purgeState != "active" {
		if purgeState != "draining" {
			return SessionPurgeRecord{}, fmt.Errorf("%w: state=%s", ErrSessionPurgeInProgress, purgeState)
		}
		var record SessionPurgeRecord
		var memoryRequired, memoryAckGeneration int
		var purgeGeneration int64
		var updatedAt string
		err := tx.QueryRowContext(ctx, `
			SELECT session_id, session_generation, purge_generation, reason, state, memory_required,
			       memory_ack_generation, updated_at
			FROM session_purge_journal
			WHERE session_id = ?
		`, sessionID).Scan(
			&record.SessionID, &record.SessionGeneration, &purgeGeneration, &record.Reason, &record.State,
			&memoryRequired, &memoryAckGeneration, &updatedAt,
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return SessionPurgeRecord{}, fmt.Errorf("draining session %s has no purge journal", sessionID)
			}
			return SessionPurgeRecord{}, fmt.Errorf("read session purge journal: %w", err)
		}
		record.PurgeGeneration = purgeGeneration
		record.Generation = purgeGeneration
		record.MemoryRequired = memoryRequired != 0
		record.MemoryAcknowledged = int64(memoryAckGeneration) == purgeGeneration && purgeGeneration > 0
		record.UpdatedAt = purgeTime(updatedAt)
		if err := tx.Commit(); err != nil {
			return SessionPurgeRecord{}, fmt.Errorf("commit repeated session purge fence: %w", err)
		}
		return record, nil
	}

	if sessionGeneration <= 0 {
		sessionGeneration = 1
	}
	var priorPurgeGeneration int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(purge_generation, generation, 0)
		FROM session_purge_journal WHERE session_id = ?
	`, sessionID).Scan(&priorPurgeGeneration); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return SessionPurgeRecord{}, fmt.Errorf("read prior session purge generation: %w", err)
	}
	purgeGeneration := priorPurgeGeneration + 1
	if currentPurgeGeneration >= purgeGeneration {
		purgeGeneration = currentPurgeGeneration + 1
	}
	if purgeGeneration <= 0 {
		purgeGeneration = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET purge_state = 'draining',
		    purge_generation = ?,
		    session_generation = CASE
		        WHEN COALESCE(session_generation, delete_generation, 0) > 0
		        THEN session_generation
		        ELSE ?
		    END
		WHERE id = ? AND COALESCE(purge_state, 'active') = 'active'
	`, purgeGeneration, sessionGeneration, sessionID); err != nil {
		return SessionPurgeRecord{}, fmt.Errorf("fence session for purge: %w", err)
	}
	memoryRequired := s.memoryPurgeRequired.Load()
	memoryRequiredValue := 0
	if memoryRequired {
		memoryRequiredValue = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO session_purge_journal(
			session_id, generation, session_generation, purge_generation, reason, state, memory_required,
			memory_ack_generation, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, 'draining', ?, 0, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			generation = excluded.purge_generation,
			session_generation = excluded.session_generation,
			purge_generation = excluded.purge_generation,
			reason = excluded.reason,
			state = 'draining',
			memory_required = excluded.memory_required,
			memory_ack_generation = 0,
			created_at = excluded.created_at,
			updated_at = excluded.updated_at
	`, sessionID, purgeGeneration, sessionGeneration, purgeGeneration,
		strings.TrimSpace(reason), memoryRequiredValue, now, now); err != nil {
		return SessionPurgeRecord{}, fmt.Errorf("write session purge journal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return SessionPurgeRecord{}, fmt.Errorf("commit session purge fence: %w", err)
	}
	return SessionPurgeRecord{
		SessionID:         sessionID,
		SessionGeneration: sessionGeneration,
		PurgeGeneration:   purgeGeneration,
		Generation:        purgeGeneration,
		Reason:            strings.TrimSpace(reason),
		State:             "draining",
		MemoryRequired:    memoryRequired,
		UpdatedAt:         purgeTime(now),
	}, nil
}

// AcknowledgeSessionMemoryPurge records the memory-store side of a purge.
// Acknowledgements are generation-scoped and therefore safe to replay.
func (s *SQLiteSessionStorage) AcknowledgeSessionMemoryPurge(ctx context.Context, sessionID string, generation int64) error {
	if generation <= 0 {
		return fmt.Errorf("%w: invalid generation %d", ErrSessionPurgeGenerationMismatch, generation)
	}
	var sessionGeneration, purgeGeneration int64
	err := s.db.QueryRowContext(ctx, `
		SELECT session_generation, purge_generation
		FROM session_purge_journal WHERE session_id = ?
	`, sessionID).Scan(&sessionGeneration, &purgeGeneration)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		return fmt.Errorf("read session purge acknowledgement generations: %w", err)
	}
	if purgeGeneration != generation {
		return fmt.Errorf("%w: session=%s want=%d got=%d",
			ErrSessionPurgeGenerationMismatch, sessionID, purgeGeneration, generation)
	}
	return s.AcknowledgeSessionMemoryPurgeWithGenerations(
		ctx, sessionID, sessionGeneration, purgeGeneration)
}

// AcknowledgeSessionMemoryPurgeWithGenerations is the incarnation-qualified
// acknowledgement path. Both tokens are checked in the transaction so a
// delayed ack cannot be applied to a recreated session that reuses the ID.
func (s *SQLiteSessionStorage) AcknowledgeSessionMemoryPurgeWithGenerations(
	ctx context.Context,
	sessionID string,
	sessionGeneration, purgeGeneration int64,
) error {
	if sessionGeneration <= 0 || purgeGeneration <= 0 {
		return fmt.Errorf("%w: invalid session/purge generations %d/%d",
			ErrSessionPurgeGenerationMismatch, sessionGeneration, purgeGeneration)
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("begin session purge acknowledgement: %w", err)
	}
	defer tx.Rollback()
	var state string
	var storedSessionGeneration, storedPurgeGeneration, ackGeneration int64
	var memoryRequired int
	err = tx.QueryRowContext(ctx, `
		SELECT state, session_generation, purge_generation, memory_required, memory_ack_generation
		FROM session_purge_journal WHERE session_id = ?
	`, sessionID).Scan(
		&state, &storedSessionGeneration, &storedPurgeGeneration, &memoryRequired, &ackGeneration)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		return fmt.Errorf("read session purge acknowledgement: %w", err)
	}
	if storedSessionGeneration != sessionGeneration || storedPurgeGeneration != purgeGeneration {
		return fmt.Errorf("%w: session=%s want_session=%d got_session=%d want_purge=%d got_purge=%d",
			ErrSessionPurgeGenerationMismatch, sessionID, storedSessionGeneration, sessionGeneration,
			storedPurgeGeneration, purgeGeneration)
	}
	if state == "complete" || state == "purged" || ackGeneration == purgeGeneration {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit idempotent session purge acknowledgement: %w", err)
		}
		return nil
	}
	if state != "draining" {
		return fmt.Errorf("%w: state=%s", ErrSessionPurgeInProgress, state)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `
		UPDATE session_purge_journal
		SET memory_ack_generation = ?, updated_at = ?
		WHERE session_id = ? AND session_generation = ? AND purge_generation = ? AND state = 'draining'
	`, purgeGeneration, now, sessionID, sessionGeneration, purgeGeneration)
	if err != nil {
		return fmt.Errorf("acknowledge session memory purge: %w", err)
	}
	affected, _ := result.RowsAffected()
	if affected != 1 {
		return fmt.Errorf("%w: session=%s", ErrSessionPurgeGenerationMismatch, sessionID)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit session purge acknowledgement: %w", err)
	}
	_ = memoryRequired // retained for row-shape clarity and future policy checks
	return nil
}

// CompleteSessionPurge removes all canonical rows only after the matching
// generation has been acknowledged when a memory store is required. The
// terminal journal row remains as a replay marker.
func (s *SQLiteSessionStorage) CompleteSessionPurge(ctx context.Context, sessionID string, generation int64) error {
	if generation <= 0 {
		return fmt.Errorf("%w: invalid generation %d", ErrSessionPurgeGenerationMismatch, generation)
	}
	var sessionGeneration, purgeGeneration int64
	err := s.db.QueryRowContext(ctx, `
		SELECT session_generation, purge_generation
		FROM session_purge_journal WHERE session_id = ?
	`, sessionID).Scan(&sessionGeneration, &purgeGeneration)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		return fmt.Errorf("read session purge completion generations: %w", err)
	}
	if purgeGeneration != generation {
		return fmt.Errorf("%w: session=%s want=%d got=%d",
			ErrSessionPurgeGenerationMismatch, sessionID, purgeGeneration, generation)
	}
	return s.CompleteSessionPurgeWithGenerations(ctx, sessionID, sessionGeneration, purgeGeneration)
}

// CompleteSessionPurgeWithGenerations removes canonical rows only when both
// the session incarnation and purge attempt still match the durable fence.
func (s *SQLiteSessionStorage) CompleteSessionPurgeWithGenerations(
	ctx context.Context,
	sessionID string,
	sessionGeneration, purgeGeneration int64,
) error {
	if sessionGeneration <= 0 || purgeGeneration <= 0 {
		return fmt.Errorf("%w: invalid session/purge generations %d/%d",
			ErrSessionPurgeGenerationMismatch, sessionGeneration, purgeGeneration)
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("begin complete session purge: %w", err)
	}
	defer tx.Rollback()

	var journalState string
	var storedSessionGeneration, storedPurgeGeneration, ackGeneration int64
	var memoryRequired int
	if err := tx.QueryRowContext(ctx, `
		SELECT state, session_generation, purge_generation, memory_required, memory_ack_generation
		FROM session_purge_journal WHERE session_id = ?
	`, sessionID).Scan(
		&journalState, &storedSessionGeneration, &storedPurgeGeneration, &memoryRequired, &ackGeneration); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		return fmt.Errorf("read session purge completion journal: %w", err)
	}
	if storedSessionGeneration != sessionGeneration || storedPurgeGeneration != purgeGeneration {
		return fmt.Errorf("%w: session=%s want_session=%d got_session=%d want_purge=%d got_purge=%d",
			ErrSessionPurgeGenerationMismatch, sessionID, storedSessionGeneration, sessionGeneration,
			storedPurgeGeneration, purgeGeneration)
	}
	if journalState == "complete" || journalState == "purged" {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit idempotent completed session purge: %w", err)
		}
		return nil
	}
	if journalState != "draining" {
		return fmt.Errorf("%w: state=%s", ErrSessionPurgeInProgress, journalState)
	}
	if memoryRequired != 0 && ackGeneration != purgeGeneration {
		return fmt.Errorf("%w: session=%s generation=%d",
			ErrSessionPurgeCoordinatorUnavailable, sessionID, purgeGeneration)
	}

	var sessionState string
	var storedSessionPurgeGeneration int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(purge_state, 'active'),
		       COALESCE(session_generation, 0),
		       COALESCE(purge_generation, 0)
		FROM sessions WHERE id = ?
	`, sessionID).Scan(&sessionState, &storedSessionGeneration, &storedSessionPurgeGeneration); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		return fmt.Errorf("read fenced session for purge completion: %w", err)
	}
	if sessionState != "draining" ||
		storedSessionGeneration != sessionGeneration ||
		storedSessionPurgeGeneration != purgeGeneration {
		return fmt.Errorf("%w: session=%s want_session=%d got_session=%d want_purge=%d got_purge=%d state=%s",
			ErrSessionPurgeGenerationMismatch, sessionID, sessionGeneration, storedSessionGeneration,
			purgeGeneration, storedSessionPurgeGeneration, sessionState)
	}
	if err := discardCompactIntentsTx(ctx, tx, sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_turn_capture_receipts WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("delete session capture receipts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_canonical_revisions WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("delete session canonical revision: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `
		UPDATE session_purge_journal
		SET state = 'complete', updated_at = ?
		WHERE session_id = ? AND session_generation = ? AND purge_generation = ? AND state = 'draining'
	`, now, sessionID, sessionGeneration, purgeGeneration)
	if err != nil {
		return fmt.Errorf("mark session purge complete: %w", err)
	}
	affected, _ := result.RowsAffected()
	if affected != 1 {
		return fmt.Errorf("%w: session=%s", ErrSessionPurgeGenerationMismatch, sessionID)
	}
	result, err = tx.ExecContext(ctx, `
		DELETE FROM sessions
		WHERE id = ? AND purge_state = 'draining'
		  AND session_generation = ? AND purge_generation = ?
	`, sessionID, sessionGeneration, purgeGeneration)
	if err != nil {
		return fmt.Errorf("delete purged session: %w", err)
	}
	affected, _ = result.RowsAffected()
	if affected != 1 {
		return ErrSessionNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit complete session purge: %w", err)
	}
	s.removeSessionArtifacts(sessionID)
	return nil
}

func (s *SQLiteSessionStorage) ListPendingSessionPurges(ctx context.Context, limit int) ([]SessionPurgeRecord, error) {
	if limit <= 0 || limit > sessionCleanupBatchSize {
		limit = sessionCleanupBatchSize
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, session_generation, purge_generation, reason, state,
		       memory_required, memory_ack_generation, updated_at
		FROM session_purge_journal
		WHERE state = 'draining'
		ORDER BY updated_at ASC, session_id ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending session purges: %w", err)
	}
	defer rows.Close()
	pending := make([]SessionPurgeRecord, 0, limit)
	for rows.Next() {
		var sessionID, reason, state, updatedAt string
		var sessionGeneration, purgeGeneration, memoryAckGeneration int64
		var memoryRequired int
		if err := rows.Scan(&sessionID, &sessionGeneration, &purgeGeneration,
			&reason, &state, &memoryRequired,
			&memoryAckGeneration, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan pending session purge: %w", err)
		}
		pending = append(pending, purgeRecordFromRow(sessionID, state, reason,
			sessionGeneration, purgeGeneration, memoryAckGeneration, memoryRequired, updatedAt))
	}
	return pending, rows.Err()
}

func (s *SQLiteSessionStorage) ListExpiredSessionIDs(ctx context.Context, now, olderThan time.Time, limit int) ([]string, error) {
	if limit <= 0 || limit > sessionCleanupBatchSize {
		limit = sessionCleanupBatchSize
	}
	return s.expiredSessionBatch(ctx, now.UTC().Format(time.RFC3339Nano),
		olderThan.UTC().Format(time.RFC3339Nano), limit)
}

func (s *SQLiteSessionStorage) Delete(ctx context.Context, sessionID string) error {
	sessionID = sanitizeSessionID(sessionID)
	purge, err := s.BeginSessionPurge(ctx, sessionID, "direct_delete")
	if err != nil {
		return err
	}
	if purge.MemoryRequired {
		return ErrSessionPurgeCoordinatorUnavailable
	}
	if err := s.AcknowledgeSessionMemoryPurge(ctx, purge.SessionID, purge.Generation); err != nil {
		return err
	}
	return s.CompleteSessionPurge(ctx, purge.SessionID, purge.Generation)
}

func purgeTime(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed
}

func (s *SQLiteSessionStorage) removeSessionArtifacts(sessionID string) {
	baseDir := s.cfg.Dir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Dir(s.cfg.Path)
	}
	artifactRoot := filepath.Join(baseDir, "session-artifacts")
	artifactDir := filepath.Join(artifactRoot, sessionID)
	if pathWithin(artifactRoot, artifactDir) {
		_ = os.RemoveAll(artifactDir)
	}
}

func (s *SQLiteSessionStorage) ClearMessages(ctx context.Context, sessionID string) error {
	sessionID = sanitizeSessionID(sessionID)
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("begin clear session history: %w", err)
	}
	defer tx.Rollback()
	exists, err := sessionExistsTx(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	if !exists {
		return ErrSessionNotFound
	}
	// Avoid materializing referenced payloads just to discard them.
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_prompt_messages WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("clear prompt projection: %w", err)
	}
	if err := discardCompactIntentsTx(ctx, tx, sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_messages WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("clear canonical session messages: %w", err)
	}
	session, err := loadSQLiteSessionMetadataTx(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	session.ClearHistory()
	session.Metadata.HistoryRevision++
	session.Metadata.HistoryFloor = session.Metadata.HistoryRevision
	if err := s.upsertSessionMetadataTx(ctx, tx, session, 0); err != nil {
		return fmt.Errorf("update cleared session metadata: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit clear session history: %w", err)
	}
	baseDir := s.cfg.Dir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Dir(s.cfg.Path)
	}
	root := filepath.Join(baseDir, "session-artifacts")
	target := filepath.Join(root, sessionID)
	if pathWithin(root, target) {
		_ = os.RemoveAll(target)
	}
	return nil
}

func pathWithin(root, target string) bool {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absoluteTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(absoluteRoot, absoluteTarget)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (s *SQLiteSessionStorage) Close(ctx context.Context, sessionID string) error {
	session, err := s.Load(ctx, sessionID)
	if err != nil {
		return err
	}
	session.MarkClosed()
	return s.Update(ctx, session)
}

// sessionCleanupBatchSize 是单轮清理的最大候选数。
const sessionCleanupBatchSize = 128

// Cleanup 删除过期会话。它保留为存储层独立使用时的安全清理入口，但没有
// 应用层 memory coordinator；因此 memory purge 被标为 required 时只建立
// durable fence 并返回 ErrSessionPurgeCoordinatorUnavailable，不会删除源行。
func (s *SQLiteSessionStorage) Cleanup(ctx context.Context, after time.Time) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	threshold := after.UTC().Format(time.RFC3339Nano)
	removed := 0
	for {
		ids, err := s.expiredSessionBatch(ctx, now, threshold, sessionCleanupBatchSize)
		if err != nil {
			return removed, err
		}
		if len(ids) == 0 {
			break
		}
		deleted := 0
		undeletable := 0
		for _, id := range ids {
			purge, purgeErr := s.BeginSessionPurge(ctx, id, "ttl_expired")
			if errors.Is(purgeErr, ErrSessionNotFound) {
				// Another process may have completed the purge after this batch
				// was read. Its terminal journal marker makes that replay safe.
				continue
			}
			if purgeErr != nil {
				return removed, purgeErr
			}
			if purge.MemoryRequired && !purge.MemoryAcknowledged {
				return removed, ErrSessionPurgeCoordinatorUnavailable
			}
			if !purge.MemoryAcknowledged {
				if err := s.AcknowledgeSessionMemoryPurge(ctx, purge.SessionID, purge.Generation); err != nil {
					return removed, err
				}
			}
			if err := s.CompleteSessionPurge(ctx, purge.SessionID, purge.Generation); err != nil {
				if errors.Is(err, ErrSessionNotFound) {
					// A trigger or external constraint can make the canonical
					// delete a no-op while leaving the durable fence intact.
					undeletable++
					continue
				}
				return removed, err
			}
			deleted++
		}
		removed += deleted
		if deleted == 0 {
			return removed, fmt.Errorf("%w: %d candidate sessions not purgeable", ErrCleanupStalled, undeletable)
		}
	}
	// 在线页回收已移除（见 applyBootstrapPRAGMAs 注释）：删除后的空闲页留在
	// freelist，由离线 compaction 回收。
	return removed, nil
}

// expiredSessionBatch 返回至多 limit 条过期会话 ID：显式过期（expires_at < now）
// 与 TTL 过期（expires_at IS NULL 且 updated_at < threshold）各查一条。
//
// 旧实现用 OR 把两个谓词并成一条查询，SQLite 只能 SCAN sessions + TEMP B-TREE
// 排序：WASM 引擎下每轮都要读整张表（生产 profile 中 rows.Next 占 13.9s/15s），
// 且候选只有 2 行时也会被清理循环高频重放。拆成两条查询后各自整段命中 v3
// 索引（idx_sessions_expires / idx_sessions_updated），不再需要临时排序。
func (s *SQLiteSessionStorage) expiredSessionBatch(ctx context.Context, now, threshold string, limit int) ([]string, error) {
	ids := make([]string, 0, limit)
	queries := []struct {
		statement string
		arg       string
	}{
		{`
			SELECT id FROM sessions
			WHERE COALESCE(purge_state, 'active') = 'active'
			  AND expires_at IS NOT NULL AND expires_at < ?
			ORDER BY expires_at ASC, updated_at ASC, id ASC
			LIMIT ?
		`, now},
		{`
			SELECT id FROM sessions
			WHERE COALESCE(purge_state, 'active') = 'active'
			  AND expires_at IS NULL AND updated_at < ?
			ORDER BY updated_at ASC, id ASC
			LIMIT ?
		`, threshold},
	}
	for _, query := range queries {
		rows, err := s.db.QueryContext(ctx, query.statement, query.arg, limit)
		if err != nil {
			return nil, fmt.Errorf("query expired sessions: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func (s *SQLiteSessionStorage) ArchiveIdleSessions(ctx context.Context, before time.Time, batchSize int) (int, error) {
	if batchSize <= 0 || batchSize > 512 {
		batchSize = 128
	}
	archived := 0
	for {
		// Do not touch updated_at here. This is a maintenance state transition,
		// not user activity; sessions.updated_at is also the TTL fallback, and
		// treating a sweep as a fresh write both reorders every list and extends
		// retention behind the operator's back.
		result, err := s.db.ExecContext(ctx, `
			UPDATE sessions
			SET state = ?
			WHERE id IN (
				SELECT id FROM sessions
				WHERE state = ? AND updated_at < ?
				ORDER BY updated_at ASC, id ASC
				LIMIT ?
			)
		`, StateIdle, StateActive, before.UTC().Format(time.RFC3339Nano), batchSize)
		if err != nil {
			return archived, fmt.Errorf("archive idle sqlite sessions: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return archived, err
		}
		archived += int(affected)
		if affected < int64(batchSize) {
			return archived, nil
		}
	}
}

func (s *SQLiteSessionStorage) GetStatistics(ctx context.Context, userID string) (*SessionStatistics, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT state, message_count, tags_json
		FROM sessions WHERE user_id = ?
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stats := &SessionStatistics{Tags: make(map[string]int)}
	for rows.Next() {
		var state SessionState
		var messageCount int
		var tagsJSON []byte
		if err := rows.Scan(&state, &messageCount, &tagsJSON); err != nil {
			return nil, fmt.Errorf("scan sqlite session statistics: %w", err)
		}
		stats.Total++
		stats.TotalMessages += messageCount
		switch state {
		case StateActive:
			stats.Active++
		case StateIdle:
			stats.Idle++
		case StateClosed:
			stats.Closed++
		case StateArchived:
			stats.Archived++
		}
		var tags []string
		if len(tagsJSON) > 0 {
			if err := json.Unmarshal(tagsJSON, &tags); err != nil {
				return nil, fmt.Errorf("decode sqlite session statistic tags: %w", err)
			}
		}
		for _, tag := range tags {
			stats.Tags[tag]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return stats, nil
}

type legacyPromptItem struct {
	seq     int
	message types.Message
	size    int
}

type legacyPromptCollector struct {
	store        *SQLiteSessionStorage
	instructions []legacyPromptItem
	compaction   *legacyPromptItem
	tail         []legacyPromptItem
	tailBytes    int
}

// sessionDirMayContainLegacyJSON performs a cheap top-level scan. When the
// sessions directory has already been fully migrated (no remaining .json
// files), import is a no-op and we avoid even opening the directory repeatedly
// beyond this short ReadDir. This is the common case after the first SQLite
// migration.
func sessionDirMayContainLegacyJSON(dir string) (bool, error) {
	directory, err := os.Open(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer directory.Close()
	for {
		entries, readErr := directory.ReadDir(64)
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
				return true, nil
			}
		}
		if readErr == io.EOF {
			return false, nil
		}
		if readErr != nil {
			return false, readErr
		}
		if len(entries) == 0 {
			return false, nil
		}
	}
}

func (s *SQLiteSessionStorage) importLegacyJSONFiles(ctx context.Context) error {
	if strings.TrimSpace(s.cfg.Dir) == "" {
		return nil
	}
	mayContain, err := sessionDirMayContainLegacyJSON(s.cfg.Dir)
	if err != nil {
		return fmt.Errorf("scan legacy session directory: %w", err)
	}
	if !mayContain {
		return nil
	}
	directory, err := os.Open(s.cfg.Dir)
	if err != nil {
		return fmt.Errorf("scan legacy session directory: %w", err)
	}
	defer directory.Close()
	for {
		entries, readErr := directory.ReadDir(128)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
				continue
			}
			sessionID := sanitizeSessionID(strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
			if sessionID == "" {
				continue
			}
			var exists int
			err := s.db.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&exists)
			if err == nil {
				continue
			}
			if err != sql.ErrNoRows {
				return fmt.Errorf("check legacy session import: %w", err)
			}
			if err := s.importLegacyJSONFile(ctx, filepath.Join(s.cfg.Dir, entry.Name()), sessionID); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("scan legacy session directory: %w", readErr)
		}
	}
}

func (s *SQLiteSessionStorage) importLegacyJSONFile(ctx context.Context, path, sessionID string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open legacy session %s: %w", path, err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return fmt.Errorf("decode legacy session %s: expected JSON object", path)
	}
	now := time.Now()
	session := &Session{
		ID:            sessionID,
		State:         StateActive,
		CreatedAt:     now,
		UpdatedAt:     now,
		HistoryLoaded: true,
		Metadata: SessionMetadata{
			Tags:    []string{},
			Context: make(map[string]interface{}),
		},
	}
	ctx, tx, tracker, err := s.beginWriteTx(ctx)
	if err != nil {
		return fmt.Errorf("begin legacy session import: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			s.rollbackWriteTx(tx, tracker)
		}
	}()
	if err := s.upsertSessionMetadataTx(ctx, tx, session, 0); err != nil {
		return err
	}
	collector := &legacyPromptCollector{store: s}
	messageCount := 0
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("decode legacy session field: %w", err)
		}
		name, _ := nameToken.(string)
		switch name {
		case "id":
			var ignored string
			err = decoder.Decode(&ignored)
		case "userId":
			err = decoder.Decode(&session.UserID)
		case "state":
			err = decoder.Decode(&session.State)
		case "headOffset":
			err = decoder.Decode(&session.HeadOffset)
		case "metadata":
			err = decoder.Decode(&session.Metadata)
		case "createdAt":
			err = decoder.Decode(&session.CreatedAt)
		case "updatedAt":
			err = decoder.Decode(&session.UpdatedAt)
		case "expiresAt":
			err = decoder.Decode(&session.ExpiresAt)
		case "history":
			err = s.decodeLegacyHistory(ctx, decoder, tx, sessionID, collector, &messageCount)
		default:
			var ignored json.RawMessage
			err = decoder.Decode(&ignored)
		}
		if err != nil {
			return fmt.Errorf("decode legacy session %s field %s: %w", path, name, err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return fmt.Errorf("finish legacy session %s: %w", path, err)
	}
	session.CanonicalMessageCount = messageCount
	session.Metadata.TotalTurns = messageCount
	projection, err := collector.projection()
	if err != nil {
		return err
	}
	if err := s.replacePromptMessagesTx(ctx, tx, sessionID, messageCount, projection); err != nil {
		return err
	}
	if err := s.upsertSessionMetadataTx(ctx, tx, session, messageCount); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit legacy session import %s: %w", path, err)
	}
	committed = true
	return nil
}

func (s *SQLiteSessionStorage) decodeLegacyHistory(ctx context.Context, decoder *json.Decoder, tx *sql.Tx, sessionID string, collector *legacyPromptCollector, count *int) error {
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		return fmt.Errorf("expected history array")
	}
	for decoder.More() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var message types.Message
		if err := decoder.Decode(&message); err != nil {
			return err
		}
		(*count)++
		if err := s.insertCanonicalMessageTx(ctx, tx, sessionID, *count, message); err != nil {
			return err
		}
		if err := collector.add(*count, message); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func (c *legacyPromptCollector) add(seq int, message types.Message) error {
	encoded, err := encodePromptMessage(message)
	if err != nil {
		return err
	}
	item := legacyPromptItem{seq: seq, message: encoded.message, size: encoded.size}
	role := strings.ToLower(strings.TrimSpace(message.Role))
	if role == "system" || role == "developer" {
		c.instructions = append(c.instructions, item)
	}
	if strings.EqualFold(message.Metadata.GetString("context_stage", ""), "compaction") {
		copyItem := item
		c.compaction = &copyItem
	}
	c.tail = append(c.tail, item)
	c.tailBytes += item.size
	return nil
}

func (c *legacyPromptCollector) projection() ([]encodedSessionMessage, error) {
	bySequence := make(map[int]types.Message)
	for _, item := range c.instructions {
		bySequence[item.seq] = item.message
	}
	if c.compaction != nil {
		bySequence[c.compaction.seq] = c.compaction.message
	}
	for _, item := range c.tail {
		bySequence[item.seq] = item.message
	}
	sequences := make([]int, 0, len(bySequence))
	for sequence := range bySequence {
		sequences = append(sequences, sequence)
	}
	sort.Ints(sequences)
	messages := make([]types.Message, 0, len(sequences))
	for _, sequence := range sequences {
		messages = append(messages, bySequence[sequence])
	}
	return c.store.buildPromptProjection(messages)
}
