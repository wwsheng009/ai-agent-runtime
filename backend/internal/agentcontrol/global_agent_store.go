package agentcontrol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// GlobalAgentStoreConfig controls the durable AgentControl identity registry
// store. Path and DSN follow the same rules as the global mailbox registry.
type GlobalAgentStoreConfig struct {
	Path string
	DSN  string
	// MaxActiveWakeEventsPerAgent caps how many non-terminal wake events one
	// agent keeps (P1-2/H3): 0 uses DefaultMaxActiveWakeEventsPerAgent, a
	// negative value disables the append-time cap, a positive value is used
	// as-is (tests and hosts can lower it).
	//
	// Durable semantics: the cap only ever removes the agent's OLDEST
	// non-terminal wake rows, before a new non-terminal row is appended, so a
	// hot agent's wake log stays bounded while the newest K events (the ones a
	// watcher can still catch up on) survive. Terminal (closed/stale) rows are
	// never touched here — they stay governed by age-based retention.
	MaxActiveWakeEventsPerAgent int
}

// SQLiteGlobalAgentRegistryStore persists the AgentControl identity graph in a
// single durable row-id space. It is deliberately scoped to identity data; chat
// sessions remain execution state projections.
// Path-backed construction is cheap: the durable database is opened on first
// use so chat bootstrap can wire AgentControl without creating
// agent_control.sqlite early.
type SQLiteGlobalAgentRegistryStore struct {
	cfg  GlobalAgentStoreConfig
	path string

	openOnce   sync.Once
	openMu     sync.RWMutex
	openErr    error
	closed     bool
	sharedOpen func() error
	// sharedReset, when non-nil, resets the RegistryService's shared DB handle
	// so the next ensure()/sharedOpen call re-opens the database and re-runs
	// WAL reconciliation. Only set for shared (RegistryService-managed) stores.
	sharedReset func() error

	db     *sql.DB
	dsn    string
	ownsDB bool

	agentWakeMu          sync.Mutex
	nextAgentWakeWatchID int64
	agentWakeWatchers    map[int64]globalAgentWakeWatcher
}

var _ AgentRegistryStore = (*SQLiteGlobalAgentRegistryStore)(nil)
var _ AgentSpawnReservationStore = (*SQLiteGlobalAgentRegistryStore)(nil)
var _ AgentWakeSource = (*SQLiteGlobalAgentRegistryStore)(nil)

type globalAgentWakeWatcher struct {
	filter  AgentWakeFilter
	ch      chan<- AgentWakeEvent
	unwatch func()
}

// NewSQLiteGlobalAgentRegistryStore creates a SQLite-backed AgentControl
// identity registry store. Path-backed stores open lazily on first use.
func NewSQLiteGlobalAgentRegistryStore(cfg *GlobalAgentStoreConfig) (*SQLiteGlobalAgentRegistryStore, error) {
	if cfg == nil {
		cfg = &GlobalAgentStoreConfig{}
	}
	cfgCopy := *cfg
	dsn, path, err := resolveLazyGlobalAgentDSN(&cfgCopy)
	if err != nil {
		return nil, err
	}
	store := &SQLiteGlobalAgentRegistryStore{
		cfg:    cfgCopy,
		path:   path,
		dsn:    dsn,
		ownsDB: true,
	}
	if path == "" || isGlobalMailboxMemoryDSN(dsn) {
		if err := store.ensure(); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Opened reports whether the durable backend has been opened.
func (s *SQLiteGlobalAgentRegistryStore) Opened() bool {
	if s == nil {
		return false
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.db != nil
}

// Path returns the configured on-disk path when one is used.
func (s *SQLiteGlobalAgentRegistryStore) Path() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.path)
}

func (s *SQLiteGlobalAgentRegistryStore) ensure() error {
	if s == nil {
		return fmt.Errorf("agent control agent registry store is not initialized")
	}
	if s.sharedOpen != nil {
		return s.sharedOpen()
	}
	s.openMu.RLock()
	if s.closed {
		s.openMu.RUnlock()
		return fmt.Errorf("agent control agent registry store is closed")
	}
	if s.db != nil || s.openErr != nil {
		err := s.openErr
		s.openMu.RUnlock()
		return err
	}
	s.openMu.RUnlock()

	s.openOnce.Do(func() {
		pathKey := strings.TrimSpace(s.path)
		if pathKey != "" {
			agentControlPathOpenMu.Lock()
			defer agentControlPathOpenMu.Unlock()
		}
		s.openMu.Lock()
		defer s.openMu.Unlock()
		if s.closed {
			s.openErr = fmt.Errorf("agent control agent registry store is closed")
			return
		}
		if s.db != nil || s.openErr != nil {
			return
		}
		if err := ensureAgentControlStoreDirectory(s.path); err != nil {
			s.openErr = err
			return
		}
		db, err := sql.Open("sqlite3", s.dsn)
		if err != nil {
			s.openErr = fmt.Errorf("open agent control agent registry db: %w", err)
			return
		}
		// 单写者连接池（含文件模式）：避免同库多连接自锁。
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		if err := configureAgentControlSQLiteDB(context.Background(), db, s.dsn); err != nil {
			_ = db.Close()
			s.openErr = err
			return
		}
		store := &SQLiteGlobalAgentRegistryStore{db: db, dsn: s.dsn}
		if err := store.init(context.Background()); err != nil {
			_ = db.Close()
			s.openErr = err
			return
		}
		s.db = db
		s.ownsDB = true
	})

	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.openErr
}

func (s *SQLiteGlobalAgentRegistryStore) durableFileExists() bool {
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

func (s *SQLiteGlobalAgentRegistryStore) ensureForRead() (skipEmpty bool, err error) {
	if s == nil {
		return false, fmt.Errorf("agent control agent registry store is not initialized")
	}
	if s.Opened() || s.durableFileExists() {
		return false, s.ensure()
	}
	if strings.TrimSpace(s.path) == "" {
		return false, s.ensure()
	}
	return true, nil
}

// liveDBHandle reads the open database handle under the same lock Close takes.
// Callers must hold the returned handle in a local variable for the duration of
// one operation: a Close racing the store then either loses the race (the
// handle stays usable until database/sql reports "database is closed") or wins
// it and the operation fails with a plain error instead of dereferencing a nil
// *sql.DB. Reading s.db after ensure() without this accessor is a data race.
func (s *SQLiteGlobalAgentRegistryStore) liveDBHandle() (*sql.DB, error) {
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	if s.db == nil {
		if s.closed {
			return nil, fmt.Errorf("agent control agent registry store is closed")
		}
		return nil, fmt.Errorf("agent control agent registry store is not initialized")
	}
	return s.db, nil
}

// dbHandle opens the store on demand and returns one handle for the operation
// about to run.
func (s *SQLiteGlobalAgentRegistryStore) dbHandle() (*sql.DB, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	return s.liveDBHandle()
}

// dbHandleForRead is the read-path variant of dbHandle: a store that was never
// opened and has no durable file reports skip=true instead of materializing an
// empty database just to read nothing from it.
func (s *SQLiteGlobalAgentRegistryStore) dbHandleForRead() (db *sql.DB, skip bool, err error) {
	skip, err = s.ensureForRead()
	if err != nil || skip {
		return nil, skip, err
	}
	db, err = s.liveDBHandle()
	return db, false, err
}

// Close closes the underlying database if it was opened and owned.
func (s *SQLiteGlobalAgentRegistryStore) Close() error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	defer s.openMu.Unlock()
	s.closed = true
	s.closeAgentWakeWatchers()
	if s.db == nil || !s.ownsDB {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	// Drop the per-DSN WAL bookkeeping: the next open of this path must re-run
	// the sidecar reconciliation and journal transition, because the file may
	// have been replaced while this handle was closed. releaseAgentControlSharedDB
	// does the same for shared handles; without this the entry leaked.
	releaseAgentControlWALState(s.dsn)
	return err
}

// isSQLiteIOErr reports whether err is a SQLite disk I/O error.
// On Windows, the ncruces/go-sqlite3 driver can return SQLITE_IOERR (or a
// subcode like IOERR_SHORT_READ) when a concurrent process truncates the WAL
// file to 0 bytes while this process's connection still holds a stale
// in-memory wal-index.  The primary error code maps to "disk I/O error".
func isSQLiteIOErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", err)))
	return strings.Contains(msg, "disk i/o error")
}

// resetDBHandle closes the current SQLite connection handle and resets the
// store's initialization state so the next ensure()/dbHandle() call re-opens
// the database and re-runs WAL sidecar reconciliation.
//
// This is the recovery path for SQLITE_IOERR caused by another process
// truncating the WAL file to 0 bytes while this connection's in-memory
// wal-index still references WAL frames.  The stale state cannot be detected
// without trying a query, and sync.Once prevents re-running initialization,
// so we explicitly reset both.
//
// The store lock is released before closing the handle or delegating to
// sharedReset: the shared reset path re-acquires the very same lock, and
// sync.RWMutex is not reentrant.
func (s *SQLiteGlobalAgentRegistryStore) resetDBHandle() error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	db := s.db
	ownsDB := s.ownsDB
	sharedOpen := s.sharedOpen
	sharedReset := s.sharedReset
	if sharedOpen == nil && !ownsDB {
		// Externally provided pool (nothing this store may close or re-open).
		s.openMu.Unlock()
		return nil
	}
	s.db = nil
	s.openErr = nil
	s.openMu.Unlock()

	if sharedOpen != nil {
		// RegistryService-managed pool: the service owns close/ref-count
		// bookkeeping, and the next ensure()→sharedOpen() re-opens the pool.
		if sharedReset != nil {
			return sharedReset()
		}
		return nil
	}
	if db != nil {
		_ = db.Close()
	}
	s.openMu.Lock()
	s.openOnce = sync.Once{}
	s.openMu.Unlock()
	return nil
}

// withRetryOnIOErr executes fn, retrying once after resetting the DB handle
// if the first attempt fails with a SQLite disk I/O error.
func (s *SQLiteGlobalAgentRegistryStore) withRetryOnIOErr(fn func(*sql.DB) error) error {
	for attempt := 0; ; attempt++ {
		db, err := s.dbHandle()
		if err != nil {
			return err
		}
		err = fn(db)
		if err == nil {
			return nil
		}
		if !isSQLiteIOErr(err) || attempt >= 1 {
			return err
		}
		// Stale WAL state from a concurrent process truncating the WAL.
		// Re-open the connection (which re-runs WAL reconciliation) and retry.
		if resetErr := s.resetDBHandle(); resetErr != nil {
			return resetErr
		}
	}
}

func (s *SQLiteGlobalAgentRegistryStore) closeAgentWakeWatchers() {
	if s == nil {
		return
	}
	s.agentWakeMu.Lock()
	watchers := s.agentWakeWatchers
	s.agentWakeWatchers = nil
	s.agentWakeMu.Unlock()
	for _, watcher := range watchers {
		if watcher.unwatch != nil {
			watcher.unwatch()
		}
		if watcher.ch == nil {
			continue
		}
		close(watcher.ch)
	}
}

// UpsertAgentControlAgent inserts or refreshes one durable AgentControl
// identity row. The row is idempotent by AgentID; root/path uniqueness remains
// enforced separately so conflicting identity projections are visible errors.
// A refresh that only moves the updated_at heartbeat does not append a wake
// event: host projections rewrite every identity on every pass, and the wake log
// must track identity changes rather than the reconcile cadence.
func (s *SQLiteGlobalAgentRegistryStore) UpsertAgentControlAgent(ctx context.Context, record AgentRecord) (AgentRecord, error) {
	if s == nil {
		return AgentRecord{}, fmt.Errorf("agent control agent registry store is not initialized")
	}
	db, err := s.dbHandle()
	if err != nil {
		return AgentRecord{}, err
	}
	record = record.Normalize()
	if record.AgentID == "" {
		return AgentRecord{}, fmt.Errorf("agent id is required")
	}
	if record.RootSessionID == "" {
		return AgentRecord{}, fmt.Errorf("root session id is required")
	}
	if record.AgentPath == "" {
		return AgentRecord{}, fmt.Errorf("agent path is required")
	}
	now := time.Now().UTC()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	record.UpdatedAt = now
	before, beforeExists, err := s.existingAgentControlAgentByID(ctx, record.AgentID)
	if err != nil {
		return AgentRecord{}, err
	}
	// Terminal rows are immutable for wake purposes. Projection refreshes often
	// re-emit the same closed/stale identity with a zero or refreshed closed_at;
	// rewriting that timestamp makes an otherwise identical row look changed and
	// appends another upsert wake event. Preserve the stored terminal timestamp
	// so the wake-state comparison below can suppress heartbeat-only churn.
	if beforeExists && before.ClosedAt != nil && before.Status == record.Status &&
		(record.Status == AgentStatusClosed || record.Status == AgentStatusStale) {
		record.ClosedAt = before.ClosedAt
	}
	// 终态行不可被投影复活：宿主投影（materialize）是按会话存储重写的，若一次
	// 扫描在 spawn 回滚释放预约之前读到旧快照，就会把刚释放的 stale 行写回
	// active，导致被释放的预约继续占用 agents.maxThreads。守卫必须在 SQL 内
	// 判定，索引快照的 Go 侧判空挡不住并发窗口。重新绑定走预约事务，不受影响。
	executionReleased := 0
	if record.ExecutionReleased {
		executionReleased = 1
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO agent_control_agents (
			agent_id, root_session_id, parent_agent_id, parent_session_id, session_id, agent_path, depth,
			agent_type, nickname, workflow, team_id, teammate_id, provider, model, reasoning_effort,
			difficulty, difficulty_source, difficulty_rationale, route_source, route_warnings_json,
			fallback_used, fallback_reason, requested_provider, effective_provider, requested_model,
			effective_model, requested_reasoning_effort, effective_reasoning_effort,
			requested_permission_mode, effective_permission_mode, status, execution_released, workspace_path, created_at, updated_at, closed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(agent_id) DO UPDATE SET
			root_session_id = excluded.root_session_id,
			parent_agent_id = excluded.parent_agent_id,
			parent_session_id = excluded.parent_session_id,
			session_id = excluded.session_id,
			agent_path = excluded.agent_path,
			depth = excluded.depth,
			agent_type = excluded.agent_type,
			nickname = excluded.nickname,
			workflow = excluded.workflow,
			team_id = excluded.team_id,
			teammate_id = excluded.teammate_id,
			provider = excluded.provider,
			model = excluded.model,
			reasoning_effort = excluded.reasoning_effort,
			difficulty = excluded.difficulty,
			difficulty_source = excluded.difficulty_source,
			difficulty_rationale = excluded.difficulty_rationale,
			route_source = excluded.route_source,
			route_warnings_json = excluded.route_warnings_json,
			fallback_used = excluded.fallback_used,
			fallback_reason = excluded.fallback_reason,
			requested_provider = excluded.requested_provider,
			effective_provider = excluded.effective_provider,
			requested_model = excluded.requested_model,
			effective_model = excluded.effective_model,
			requested_reasoning_effort = excluded.requested_reasoning_effort,
			effective_reasoning_effort = excluded.effective_reasoning_effort,
			requested_permission_mode = excluded.requested_permission_mode,
			effective_permission_mode = excluded.effective_permission_mode,
			workspace_path = excluded.workspace_path,
			status = excluded.status,
			updated_at = excluded.updated_at,
			closed_at = excluded.closed_at
		WHERE (agent_control_agents.closed_at IS NULL AND agent_control_agents.status NOT IN ('closed', 'stale'))
			OR excluded.closed_at IS NOT NULL
			OR excluded.status IN ('closed', 'stale')
		ON CONFLICT(root_session_id, agent_path) DO UPDATE SET
			agent_id = excluded.agent_id,
			parent_agent_id = excluded.parent_agent_id,
			parent_session_id = excluded.parent_session_id,
			session_id = excluded.session_id,
			depth = excluded.depth,
			agent_type = excluded.agent_type,
			nickname = excluded.nickname,
			workflow = excluded.workflow,
			team_id = excluded.team_id,
			teammate_id = excluded.teammate_id,
			provider = excluded.provider,
			model = excluded.model,
			reasoning_effort = excluded.reasoning_effort,
			difficulty = excluded.difficulty,
			difficulty_source = excluded.difficulty_source,
			difficulty_rationale = excluded.difficulty_rationale,
			route_source = excluded.route_source,
			route_warnings_json = excluded.route_warnings_json,
			fallback_used = excluded.fallback_used,
			fallback_reason = excluded.fallback_reason,
			requested_provider = excluded.requested_provider,
			effective_provider = excluded.effective_provider,
			requested_model = excluded.requested_model,
			effective_model = excluded.effective_model,
			requested_reasoning_effort = excluded.requested_reasoning_effort,
			effective_reasoning_effort = excluded.effective_reasoning_effort,
			requested_permission_mode = excluded.requested_permission_mode,
			effective_permission_mode = excluded.effective_permission_mode,
			workspace_path = excluded.workspace_path,
			status = excluded.status,
			updated_at = excluded.updated_at,
			closed_at = excluded.closed_at
		WHERE (agent_control_agents.closed_at IS NULL AND agent_control_agents.status NOT IN ('closed', 'stale'))
			OR excluded.closed_at IS NOT NULL
			OR excluded.status IN ('closed', 'stale')
	`, record.AgentID, record.RootSessionID, nullAgentString(record.ParentAgentID), nullAgentString(record.ParentSessionID),
		nullAgentString(record.SessionID), record.AgentPath, record.Depth, nullAgentString(record.AgentType),
		nullAgentString(record.Nickname), nullAgentString(record.Workflow), nullAgentString(record.TeamID),
		nullAgentString(record.TeammateID), nullAgentString(record.Provider), nullAgentString(record.Model),
		nullAgentString(record.ReasoningEffort), nullAgentString(record.Difficulty), nullAgentString(record.DifficultySource),
		nullAgentString(record.DifficultyRationale), nullAgentString(record.RouteSource), routeWarningsJSON(record.RouteWarnings),
		record.FallbackUsed, nullAgentString(record.FallbackReason),
		nullAgentString(record.RequestedProvider), nullAgentString(record.EffectiveProvider),
		nullAgentString(record.RequestedModel), nullAgentString(record.EffectiveModel),
		nullAgentString(record.RequestedReasoningEffort), nullAgentString(record.EffectiveReasoningEffort),
		nullAgentString(record.RequestedPermissionMode), nullAgentString(record.EffectivePermissionMode),
		record.Status, executionReleased, nullAgentString(record.WorkspacePath), formatAgentTime(record.CreatedAt), formatAgentTime(record.UpdatedAt),
		nullableAgentTime(record.ClosedAt))
	if err != nil {
		return AgentRecord{}, fmt.Errorf("upsert agent control agent: %w", err)
	}
	stored, err := s.getAgentControlAgentByID(ctx, record.AgentID)
	if err != nil {
		return AgentRecord{}, err
	}
	if beforeExists && agentRecordsShareWakeState(before, stored) {
		// Same identity, same routing, same status: only the heartbeat moved, so
		// there is nothing for a watcher to read.
		return stored, nil
	}
	wake, err := s.appendAgentWakeEvent(ctx, stored, "upsert")
	if err != nil {
		return AgentRecord{}, err
	}
	s.notifyAgentWake(wake)
	return stored, nil
}

// ReserveAgentControlAgentSpawn atomically upserts the root row, checks the
// active child count, and creates the child row. This is the registry-first
// cross-process guard for subagent_spawn thread limits.
func (s *SQLiteGlobalAgentRegistryStore) ReserveAgentControlAgentSpawn(ctx context.Context, root AgentRecord, child AgentRecord, maxThreads int) (AgentRecord, error) {
	if s == nil {
		return AgentRecord{}, fmt.Errorf("agent control agent registry store is not initialized")
	}
	db, err := s.dbHandle()
	if err != nil {
		return AgentRecord{}, err
	}
	root = root.Normalize()
	child = child.Normalize()
	if root.AgentID == "" {
		return AgentRecord{}, fmt.Errorf("root agent id is required")
	}
	if root.RootSessionID == "" {
		return AgentRecord{}, fmt.Errorf("root session id is required")
	}
	if root.AgentPath == "" {
		return AgentRecord{}, fmt.Errorf("root agent path is required")
	}
	if child.AgentID == "" {
		return AgentRecord{}, fmt.Errorf("child agent id is required")
	}
	if child.RootSessionID == "" {
		child.RootSessionID = root.RootSessionID
	}
	if child.RootSessionID != root.RootSessionID {
		return AgentRecord{}, fmt.Errorf("child root session id must match root")
	}
	if child.AgentPath == "" {
		return AgentRecord{}, fmt.Errorf("child agent path is required")
	}
	// 读后写（COUNT 名额 → upsert 两张表）：deferred 事务在 WAL 下会因
	// 快照被并发写者推前而升级失败（SQLITE_BUSY_SNAPSHOT/517，重试同一事务
	// 永不成功）。IMMEDIATE 先取写锁，读写共享同一无竞争快照。
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return AgentRecord{}, fmt.Errorf("begin agent spawn reservation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := upsertAgentControlAgentTx(ctx, tx, root); err != nil {
		return AgentRecord{}, err
	}
	if maxThreads > 0 {
		var activeCount int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM agent_control_agents
			WHERE root_session_id = ?
				AND agent_path <> '/root'
				AND closed_at IS NULL
				AND status NOT IN (?, ?)
				AND execution_released = 0
		`, root.RootSessionID, AgentStatusClosed, AgentStatusStale).Scan(&activeCount); err != nil {
			return AgentRecord{}, fmt.Errorf("count active agent registry children: %w", err)
		}
		if activeCount >= maxThreads {
			// P2-8: the transactional guard cannot inspect session liveness, so
			// it reports the counters plus the shared next_action guidance and
			// leaves the eviction pass to the hosts.
			return AgentRecord{}, fmt.Errorf("%s", ThreadLimitMessage(maxThreads, activeCount, nil))
		}
	}
	if _, err := upsertAgentControlAgentTx(ctx, tx, child); err != nil {
		return AgentRecord{}, err
	}
	// A spawn reservation reacquires an execution slot even if the identity row
	// previously released its quota when its last turn finalized.
	if _, err := tx.ExecContext(ctx, `UPDATE agent_control_agents SET execution_released = 0 WHERE agent_id = ?`, child.AgentID); err != nil {
		return AgentRecord{}, fmt.Errorf("reserve agent execution slot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return AgentRecord{}, fmt.Errorf("commit agent spawn reservation: %w", err)
	}
	stored, err := s.getAgentControlAgentByID(ctx, child.AgentID)
	if err != nil {
		return AgentRecord{}, err
	}
	wake, err := s.appendAgentWakeEvent(ctx, stored, "spawn_reserved")
	if err != nil {
		return AgentRecord{}, err
	}
	s.notifyAgentWake(wake)
	return stored, nil
}

// SetAgentControlAgentExecutionReleased updates only the execution-occupancy
// bit of an open identity row. It never changes logical status/closed_at, wakes
// watchers, or refreshes updated_at (reclaim idleness relies on that age).
func (s *SQLiteGlobalAgentRegistryStore) SetAgentControlAgentExecutionReleased(ctx context.Context, agentID string, released bool) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("agent control agent registry store is not initialized")
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return false, fmt.Errorf("agent id is required")
	}
	db, err := s.dbHandle()
	if err != nil {
		return false, err
	}
	value := 0
	if released {
		value = 1
	}
	result, err := db.ExecContext(ctx, `
		UPDATE agent_control_agents
		SET execution_released = ?
		WHERE agent_id = ? AND closed_at IS NULL AND execution_released <> ?
	`, value, agentID, value)
	if err != nil {
		return false, fmt.Errorf("update agent execution occupancy %s: %w", agentID, err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read agent execution occupancy update count: %w", err)
	}
	return count > 0, nil
}

// ReleaseAgentControlAgentSpawn compensates a spawn reservation that never
// became a runnable child. The reserved row is moved to the stale terminal
// state (retaining diagnostics) so it no longer counts against max_threads.
// Releasing an unknown or already terminal row is a no-op, and the release
// reason is preserved on the wake event kind for audits.
func (s *SQLiteGlobalAgentRegistryStore) ReleaseAgentControlAgentSpawn(ctx context.Context, agentID string, reason string) (AgentRecord, error) {
	if s == nil {
		return AgentRecord{}, fmt.Errorf("agent control agent registry store is not initialized")
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return AgentRecord{}, fmt.Errorf("agent id is required")
	}
	if err := s.ensure(); err != nil {
		return AgentRecord{}, err
	}
	record, err := s.getAgentControlAgentByID(ctx, agentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AgentRecord{}, nil
		}
		return AgentRecord{}, err
	}
	record = record.Normalize()
	if record.AgentID == "" || record.Closed() {
		return record, nil
	}
	if record.RootSessionID == "" || record.AgentPath == "" {
		return AgentRecord{}, fmt.Errorf("release agent spawn: reservation row %s is missing root session id or agent path", agentID)
	}
	eventKind := "spawn_released"
	if reason = normalizeAgentWakeReason(reason); reason != "" {
		eventKind += ":" + reason
	}
	if _, err := s.markAgentControlAgentSubtreeTerminal(ctx, record.RootSessionID, record.AgentPath, AgentStatusStale, eventKind, time.Now().UTC()); err != nil {
		return AgentRecord{}, err
	}
	released, err := s.getAgentControlAgentByID(ctx, agentID)
	if err != nil {
		return AgentRecord{}, err
	}
	return released.Normalize(), nil
}

// normalizeAgentWakeReason keeps release reasons short and single-token so the
// existing wake event kind remains filterable.
func normalizeAgentWakeReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	reason = strings.NewReplacer(":", " ", "\n", " ", "\r", " ", "\t", " ").Replace(reason)
	reason = strings.Join(strings.Fields(reason), "-")
	if len(reason) > 80 {
		reason = reason[:80]
	}
	return reason
}

// ListAgentControlAgents returns durable AgentControl identity rows matching
// filter, ordered by the global agent registry row id.
func (s *SQLiteGlobalAgentRegistryStore) ListAgentControlAgents(ctx context.Context, filter AgentFilter) ([]AgentRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("agent control agent registry store is not initialized")
	}
	_, skip, err := s.dbHandleForRead()
	if err != nil {
		return nil, err
	}
	if skip {
		return nil, nil
	}
	filter = filter.Normalize()
	clauses, args := agentFilterClauses(filter)
	query := `
		SELECT id, agent_id, root_session_id, parent_agent_id, parent_session_id, session_id, agent_path, depth,
			agent_type, nickname, workflow, team_id, teammate_id, provider, model, reasoning_effort,
			difficulty, difficulty_source, difficulty_rationale, route_source, route_warnings_json,
			fallback_used, fallback_reason, requested_provider, effective_provider, requested_model,
			effective_model, requested_reasoning_effort, effective_reasoning_effort,
			requested_permission_mode, effective_permission_mode, status, execution_released, workspace_path, created_at, updated_at, closed_at
		FROM agent_control_agents
	`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	var records []AgentRecord
	listErr := s.withRetryOnIOErr(func(db *sql.DB) error {
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("list agent control agents: %w", err)
		}
		defer rows.Close()

		result := make([]AgentRecord, 0)
		for rows.Next() {
			record, err := scanAgentRecord(rows)
			if err != nil {
				return err
			}
			result = append(result, record.Normalize())
		}
		if err := rows.Err(); err != nil {
			return err
		}
		records = result
		return nil
	})
	if listErr != nil {
		return nil, listErr
	}
	return records, nil
}

func agentFilterClauses(filter AgentFilter) ([]string, []interface{}) {
	filter = filter.Normalize()
	clauses := make([]string, 0)
	args := make([]interface{}, 0)
	if filter.AgentID != "" {
		clauses = append(clauses, "agent_id = ?")
		args = append(args, filter.AgentID)
	}
	if filter.RootSessionID != "" {
		clauses = append(clauses, "root_session_id = ?")
		args = append(args, filter.RootSessionID)
	}
	if filter.ParentAgentID != "" {
		clauses = append(clauses, "parent_agent_id = ?")
		args = append(args, filter.ParentAgentID)
	}
	if filter.ParentSessionID != "" {
		clauses = append(clauses, "parent_session_id = ?")
		args = append(args, filter.ParentSessionID)
	}
	if filter.SessionID != "" {
		clauses = append(clauses, "session_id = ?")
		args = append(args, filter.SessionID)
	}
	if filter.AgentPath != "" {
		clauses = append(clauses, "agent_path = ?")
		args = append(args, filter.AgentPath)
	}
	if filter.PathPrefix != "" {
		pathPrefix := strings.TrimRight(filter.PathPrefix, "/")
		clauses = append(clauses, "(agent_path = ? OR agent_path LIKE ?)")
		args = append(args, pathPrefix, pathPrefix+"/%")
	}
	if filter.Workflow != "" {
		clauses = append(clauses, "workflow = ?")
		args = append(args, filter.Workflow)
	}
	if filter.TeamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	if filter.TeammateID != "" {
		clauses = append(clauses, "teammate_id = ?")
		args = append(args, filter.TeammateID)
	}
	if !filter.IncludeClosed {
		clauses = append(clauses, "closed_at IS NULL")
		clauses = append(clauses, "status NOT IN (?, ?)")
		args = append(args, AgentStatusClosed, AgentStatusStale)
	}
	if filter.AfterSeq > 0 {
		clauses = append(clauses, "id > ?")
		args = append(args, filter.AfterSeq)
	}
	return clauses, args
}

// MarkAgentControlAgentSubtreeStale removes one abandoned path subtree from
// active routing while retaining a distinct diagnostic terminal state.
func (s *SQLiteGlobalAgentRegistryStore) MarkAgentControlAgentSubtreeStale(ctx context.Context, rootSessionID string, agentPath string, staleAt time.Time) (int64, error) {
	return s.markAgentControlAgentSubtreeTerminal(ctx, rootSessionID, agentPath, AgentStatusStale, "stale", staleAt)
}

func upsertAgentControlAgentTx(ctx context.Context, tx *sql.Tx, record AgentRecord) (AgentRecord, error) {
	if tx == nil {
		return AgentRecord{}, fmt.Errorf("agent control agent transaction is not initialized")
	}
	record = record.Normalize()
	if record.AgentID == "" {
		return AgentRecord{}, fmt.Errorf("agent id is required")
	}
	if record.RootSessionID == "" {
		return AgentRecord{}, fmt.Errorf("root session id is required")
	}
	if record.AgentPath == "" {
		return AgentRecord{}, fmt.Errorf("agent path is required")
	}
	now := time.Now().UTC()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	record.UpdatedAt = now
	executionReleased := 0
	if record.ExecutionReleased {
		executionReleased = 1
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO agent_control_agents (
			agent_id, root_session_id, parent_agent_id, parent_session_id, session_id, agent_path, depth,
			agent_type, nickname, workflow, team_id, teammate_id, provider, model, reasoning_effort,
			difficulty, difficulty_source, difficulty_rationale, route_source, route_warnings_json,
			fallback_used, fallback_reason, requested_provider, effective_provider, requested_model,
			effective_model, requested_reasoning_effort, effective_reasoning_effort,
			requested_permission_mode, effective_permission_mode, status, execution_released, workspace_path, created_at, updated_at, closed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(agent_id) DO UPDATE SET
			root_session_id = excluded.root_session_id,
			parent_agent_id = excluded.parent_agent_id,
			parent_session_id = excluded.parent_session_id,
			session_id = excluded.session_id,
			agent_path = excluded.agent_path,
			depth = excluded.depth,
			agent_type = excluded.agent_type,
			nickname = excluded.nickname,
			workflow = excluded.workflow,
			team_id = excluded.team_id,
			teammate_id = excluded.teammate_id,
			provider = excluded.provider,
			model = excluded.model,
			reasoning_effort = excluded.reasoning_effort,
			difficulty = excluded.difficulty,
			difficulty_source = excluded.difficulty_source,
			difficulty_rationale = excluded.difficulty_rationale,
			route_source = excluded.route_source,
			route_warnings_json = excluded.route_warnings_json,
			fallback_used = excluded.fallback_used,
			fallback_reason = excluded.fallback_reason,
			requested_provider = excluded.requested_provider,
			effective_provider = excluded.effective_provider,
			requested_model = excluded.requested_model,
			effective_model = excluded.effective_model,
			requested_reasoning_effort = excluded.requested_reasoning_effort,
			effective_reasoning_effort = excluded.effective_reasoning_effort,
			requested_permission_mode = excluded.requested_permission_mode,
			effective_permission_mode = excluded.effective_permission_mode,
			workspace_path = excluded.workspace_path,
			status = excluded.status,
			updated_at = excluded.updated_at,
			closed_at = excluded.closed_at
		ON CONFLICT(root_session_id, agent_path) DO UPDATE SET
			agent_id = excluded.agent_id,
			parent_agent_id = excluded.parent_agent_id,
			parent_session_id = excluded.parent_session_id,
			session_id = excluded.session_id,
			depth = excluded.depth,
			agent_type = excluded.agent_type,
			nickname = excluded.nickname,
			workflow = excluded.workflow,
			team_id = excluded.team_id,
			teammate_id = excluded.teammate_id,
			provider = excluded.provider,
			model = excluded.model,
			reasoning_effort = excluded.reasoning_effort,
			difficulty = excluded.difficulty,
			difficulty_source = excluded.difficulty_source,
			difficulty_rationale = excluded.difficulty_rationale,
			route_source = excluded.route_source,
			route_warnings_json = excluded.route_warnings_json,
			fallback_used = excluded.fallback_used,
			fallback_reason = excluded.fallback_reason,
			requested_provider = excluded.requested_provider,
			effective_provider = excluded.effective_provider,
			requested_model = excluded.requested_model,
			effective_model = excluded.effective_model,
			requested_reasoning_effort = excluded.requested_reasoning_effort,
			effective_reasoning_effort = excluded.effective_reasoning_effort,
			requested_permission_mode = excluded.requested_permission_mode,
			effective_permission_mode = excluded.effective_permission_mode,
			workspace_path = excluded.workspace_path,
			status = excluded.status,
			updated_at = excluded.updated_at,
			closed_at = excluded.closed_at
	`, record.AgentID, record.RootSessionID, nullAgentString(record.ParentAgentID), nullAgentString(record.ParentSessionID),
		nullAgentString(record.SessionID), record.AgentPath, record.Depth, nullAgentString(record.AgentType),
		nullAgentString(record.Nickname), nullAgentString(record.Workflow), nullAgentString(record.TeamID),
		nullAgentString(record.TeammateID), nullAgentString(record.Provider), nullAgentString(record.Model),
		nullAgentString(record.ReasoningEffort), nullAgentString(record.Difficulty), nullAgentString(record.DifficultySource),
		nullAgentString(record.DifficultyRationale), nullAgentString(record.RouteSource), routeWarningsJSON(record.RouteWarnings),
		record.FallbackUsed, nullAgentString(record.FallbackReason),
		nullAgentString(record.RequestedProvider), nullAgentString(record.EffectiveProvider),
		nullAgentString(record.RequestedModel), nullAgentString(record.EffectiveModel),
		nullAgentString(record.RequestedReasoningEffort), nullAgentString(record.EffectiveReasoningEffort),
		nullAgentString(record.RequestedPermissionMode), nullAgentString(record.EffectivePermissionMode),
		record.Status, executionReleased, nullAgentString(record.WorkspacePath), formatAgentTime(record.CreatedAt), formatAgentTime(record.UpdatedAt),
		nullableAgentTime(record.ClosedAt))
	if err != nil {
		return AgentRecord{}, fmt.Errorf("upsert agent control agent: %w", err)
	}
	record.CreatedAt = record.CreatedAt.UTC()
	record.UpdatedAt = record.UpdatedAt.UTC()
	return record, nil
}

// CloseAgentControlAgentSubtree marks one path and all descendants closed.
func (s *SQLiteGlobalAgentRegistryStore) CloseAgentControlAgentSubtree(ctx context.Context, rootSessionID string, agentPath string, closedAt time.Time) (int64, error) {
	return s.markAgentControlAgentSubtreeTerminal(ctx, rootSessionID, agentPath, AgentStatusClosed, "closed", closedAt)
}

// ReclaimAgentControlAgentSubtree closes one path and all descendants as a
// quota eviction (plan P2-8 方案 3). Rows end in the same terminal closed state
// as an orderly subagent_close, but the emitted wake event carries
// "reclaimed:<reason>" so parents, /debug and subagent_events can tell an
// automatic eviction from an operator action.
func (s *SQLiteGlobalAgentRegistryStore) ReclaimAgentControlAgentSubtree(ctx context.Context, rootSessionID string, agentPath string, reason string, reclaimedAt time.Time) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "quota"
	}
	return s.markAgentControlAgentSubtreeTerminal(ctx, rootSessionID, agentPath, AgentStatusClosed, "reclaimed:"+reason, reclaimedAt)
}

// ReactivateAgentControlAgent revives exactly one terminal row whose session is
// live again (restart recovery / explicit resume re-acquired the execution
// lease). The guard is inside the statement — only stale/closed rows move and
// an active row is never touched — so it cannot undo a concurrent close, and a
// missing or already-active row reports changed=false instead of writing.
//
// The emitted wake event carries "active" (mirroring "stale"/"closed"), so
// watchers can tell a revival from a plain upsert.
func (s *SQLiteGlobalAgentRegistryStore) ReactivateAgentControlAgent(ctx context.Context, agentID string) (AgentRecord, bool, error) {
	if s == nil {
		return AgentRecord{}, false, fmt.Errorf("agent control agent registry store is not initialized")
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return AgentRecord{}, false, fmt.Errorf("agent id is required")
	}
	db, err := s.dbHandle()
	if err != nil {
		return AgentRecord{}, false, err
	}
	result, err := db.ExecContext(ctx, `
		UPDATE agent_control_agents
		SET status = ?, closed_at = NULL, updated_at = ?, execution_released = 1
		WHERE agent_id = ?
			AND (closed_at IS NOT NULL OR status IN (?, ?))
	`, AgentStatusActive, formatAgentTime(time.Now().UTC()), agentID, AgentStatusClosed, AgentStatusStale)
	if err != nil {
		return AgentRecord{}, false, fmt.Errorf("reactivate agent control agent %s: %w", agentID, err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return AgentRecord{}, false, fmt.Errorf("read reactivated agent count: %w", err)
	}
	if count == 0 {
		return AgentRecord{}, false, nil
	}
	record, err := s.getAgentControlAgentByID(ctx, agentID)
	if err != nil {
		return AgentRecord{}, false, err
	}
	wake, err := s.appendAgentWakeEvent(ctx, record, "active")
	if err != nil {
		return record, true, err
	}
	s.notifyAgentWake(wake)
	return record, true, nil
}

func (s *SQLiteGlobalAgentRegistryStore) markAgentControlAgentSubtreeTerminal(ctx context.Context, rootSessionID string, agentPath, status, eventKind string, terminalAt time.Time) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("agent control agent registry store is not initialized")
	}
	db, err := s.dbHandle()
	if err != nil {
		return 0, err
	}
	rootSessionID = strings.TrimSpace(rootSessionID)
	agentPath = normalizeAgentPath(agentPath)
	if rootSessionID == "" {
		return 0, fmt.Errorf("root session id is required")
	}
	if agentPath == "" {
		return 0, fmt.Errorf("agent path is required")
	}
	if terminalAt.IsZero() {
		terminalAt = time.Now().UTC()
	}
	result, err := db.ExecContext(ctx, `
		UPDATE agent_control_agents
		SET status = ?, closed_at = ?, updated_at = ?, execution_released = 1
		WHERE root_session_id = ?
			AND (agent_path = ? OR agent_path LIKE ?)
			AND closed_at IS NULL
	`, status, formatAgentTime(terminalAt), formatAgentTime(time.Now().UTC()), rootSessionID, agentPath, strings.TrimRight(agentPath, "/")+"/%")
	if err != nil {
		return 0, fmt.Errorf("mark agent control agent subtree %s: %w", status, err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("read closed agent subtree count: %w", err)
	}
	if count > 0 {
		records, listErr := s.ListAgentControlAgents(ctx, AgentFilter{
			RootSessionID: rootSessionID,
			PathPrefix:    agentPath,
			IncludeClosed: true,
		})
		if listErr != nil {
			return 0, listErr
		}
		for _, record := range records {
			if !record.Closed() {
				continue
			}
			wake, wakeErr := s.appendAgentWakeEvent(ctx, record, eventKind)
			if wakeErr != nil {
				return 0, wakeErr
			}
			s.notifyAgentWake(wake)
		}
	}
	return count, nil
}

// purgeTerminalAgentsSQL and purgeAgentWakeEventsSQL are package constants
// rather than inline literals so the retention query-plan guard
// (retention_plan_test.go) can EXPLAIN the exact statements the purge executes: the
// predicate has to stay index-usable, and only a test over the real SQL catches
// a regression back to wrapping the column in datetime().
//
// Both statements order by the bare timestamp column instead of
// datetime(column): retention keeps idx_agent_control_agents_closed_at and
// idx_agent_control_agent_wake_created_at for exactly this job, and a sort over
// an expression cannot be served from an index, so the aged order used to fall
// back to a temp b-tree on every batch. Every writer stores UTC RFC3339, where
// the lexical order matches the chronological one, so the bare comparison is
// both sargable and enough to walk the index in age order. The datetime()
// predicate stays as the authority on age: it keeps rows whose timestamp cannot
// be parsed out of the purge, and it absorbs the single case where the two
// orders disagree (RFC3339Nano drops trailing zeros, so "…:00Z" sorts after
// "…:00.5Z") — a batch may then pick a row up to one second out of age order,
// which cannot change the set an aged window eventually removes.
const purgeTerminalAgentsSQL = `
		DELETE FROM agent_control_agents
		WHERE id IN (
			SELECT id FROM agent_control_agents
			WHERE closed_at IS NOT NULL
				AND closed_at < ?
				AND datetime(closed_at) IS NOT NULL
				AND datetime(closed_at) < datetime(?)
			ORDER BY closed_at ASC, id ASC
			LIMIT ?
		)
	`

const purgeAgentWakeEventsSQL = `
		DELETE FROM agent_control_agent_wake_events
		WHERE id IN (
			SELECT id FROM agent_control_agent_wake_events
			WHERE created_at < ?
				AND datetime(created_at) IS NOT NULL
				AND datetime(created_at) < datetime(?)
			ORDER BY created_at ASC, id ASC
			LIMIT ?
		)
	`

// PurgeAgentControlTerminalAgents deletes up to limit terminal rows whose
// closed_at is strictly older than closedBefore, oldest first. Live rows have
// closed_at IS NULL and can never match, so retention cannot race a child that
// is still holding quota. Rows with an unparsable timestamp are left alone
// (conservative: retention only removes what it can date).
func (s *SQLiteGlobalAgentRegistryStore) PurgeAgentControlTerminalAgents(ctx context.Context, closedBefore time.Time, limit int) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("agent control agent registry store is not initialized")
	}
	// Retention runs from the host's startup reconcile loop, which must not
	// materialize the durable file: a store that was never opened and has no
	// on-disk database has no terminal rows to prune.
	db, skip, err := s.dbHandleForRead()
	if err != nil {
		return 0, err
	}
	if skip {
		return 0, nil
	}
	if limit <= 0 {
		limit = terminalPurgeBatch
	}
	result, err := db.ExecContext(ctx, purgeTerminalAgentsSQL, formatAgentTime(closedBefore), formatAgentTime(closedBefore), limit)
	if err != nil {
		return 0, fmt.Errorf("purge terminal agent control agents: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("read purged agent control agent count: %w", err)
	}
	return count, nil
}

// PurgeAgentControlAgentWakeEvents deletes up to limit wake events older than
// createdBefore, oldest first. The log is append-only and consumed by id
// cursors, so dropping aged rows never rewinds a watcher: LastAgentControlAgentWakeSeq
// still reports the maximum id (or 0 once every row is gone, which a watcher
// treats as "no history").
func (s *SQLiteGlobalAgentRegistryStore) PurgeAgentControlAgentWakeEvents(ctx context.Context, createdBefore time.Time, limit int) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("agent control agent registry store is not initialized")
	}
	// Same lazy-open contract as PurgeAgentControlTerminalAgents: pruning an
	// absent database is a no-op, not a reason to create it.
	db, skip, err := s.dbHandleForRead()
	if err != nil {
		return 0, err
	}
	if skip {
		return 0, nil
	}
	if limit <= 0 {
		limit = terminalPurgeBatch
	}
	result, err := db.ExecContext(ctx, purgeAgentWakeEventsSQL, formatAgentTime(createdBefore), formatAgentTime(createdBefore), limit)
	if err != nil {
		return 0, fmt.Errorf("purge agent control agent wake events: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("read purged agent control agent wake event count: %w", err)
	}
	return count, nil
}

// Wake-event governance (P1-2/H3), batched half.
//
// makeRoomForAgentWakeEvent bounds a single agent as it writes; these
// statements let one retention pass converge the backlog that already exists
// (measured: 1.13M closed rows plus active agents that were never capped) with
// the observe/enforce semantics owned by retention.go. Both halves are
// deliberately narrower than PurgeAgentControlAgentWakeEvents: the closed half
// only removes rows whose status snapshot is closed/stale, and the overflow
// half only removes non-terminal rows beyond the newest K of their agent. The
// age-based whole-log purge is left untouched.
//
// The statements are package constants (like the purge pair above) so a
// query-plan guard can EXPLAIN the exact SQL the pass executes.
const countAgentWakeClosedRetentionSQL = `
		SELECT COUNT(*) FROM (
			SELECT id FROM agent_control_agent_wake_events
			WHERE status IN (?, ?)
				AND created_at < ?
				AND datetime(created_at) IS NOT NULL
				AND datetime(created_at) < datetime(?)
			ORDER BY created_at ASC, id ASC
			LIMIT ?
		)
	`

const deleteAgentWakeClosedRetentionSQL = `
		DELETE FROM agent_control_agent_wake_events
		WHERE id IN (
			SELECT id FROM agent_control_agent_wake_events
			WHERE status IN (?, ?)
				AND created_at < ?
				AND datetime(created_at) IS NOT NULL
				AND datetime(created_at) < datetime(?)
			ORDER BY created_at ASC, id ASC
			LIMIT ?
		)
	`

// The overflow pair partitions by agent_id and numbers rows newest-first, so
// "rn > keep" is exactly "older than the newest keep rows of this agent". A
// NULL status counts as non-terminal (the column postdates the first wake
// rows), while closed/stale rows never match. This is a bounded linear pass
// over the non-terminal slice of the log — it is the retention cadence that
// bounds it, not an index.
//
// 计数用**每 agent 聚合**而不是 ROW_NUMBER 窗口：窗口必须先把整个非终态切片
// 物化并排序（TEMP B-TREE）才能让 LIMIT 生效，实测 200k 行日志上 1.1s；聚合
// 形式直接流式扫覆盖索引 (agent_id, status) 且不建排序，同规模 26ms。返回的是
// **精确溢出总数**，由调用方按删除预算封顶（observe 与 enforce 仍报告同一个
// 有界数字）。删除语句保留窗口形式：它必须拿到具体行 id，且只在 enforce 下执行。
const countAgentWakeActiveOverflowSQL = `
		SELECT COALESCE(SUM(CASE WHEN cnt > ? THEN cnt - ? ELSE 0 END), 0) FROM (
			SELECT COUNT(*) AS cnt FROM agent_control_agent_wake_events
			WHERE status IS NULL OR (status <> ? AND status <> ?)
			GROUP BY agent_id
		)
	`

const deleteAgentWakeActiveOverflowSQL = `
		DELETE FROM agent_control_agent_wake_events
		WHERE id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY agent_id ORDER BY id DESC) AS rn
				FROM agent_control_agent_wake_events
				WHERE status IS NULL OR (status <> ? AND status <> ?)
			)
			WHERE rn > ?
			ORDER BY id ASC
			LIMIT ?
		)
	`

// CountAgentControlClosedWakeEvents reports how many closed/stale wake rows the
// matching DeleteAgentControlClosedWakeEvents call would remove, bounded by
// limit. It is the observe half of closed-row wake retention and never writes.
func (s *SQLiteGlobalAgentRegistryStore) CountAgentControlClosedWakeEvents(ctx context.Context, createdBefore time.Time, limit int) (int64, error) {
	return s.countAgentControlWakeRows(ctx, countAgentWakeClosedRetentionSQL, limit,
		AgentStatusClosed, AgentStatusStale, formatAgentTime(createdBefore), formatAgentTime(createdBefore))
}

// DeleteAgentControlClosedWakeEvents deletes up to limit closed/stale wake rows
// older than createdBefore, oldest first. Terminal wake rows are diagnostics
// whose age window can be shorter than the registry-row window, so a caller can
// shorten wake retention without touching the identity rows the events describe.
func (s *SQLiteGlobalAgentRegistryStore) DeleteAgentControlClosedWakeEvents(ctx context.Context, createdBefore time.Time, limit int) (int64, error) {
	return s.deleteAgentControlWakeRows(ctx, deleteAgentWakeClosedRetentionSQL, limit,
		AgentStatusClosed, AgentStatusStale, formatAgentTime(createdBefore), formatAgentTime(createdBefore))
}

// CountAgentControlActiveWakeOverflow reports how many non-terminal wake rows
// the matching DeleteAgentControlActiveWakeOverflow call would remove, bounded
// by limit. It is the observe half of the per-agent cap.
func (s *SQLiteGlobalAgentRegistryStore) CountAgentControlActiveWakeOverflow(ctx context.Context, keepPerAgent int, limit int) (int64, error) {
	if keepPerAgent < 0 {
		return 0, nil
	}
	if limit <= 0 {
		limit = terminalPurgeBatch
	}
	count, err := s.queryAgentControlWakeCount(ctx, countAgentWakeActiveOverflowSQL,
		keepPerAgent, keepPerAgent, AgentStatusClosed, AgentStatusStale)
	if err != nil {
		return 0, err
	}
	// 聚合形式返回精确溢出总数；删除半边的预算是同一个 limit，因此 observe
	// 不能报告比一次 enforce 实际能删掉更多的候选（与原窗口形式的 LIMIT 上限
	// 语义一致）。
	if count > int64(limit) {
		count = int64(limit)
	}
	return count, nil
}

// DeleteAgentControlActiveWakeOverflow deletes up to limit non-terminal wake
// rows that are older than the newest keepPerAgent rows of their own agent,
// oldest first. This converges the backlog of agents that grew before the
// append-time cap existed; it never touches terminal rows and never removes a
// row another agent needs.
func (s *SQLiteGlobalAgentRegistryStore) DeleteAgentControlActiveWakeOverflow(ctx context.Context, keepPerAgent int, limit int) (int64, error) {
	if keepPerAgent < 0 {
		return 0, nil
	}
	return s.deleteAgentControlWakeRows(ctx, deleteAgentWakeActiveOverflowSQL, limit,
		AgentStatusClosed, AgentStatusStale, keepPerAgent)
}

func (s *SQLiteGlobalAgentRegistryStore) countAgentControlWakeRows(ctx context.Context, statement string, limit int, args ...interface{}) (int64, error) {
	if limit <= 0 {
		limit = terminalPurgeBatch
	}
	return s.queryAgentControlWakeCount(ctx, statement, append(args, limit)...)
}

// queryAgentControlWakeCount 原样执行一条 wake 计数语句（不隐式追加 LIMIT 参数），
// 返回其单标量结果。聚合形式的计数把上限交给调用方封顶，因此不能再依赖
// countAgentControlWakeRows 的「末尾追加 limit」约定。
func (s *SQLiteGlobalAgentRegistryStore) queryAgentControlWakeCount(ctx context.Context, statement string, args ...interface{}) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("agent control agent registry store is not initialized")
	}
	db, skip, err := s.dbHandleForRead()
	if err != nil {
		return 0, err
	}
	if skip {
		return 0, nil
	}
	var count int64
	if err := db.QueryRowContext(ctx, statement, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count agent control wake rows: %w", err)
	}
	return count, nil
}

func (s *SQLiteGlobalAgentRegistryStore) deleteAgentControlWakeRows(ctx context.Context, statement string, limit int, args ...interface{}) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("agent control agent registry store is not initialized")
	}
	// Same lazy-open contract as PurgeAgentControlAgentWakeEvents: pruning an
	// absent database is a no-op, not a reason to create it.
	db, skip, err := s.dbHandleForRead()
	if err != nil {
		return 0, err
	}
	if skip {
		return 0, nil
	}
	if limit <= 0 {
		limit = terminalPurgeBatch
	}
	result, err := db.ExecContext(ctx, statement, append(args, limit)...)
	if err != nil {
		return 0, fmt.Errorf("prune agent control wake rows: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("read pruned agent control wake row count: %w", err)
	}
	return count, nil
}

func (s *SQLiteGlobalAgentRegistryStore) getAgentControlAgentByID(ctx context.Context, agentID string) (AgentRecord, error) {
	var record AgentRecord
	err := s.withRetryOnIOErr(func(db *sql.DB) error {
		row := db.QueryRowContext(ctx, `
		SELECT id, agent_id, root_session_id, parent_agent_id, parent_session_id, session_id, agent_path, depth,
			agent_type, nickname, workflow, team_id, teammate_id, provider, model, reasoning_effort,
			difficulty, difficulty_source, difficulty_rationale, route_source, route_warnings_json,
			fallback_used, fallback_reason, requested_provider, effective_provider, requested_model,
			effective_model, requested_reasoning_effort, effective_reasoning_effort,
			requested_permission_mode, effective_permission_mode, status, execution_released, workspace_path, created_at, updated_at, closed_at
		FROM agent_control_agents
		WHERE agent_id = ?
	`, strings.TrimSpace(agentID))
		var scanErr error
		record, scanErr = scanAgentRecord(row)
		return scanErr
	})
	if err != nil {
		return AgentRecord{}, fmt.Errorf("read agent control agent: %w", err)
	}
	return record.Normalize(), nil
}

// existingAgentControlAgentByID is the tolerant form of
// getAgentControlAgentByID: a missing row reports ok=false instead of an error,
// so a write can tell "insert" from "refresh of an unchanged identity".
func (s *SQLiteGlobalAgentRegistryStore) existingAgentControlAgentByID(ctx context.Context, agentID string) (AgentRecord, bool, error) {
	record, err := s.getAgentControlAgentByID(ctx, agentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AgentRecord{}, false, nil
		}
		return AgentRecord{}, false, err
	}
	return record, true, nil
}

// WatchAgentControlAgentWake subscribes to in-process notifications for newly
// upserted or closed durable agent identity rows. Existing rows are consumed
// through LastAgentControlAgentWakeSeq plus ListAgentControlAgents(AfterSeq).
func (s *SQLiteGlobalAgentRegistryStore) WatchAgentControlAgentWake(ctx context.Context, filter AgentWakeFilter) (<-chan AgentWakeEvent, func()) {
	out := make(chan AgentWakeEvent, 1)
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return out, func() {}
	}
	filter = filter.Normalize()
	done := make(chan struct{})
	var once sync.Once
	s.agentWakeMu.Lock()
	if s.agentWakeWatchers == nil {
		s.agentWakeWatchers = make(map[int64]globalAgentWakeWatcher)
	}
	s.nextAgentWakeWatchID++
	watchID := s.nextAgentWakeWatchID
	unwatch := func() {
		once.Do(func() {
			s.agentWakeMu.Lock()
			delete(s.agentWakeWatchers, watchID)
			s.agentWakeMu.Unlock()
			close(done)
		})
	}
	s.agentWakeWatchers[watchID] = globalAgentWakeWatcher{
		filter:  filter,
		ch:      out,
		unwatch: unwatch,
	}
	s.agentWakeMu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
			unwatch()
		case <-done:
		}
	}()
	return out, unwatch
}

// LastAgentControlAgentWakeSeq returns the durable agent wake event row-id
// high-water mark for the requested identity graph stream.
func (s *SQLiteGlobalAgentRegistryStore) LastAgentControlAgentWakeSeq(ctx context.Context, filter AgentWakeFilter) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("agent control agent registry store is not initialized")
	}
	db, skip, err := s.dbHandleForRead()
	if err != nil {
		return 0, err
	}
	if skip {
		return 0, nil
	}
	filter = filter.Normalize()
	clauses, args := agentWakeFilterClauses(filter)
	query := "SELECT COALESCE(MAX(id), 0) FROM agent_control_agent_wake_events"
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	var seq int64
	if err := db.QueryRowContext(ctx, query, args...).Scan(&seq); err != nil {
		return 0, fmt.Errorf("last agent control agent wake sequence: %w", err)
	}
	return seq, nil
}

func (s *SQLiteGlobalAgentRegistryStore) appendAgentWakeEvent(ctx context.Context, record AgentRecord, eventKind string) (AgentWakeEvent, error) {
	if s == nil {
		return AgentWakeEvent{}, fmt.Errorf("agent control agent registry store is not initialized")
	}
	db, err := s.dbHandle()
	if err != nil {
		return AgentWakeEvent{}, err
	}
	event := agentRecordWakeEvent(record, eventKind)
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	if err := s.makeRoomForAgentWakeEvent(ctx, event); err != nil {
		return AgentWakeEvent{}, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return AgentWakeEvent{}, fmt.Errorf("begin agent control agent wake transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Upserts are state snapshots, not history: watchers replay current agent
	// rows via ListAgentControlAgents(AfterSeq) and only use MAX(id) / recent
	// purge protection from this log. Coalescing prior upserts for the same
	// agent keeps the durable change feed at "latest state + real transitions"
	// instead of one row per heartbeat/materialize pass.
	if eventKind == "upsert" {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM agent_control_agent_wake_events
			WHERE agent_id = ? AND event_kind = 'upsert'
		`, event.AgentID); err != nil {
			return AgentWakeEvent{}, fmt.Errorf("coalesce agent control agent wake events: %w", err)
		}
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO agent_control_agent_wake_events (
			agent_id, root_session_id, parent_agent_id, parent_session_id,
			session_id, agent_path, depth, agent_type, workflow, team_id, teammate_id,
			status, event_kind, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, event.AgentID, event.RootSessionID, nullAgentString(event.ParentAgentID),
		nullAgentString(event.ParentSessionID), nullAgentString(event.SessionID), event.AgentPath, event.Depth,
		nullAgentString(event.AgentType), nullAgentString(event.Workflow), nullAgentString(event.TeamID),
		nullAgentString(event.TeammateID), nullAgentString(event.Status), nullAgentString(event.EventKind),
		formatAgentTime(event.CreatedAt))
	if err != nil {
		return AgentWakeEvent{}, fmt.Errorf("append agent control agent wake event: %w", err)
	}
	seq, err := result.LastInsertId()
	if err != nil {
		return AgentWakeEvent{}, fmt.Errorf("read agent control agent wake sequence: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return AgentWakeEvent{}, fmt.Errorf("commit agent control agent wake event: %w", err)
	}
	event.Seq = seq
	return event.Normalize(), nil
}

// pruneAgentWakeActiveOverflowSQL trims one agent's OLDEST non-terminal wake
// rows, keeping the newest `keep` of them. It is the append-time half of the
// per-agent wake cap (retention.go owns the batched half) and runs before the
// INSERT so a failed trim can never leave a committed row behind a reported
// error.
//
// The predicate treats a NULL status as non-terminal: the status column was
// added after the first wake rows, and an unknown status is bounded rather than
// unbounded. Closed/stale rows never match — they stay governed by age-based
// retention. The (agent_id, id) index added in init() serves both the predicate
// and the id-DESC walk, so trimming one hot agent never scans the whole log.
const pruneAgentWakeActiveOverflowSQL = `
		DELETE FROM agent_control_agent_wake_events
		WHERE id IN (
			SELECT id FROM agent_control_agent_wake_events
			WHERE agent_id = ?
				AND (status IS NULL OR (status <> ? AND status <> ?))
			ORDER BY id DESC
			LIMIT -1 OFFSET ?
		)
	`

// makeRoomForAgentWakeEvent applies the per-agent active wake cap before the
// append: a non-terminal event trims the agent down to cap-1 non-terminal rows
// so the insert lands exactly at the cap. Terminal events are left alone (they
// are not counted by the cap and are pruned by age instead), and a disabled or
// non-positive cap is a no-op.
//
// Durable semantics: this is the write-amplification bound for one hot agent.
// It only ever removes the agent's own oldest non-terminal rows — never another
// agent's rows and never terminal rows — so a watcher's catch-up window
// (LastAgentControlAgentWakeSeq plus the newest K events) stays meaningful.
func (s *SQLiteGlobalAgentRegistryStore) makeRoomForAgentWakeEvent(ctx context.Context, event AgentWakeEvent) error {
	if s == nil {
		return fmt.Errorf("agent control agent registry store is not initialized")
	}
	if agentWakeEventTerminal(event.Status) {
		return nil
	}
	keep := NormalizeMaxActiveWakeEventsPerAgent(s.cfg.MaxActiveWakeEventsPerAgent)
	if keep <= 0 {
		return nil
	}
	return s.pruneAgentWakeActiveOverflow(ctx, event.AgentID, keep-1)
}

// pruneAgentWakeActiveOverflow deletes the agent's non-terminal wake rows older
// than the newest keep rows. keep == 0 deletes every non-terminal row of that
// agent, which is what "cap = 1" means right before its next append.
func (s *SQLiteGlobalAgentRegistryStore) pruneAgentWakeActiveOverflow(ctx context.Context, agentID string, keep int) error {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" || keep < 0 {
		return nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, pruneAgentWakeActiveOverflowSQL, agentID, AgentStatusClosed, AgentStatusStale, keep); err != nil {
		return fmt.Errorf("prune agent control wake overflow for %s: %w", agentID, err)
	}
	return nil
}

// agentWakeEventTerminal reports whether a wake event row describes an already
// terminal identity. It mirrors AgentRecord.Closed for the status snapshot the
// wake row carries.
func agentWakeEventTerminal(status string) bool {
	status = strings.TrimSpace(status)
	return strings.EqualFold(status, AgentStatusClosed) || strings.EqualFold(status, AgentStatusStale)
}

func (s *SQLiteGlobalAgentRegistryStore) notifyAgentWake(event AgentWakeEvent) {
	event = event.Normalize()
	if event.Seq <= 0 {
		return
	}
	s.agentWakeMu.Lock()
	defer s.agentWakeMu.Unlock()
	for _, watcher := range s.agentWakeWatchers {
		if !agentWakeMatchesFilter(event, watcher.filter) {
			continue
		}
		select {
		case watcher.ch <- event:
		default:
		}
	}
}

func agentRecordWakeEvent(record AgentRecord, eventKind string) AgentWakeEvent {
	record = record.Normalize()
	return AgentWakeEvent{
		Seq:             record.Seq,
		AgentID:         record.AgentID,
		RootSessionID:   record.RootSessionID,
		ParentAgentID:   record.ParentAgentID,
		ParentSessionID: record.ParentSessionID,
		SessionID:       record.SessionID,
		AgentPath:       record.AgentPath,
		Depth:           record.Depth,
		AgentType:       record.AgentType,
		Workflow:        record.Workflow,
		TeamID:          record.TeamID,
		TeammateID:      record.TeammateID,
		Status:          record.Status,
		EventKind:       eventKind,
		CreatedAt:       time.Now().UTC(),
	}
}

func agentWakeMatchesFilter(event AgentWakeEvent, filter AgentWakeFilter) bool {
	event = event.Normalize()
	filter = filter.Normalize()
	if filter.RootSessionID != "" && !strings.EqualFold(event.RootSessionID, filter.RootSessionID) {
		return false
	}
	if filter.ParentAgentID != "" && !strings.EqualFold(event.ParentAgentID, filter.ParentAgentID) {
		return false
	}
	if filter.SessionID != "" && !strings.EqualFold(event.SessionID, filter.SessionID) {
		return false
	}
	if filter.AgentPath != "" && !strings.EqualFold(event.AgentPath, filter.AgentPath) {
		return false
	}
	if filter.PathPrefix != "" && !agentPathMatchesPrefix(event.AgentPath, filter.PathPrefix) {
		return false
	}
	if filter.Workflow != "" && !strings.EqualFold(event.Workflow, filter.Workflow) {
		return false
	}
	if filter.TeamID != "" && !strings.EqualFold(event.TeamID, filter.TeamID) {
		return false
	}
	if filter.TeammateID != "" && !strings.EqualFold(event.TeammateID, filter.TeammateID) {
		return false
	}
	return true
}

func agentWakeFilterClauses(filter AgentWakeFilter) ([]string, []interface{}) {
	filter = filter.Normalize()
	clauses := make([]string, 0)
	args := make([]interface{}, 0)
	if filter.RootSessionID != "" {
		clauses = append(clauses, "root_session_id = ?")
		args = append(args, filter.RootSessionID)
	}
	if filter.ParentAgentID != "" {
		clauses = append(clauses, "parent_agent_id = ?")
		args = append(args, filter.ParentAgentID)
	}
	if filter.SessionID != "" {
		clauses = append(clauses, "session_id = ?")
		args = append(args, filter.SessionID)
	}
	if filter.AgentPath != "" {
		clauses = append(clauses, "agent_path = ?")
		args = append(args, filter.AgentPath)
	}
	if filter.PathPrefix != "" {
		pathPrefix := strings.TrimRight(filter.PathPrefix, "/")
		clauses = append(clauses, "(agent_path = ? OR agent_path LIKE ?)")
		args = append(args, pathPrefix, pathPrefix+"/%")
	}
	if filter.Workflow != "" {
		clauses = append(clauses, "workflow = ?")
		args = append(args, filter.Workflow)
	}
	if filter.TeamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	if filter.TeammateID != "" {
		clauses = append(clauses, "teammate_id = ?")
		args = append(args, filter.TeammateID)
	}
	return clauses, args
}

func agentPathMatchesPrefix(path string, prefix string) bool {
	return AgentPathMatchesPrefix(path, prefix)
}

func (s *SQLiteGlobalAgentRegistryStore) init(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agent control agent registry store is not initialized")
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS agent_control_agents (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			agent_id TEXT NOT NULL UNIQUE,
			root_session_id TEXT NOT NULL,
			parent_agent_id TEXT,
			parent_session_id TEXT,
			session_id TEXT,
			agent_path TEXT NOT NULL,
			depth INTEGER NOT NULL DEFAULT 0,
			agent_type TEXT,
			nickname TEXT,
			workflow TEXT,
			team_id TEXT,
			teammate_id TEXT,
			provider TEXT,
			model TEXT,
			reasoning_effort TEXT,
			difficulty TEXT,
			difficulty_source TEXT,
			difficulty_rationale TEXT,
			route_source TEXT,
			route_warnings_json TEXT NOT NULL DEFAULT '[]',
			fallback_used INTEGER NOT NULL DEFAULT 0,
			fallback_reason TEXT,
			requested_provider TEXT,
			effective_provider TEXT,
			requested_model TEXT,
			effective_model TEXT,
			requested_reasoning_effort TEXT,
			effective_reasoning_effort TEXT,
			requested_permission_mode TEXT,
			effective_permission_mode TEXT,
			status TEXT NOT NULL,
			execution_released INTEGER NOT NULL DEFAULT 0,
			workspace_path TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			closed_at TEXT,
			UNIQUE(root_session_id, agent_path)
		);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_control_agents_active_session
			ON agent_control_agents(session_id)
			WHERE session_id IS NOT NULL AND session_id <> '' AND closed_at IS NULL;`,
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agents_root_path ON agent_control_agents(root_session_id, agent_path);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agents_parent ON agent_control_agents(parent_agent_id);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agents_team ON agent_control_agents(workflow, team_id, teammate_id);`,
		// Retention orders terminal rows by age, so the purge keeps its own index
		// instead of scanning the whole registry on every reconcile pass.
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agents_closed_at ON agent_control_agents(closed_at);`,
		`CREATE TABLE IF NOT EXISTS agent_control_agent_wake_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			agent_row_id INTEGER,
			agent_id TEXT NOT NULL,
			root_session_id TEXT NOT NULL,
			parent_agent_id TEXT,
			parent_session_id TEXT,
			session_id TEXT,
			agent_path TEXT NOT NULL,
			depth INTEGER NOT NULL DEFAULT 0,
			agent_type TEXT,
			workflow TEXT,
			team_id TEXT,
			teammate_id TEXT,
			status TEXT,
			event_kind TEXT NOT NULL,
			created_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agent_wake_root_path
			ON agent_control_agent_wake_events(root_session_id, agent_path, id);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agent_wake_session
			ON agent_control_agent_wake_events(session_id, id);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agent_wake_team
			ON agent_control_agent_wake_events(workflow, team_id, teammate_id, id);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agent_wake_created_at
			ON agent_control_agent_wake_events(created_at);`,
		// P1-2/H3: the per-agent wake cap walks one agent's rows newest-first,
		// so it needs its own index instead of a full scan of the append-only log.
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agent_wake_agent
			ON agent_control_agent_wake_events(agent_id, id);`,
		// H3 observe-mode overflow count aggregates the non-terminal slice per
		// agent. Without status in the index that aggregate degrades to one
		// random table lookup per row; with the covering pair the whole
		// count streams from the index. Measured on a 200k-row log: 1.1s ->
		// 26ms native (47x), and wasm SQLite amplifies the gap to tens of
		// seconds per observe pass (the reconciler's immediate startup pass).
		`CREATE INDEX IF NOT EXISTS idx_agent_control_agent_wake_agent_status
			ON agent_control_agent_wake_events(agent_id, status);`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize agent control agent registry: %w", err)
		}
	}
	if err := s.ensureAgentControlAgentRouteColumns(ctx); err != nil {
		return err
	}
	return nil
}

func (s *SQLiteGlobalAgentRegistryStore) ensureAgentControlAgentRouteColumns(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info(agent_control_agents)")
	if err != nil {
		return fmt.Errorf("inspect agent control agent columns: %w", err)
	}
	defer rows.Close()
	existing := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var defaultValue interface{}
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			return fmt.Errorf("scan agent control agent column: %w", err)
		}
		existing[strings.TrimSpace(name)] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	columns := []struct {
		Name string
		SQL  string
	}{
		{Name: "provider", SQL: "ALTER TABLE agent_control_agents ADD COLUMN provider TEXT"},
		{Name: "model", SQL: "ALTER TABLE agent_control_agents ADD COLUMN model TEXT"},
		{Name: "reasoning_effort", SQL: "ALTER TABLE agent_control_agents ADD COLUMN reasoning_effort TEXT"},
		{Name: "difficulty", SQL: "ALTER TABLE agent_control_agents ADD COLUMN difficulty TEXT"},
		{Name: "difficulty_source", SQL: "ALTER TABLE agent_control_agents ADD COLUMN difficulty_source TEXT"},
		{Name: "difficulty_rationale", SQL: "ALTER TABLE agent_control_agents ADD COLUMN difficulty_rationale TEXT"},
		{Name: "route_source", SQL: "ALTER TABLE agent_control_agents ADD COLUMN route_source TEXT"},
		{Name: "route_warnings_json", SQL: "ALTER TABLE agent_control_agents ADD COLUMN route_warnings_json TEXT NOT NULL DEFAULT '[]'"},
		{Name: "fallback_used", SQL: "ALTER TABLE agent_control_agents ADD COLUMN fallback_used INTEGER NOT NULL DEFAULT 0"},
		{Name: "fallback_reason", SQL: "ALTER TABLE agent_control_agents ADD COLUMN fallback_reason TEXT"},
		{Name: "requested_provider", SQL: "ALTER TABLE agent_control_agents ADD COLUMN requested_provider TEXT"},
		{Name: "effective_provider", SQL: "ALTER TABLE agent_control_agents ADD COLUMN effective_provider TEXT"},
		{Name: "requested_model", SQL: "ALTER TABLE agent_control_agents ADD COLUMN requested_model TEXT"},
		{Name: "effective_model", SQL: "ALTER TABLE agent_control_agents ADD COLUMN effective_model TEXT"},
		{Name: "requested_reasoning_effort", SQL: "ALTER TABLE agent_control_agents ADD COLUMN requested_reasoning_effort TEXT"},
		{Name: "effective_reasoning_effort", SQL: "ALTER TABLE agent_control_agents ADD COLUMN effective_reasoning_effort TEXT"},
		{Name: "requested_permission_mode", SQL: "ALTER TABLE agent_control_agents ADD COLUMN requested_permission_mode TEXT"},
		{Name: "effective_permission_mode", SQL: "ALTER TABLE agent_control_agents ADD COLUMN effective_permission_mode TEXT"},
		{Name: "execution_released", SQL: "ALTER TABLE agent_control_agents ADD COLUMN execution_released INTEGER NOT NULL DEFAULT 0"},
		{Name: "workspace_path", SQL: "ALTER TABLE agent_control_agents ADD COLUMN workspace_path TEXT"},
	}
	for _, column := range columns {
		if existing[column.Name] {
			continue
		}
		if _, err := s.db.ExecContext(ctx, column.SQL); err != nil {
			return fmt.Errorf("add agent control agent column %s: %w", column.Name, err)
		}
	}
	return nil
}

type agentRecordScanner interface {
	Scan(dest ...interface{}) error
}

func scanAgentRecord(scanner agentRecordScanner) (AgentRecord, error) {
	var (
		record                   AgentRecord
		parentAgentID            sql.NullString
		parentSessionID          sql.NullString
		sessionID                sql.NullString
		agentType                sql.NullString
		nickname                 sql.NullString
		workflow                 sql.NullString
		teamID                   sql.NullString
		teammateID               sql.NullString
		provider                 sql.NullString
		model                    sql.NullString
		reasoningEffort          sql.NullString
		difficulty               sql.NullString
		difficultySource         sql.NullString
		difficultyRationale      sql.NullString
		routeSource              sql.NullString
		routeWarningsRaw         string
		fallbackUsed             int
		fallbackReason           sql.NullString
		requestedProvider        sql.NullString
		effectiveProvider        sql.NullString
		requestedModel           sql.NullString
		effectiveModel           sql.NullString
		requestedReasoningEffort sql.NullString
		effectiveReasoningEffort sql.NullString
		// execution_released is scanned below so the quota count and
		// ListAgentControlAgents share one persisted occupancy bit.
		// requested_permission_mode is kept with the route columns above.
		requestedPermissionMode sql.NullString
		effectivePermissionMode sql.NullString
		executionReleased       int
		workspacePath           sql.NullString
		createdRaw              string
		updatedRaw              string
		closedRaw               sql.NullString
	)
	if err := scanner.Scan(&record.Seq, &record.AgentID, &record.RootSessionID, &parentAgentID, &parentSessionID,
		&sessionID, &record.AgentPath, &record.Depth, &agentType, &nickname, &workflow, &teamID,
		&teammateID, &provider, &model, &reasoningEffort, &difficulty, &difficultySource,
		&difficultyRationale, &routeSource, &routeWarningsRaw, &fallbackUsed, &fallbackReason,
		&requestedProvider, &effectiveProvider, &requestedModel, &effectiveModel,
		&requestedReasoningEffort, &effectiveReasoningEffort,
		&requestedPermissionMode, &effectivePermissionMode,
		&record.Status, &executionReleased, &workspacePath, &createdRaw, &updatedRaw, &closedRaw); err != nil {
		return AgentRecord{}, err
	}
	record.ParentAgentID = parentAgentID.String
	record.ParentSessionID = parentSessionID.String
	record.SessionID = sessionID.String
	record.AgentType = agentType.String
	record.Nickname = nickname.String
	record.Workflow = workflow.String
	record.TeamID = teamID.String
	record.TeammateID = teammateID.String
	record.Provider = provider.String
	record.Model = model.String
	record.ReasoningEffort = reasoningEffort.String
	record.Difficulty = difficulty.String
	record.DifficultySource = difficultySource.String
	record.DifficultyRationale = difficultyRationale.String
	record.RouteSource = routeSource.String
	record.RouteWarnings = parseRouteWarningsJSON(routeWarningsRaw)
	record.FallbackUsed = fallbackUsed != 0
	record.FallbackReason = fallbackReason.String
	record.RequestedProvider = requestedProvider.String
	record.EffectiveProvider = effectiveProvider.String
	record.RequestedModel = requestedModel.String
	record.EffectiveModel = effectiveModel.String
	record.RequestedReasoningEffort = requestedReasoningEffort.String
	record.EffectiveReasoningEffort = effectiveReasoningEffort.String
	record.RequestedPermissionMode = requestedPermissionMode.String
	record.EffectivePermissionMode = effectivePermissionMode.String
	record.ExecutionReleased = executionReleased != 0
	record.WorkspacePath = workspacePath.String
	if createdRaw != "" {
		record.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	}
	if updatedRaw != "" {
		record.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	}
	if closedRaw.Valid && strings.TrimSpace(closedRaw.String) != "" {
		closedAt, _ := time.Parse(time.RFC3339Nano, closedRaw.String)
		record.ClosedAt = &closedAt
	}
	return record, nil
}

func resolveLazyGlobalAgentDSN(cfg *GlobalAgentStoreConfig) (string, string, error) {
	if cfg == nil {
		cfg = &GlobalAgentStoreConfig{}
	}
	if path := strings.TrimSpace(cfg.Path); path != "" {
		return ensureGlobalMailboxDSNOptions(path), path, nil
	}
	if dsn := strings.TrimSpace(cfg.DSN); dsn != "" {
		return ensureGlobalMailboxDSNOptions(dsn), "", nil
	}
	// DSN 必须唯一：粗粒度时钟下同一 tick 内建的两个 store 会解析到同一个
	// cache=shared 内存库，互相看到对方的行（artifact/background/chat 的
	// 默认内存 DSN 同样使用 uuid）。
	return ensureGlobalMailboxDSNOptions(fmt.Sprintf("file:agent-control-agent-registry-%s?mode=memory&cache=shared", uuid.NewString())), "", nil
}

func nullAgentString(value string) interface{} {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func routeWarningsJSON(values []string) string {
	values = trimAgentRecordStrings(values)
	if len(values) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

func parseRouteWarningsJSON(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return trimAgentRecordStrings(values)
}

func formatAgentTime(value time.Time) string {
	if value.IsZero() {
		value = time.Now().UTC()
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func nullableAgentTime(value *time.Time) interface{} {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}
