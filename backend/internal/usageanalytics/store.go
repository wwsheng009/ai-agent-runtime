package usageanalytics

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"

	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
)

// DefaultDBFileName 分析库文件名；与 session_runtime.sqlite 同目录。
const DefaultDBFileName = "usage_analytics.sqlite"

// EnvDBPath 覆盖默认分析库路径（测试/自定义部署）。
// 未设置时使用契约默认值，生产行为不变。
const EnvDBPath = "AICLI_USAGE_ANALYTICS_DB"

// defaultBusyTimeout SQLite 写锁等待（事件驱动写入为短事务）。
const defaultBusyTimeout = 5 * time.Second

// defaultWALSizeLimit caps the reused WAL file after checkpoints. The WAL can
// otherwise remain at its historical high-water mark even when no frames are
// outstanding, which is pure disk overhead for a multi-GB analytics store.
const defaultWALSizeLimit = 64 * 1024 * 1024

// 打开期瞬时锁重试（与 internal/chat.SQLiteRuntimeStore 同策略）。
//
// 并发场景是常态而非例外：一台开发机上会同时跑多个 aicli 进程与
// runtime-server，它们共享同一个分析库并各自在启动时 migrate。migrate 需要
// 写锁，落败的连接会拿到 "database is locked"。此前 Open 直接把错误抛给
// 调用方（调用方静默吞掉），于是落败进程在整个生命周期内一条用量行都不写：
// 分析库看着"几乎为空"，而镜像缓存表却有完整明细。
const (
	openLockRetries       = 10
	openLockRetryBaseWait = 50 * time.Millisecond
	openLockRetryMaxWait  = 500 * time.Millisecond
)

// writeLockRetryWait 单条写入遇到瞬时锁冲突时的一次性重试间隔。
const writeLockRetryWait = 25 * time.Millisecond

// DefaultDBPath 返回契约规定的默认分析库路径：
// ~/.aicli/sessions/runtime/usage_analytics.sqlite。
// 环境变量 AICLI_USAGE_ANALYTICS_DB 可覆盖（测试隔离用，默认值不变）。
func DefaultDBPath() string {
	if override := strings.TrimSpace(os.Getenv(EnvDBPath)); override != "" {
		return override
	}
	return filepath.Join(aiclipaths.DefaultSessionsDir(), "runtime", DefaultDBFileName)
}

// PathFromRuntimeStore 由 runtime store 的落盘路径推导同目录分析库路径。
// 空路径返回空字符串（调用方决定回退策略）。
func PathFromRuntimeStore(runtimeStorePath string) string {
	path := strings.TrimSpace(runtimeStorePath)
	if path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(path), DefaultDBFileName)
}

// Config 打开参数。
type Config struct {
	// Path 分析库路径；空值使用 DefaultDBPath()。
	Path string
	// ReadOnly 只读打开：库不存在时所有查询返回空结果而非错误。
	ReadOnly bool
	// BusyTimeout 写锁等待；零值使用 defaultBusyTimeout。
	BusyTimeout time.Duration
}

// Store 是分析库句柄：迁移、语句重用与只读降级。
type Store struct {
	db *sql.DB
	// reader 是独立只读连接池（仅可写 Store 拥有）：WAL 下读不被写入事务
	// 占住写连接；查询永远不排队等待 writer。只读打开时 reader 为 nil，
	// readDB() 回退到 db。
	reader   *sql.DB
	path     string
	readOnly bool
	// empty 只读打开但库/表不存在：查询返回空结果（不是错误）。
	empty bool

	mu sync.Mutex

	// statsOnce/statsAvailable：schema v3 预聚合列能力探测缓存
	// （可写迁移成功后直接置位；只读库按 user_version + 列集合惰性探测）。
	statsOnce      sync.Once
	statsAvailable bool
	// parentColumnOnce/parentColumnExists：usage_sessions.parent_session_id
	// 能力探测缓存（列表默认过滤子代理子会话用；只读旧库缺列时退化为不过滤）。
	parentColumnOnce   sync.Once
	parentColumnExists bool
	// cacheRatioColumnOnce/cacheRatioColumnsReady：usage_requests 的缓存比率
	// 提升列能力探测缓存。schema v5 可写库迁移后直接置位；只读旧库惰性探测。
	cacheRatioColumnOnce sync.Once
	cacheRatioColumns    bool
	// statsGen 写入代数：请求终态落库后自增，供服务端查询缓存惰性失效。
	statsGen atomic.Uint64
}

// Open 打开（必要时创建并迁移）分析库。
//
// 抛出的错误只可能是确定性失败（路径不可写、schema 损坏）；瞬时写锁冲突
// （并发进程同时 migrate）按 openLockRetries 退避重试，避免多进程同时启动
// 时部分进程静默失去采集能力。
func Open(cfg Config) (*Store, error) {
	path := strings.TrimSpace(cfg.Path)
	if path == "" {
		path = DefaultDBPath()
	}
	path = filepath.Clean(path)

	if cfg.ReadOnly {
		return openReadOnly(path, cfg.BusyTimeout), nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create usage analytics dir: %w", err)
	}
	var lastErr error
	for attempt := 0; attempt <= openLockRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(openLockRetryWait(attempt - 1))
		}
		store, err := openWritable(path, cfg.BusyTimeout)
		if err == nil {
			if attempt > 0 {
				degradeWarn("分析库 %s 在 %d 次锁重试后打开成功（并发进程启动竞争写锁）", path, attempt)
			}
			return store, nil
		}
		lastErr = err
		if !isLockedError(err) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("open usage analytics db after %d lock retries: %w", openLockRetries, lastErr)
}

// openWritable 建立一次可写连接并完成迁移（不做锁重试，由 Open 负责）。
func openWritable(path string, busyTimeout time.Duration) (*Store, error) {
	store := &Store{path: path}
	// _txlock=immediate：写事务一开始就取写锁。默认 deferred 事务在
	// "先读旧计数、再写" 的升级路径上遇到并发进程写锁会立即返回
	// SQLITE_BUSY（busy_timeout 不适用），而分析库在多进程间共享是常态。
	db, err := sql.Open("sqlite3", writableDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open usage analytics db: %w", err)
	}
	// 单连接是必须的：PRAGMA 是连接级设置，池化多连接时 busy_timeout 只会
	// 落在恰好吃到该语句的那条连接上，其余连接在锁冲突上立即 SQLITE_BUSY；
	// 而写入错误此前被调用方静默丢弃 → 丢行且无痕迹。分析库的写入是事件
	// 驱动的短事务，单连接足够（与 internal/chat.SQLiteRuntimeStore 一致）。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store.db = db
	if err := store.migrate(busyTimeout); err != nil {
		_ = db.Close()
		store.db = nil
		return nil, err
	}
	if reader, err := openReadPool(path, busyTimeout); err == nil {
		store.reader = reader
	} else {
		// 只读连接打不开不阻断采集；查询退回写连接（行为与旧版一致）。
		degradeWarn("分析库只读连接池打开失败，查询回退写连接: %v", err)
	}
	return store, nil
}

// openReadPool 为可写 Store 建立独立只读连接池。
//
// 背景：分析库原来只有一条 SetMaxOpenConns(1) 的可写连接，查询与事件写入
// 共用它。runtime-server 持续采集时，读请求会无限等待唯一连接（database/sql
// 连接获取没有超时），HTTP 侧最终被前端 AbortSignal 10s 中止，显示
// "signal timed out"。WAL 允许读写并发，因此这里用 mode=ro 的独立连接池承载
// 所有查询；写连接只服务迁移与采集事务。
func openReadPool(path string, busyTimeout time.Duration) (*sql.DB, error) {
	if busyTimeout <= 0 {
		busyTimeout = defaultBusyTimeout
	}
	dsn := readOnlyDSN(path)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	dsn += sep + fmt.Sprintf("_pragma=busy_timeout(%d)&_pragma=query_only(1)",
		busyTimeout.Milliseconds())
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	// 4 条读连接覆盖 overview 的并发子查询与独立观测面板；再多会放大每条
	// SQLite 连接各自的页缓存。
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// openReadOnly 只读打开：库不存在时返回空 store（查询返回空结果而非错误）。
func openReadOnly(path string, busyTimeout time.Duration) *Store {
	store := &Store{path: path, readOnly: true}
	if _, err := os.Stat(path); err != nil {
		store.empty = true
		return store
	}
	dsn := readOnlyDSN(path)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	if busyTimeout <= 0 {
		busyTimeout = defaultBusyTimeout
	}
	dsn += sep + fmt.Sprintf("_pragma=busy_timeout(%d)&_pragma=query_only(1)",
		busyTimeout.Milliseconds())
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		store.empty = true
		return store
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		store.empty = true
		return store
	}
	store.db = db
	return store
}

// openLockRetryWait 返回第 retry 次重试（0-based）前的退避时长。
func openLockRetryWait(retry int) time.Duration {
	if retry < 0 {
		retry = 0
	}
	wait := openLockRetryBaseWait
	for i := 0; i < retry && wait < openLockRetryMaxWait; i++ {
		wait *= 2
	}
	if wait > openLockRetryMaxWait {
		wait = openLockRetryMaxWait
	}
	return wait
}

// isLockedError 报告 err 是否为瞬时 SQLite 锁冲突。
func isLockedError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") ||
		strings.Contains(message, "database table is locked") ||
		strings.Contains(message, "database schema is locked")
}

// Close 关闭数据库句柄（幂等）。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reader != nil {
		_ = s.reader.Close()
		s.reader = nil
	}
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// Path 返回分析库路径。
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// ReadOnly 报告打开模式。
func (s *Store) ReadOnly() bool {
	if s == nil {
		return false
	}
	return s.readOnly
}

// Empty 报告只读降级（库或表不存在）。
func (s *Store) Empty() bool {
	if s == nil {
		return true
	}
	return s.empty || s.db == nil
}

func readOnlyDSN(path string) string {
	slashed := filepath.ToSlash(path)
	if strings.HasPrefix(slashed, "file:") {
		return slashed
	}
	if !strings.HasPrefix(slashed, "/") && !looksLikeDrivePath(slashed) {
		slashed = "./" + slashed
	}
	return "file:" + slashed + "?mode=ro"
}

// writableDSN 构造可写 DSN：文件 URI + _txlock=immediate（见 openWritable）。
func writableDSN(path string) string {
	slashed := filepath.ToSlash(path)
	if strings.HasPrefix(slashed, "file:") {
		if strings.Contains(slashed, "?") {
			return slashed + "&_txlock=immediate"
		}
		return slashed + "?_txlock=immediate"
	}
	if !strings.HasPrefix(slashed, "/") && !looksLikeDrivePath(slashed) {
		slashed = "./" + slashed
	}
	return "file:" + slashed + "?_txlock=immediate"
}

func looksLikeDrivePath(path string) bool {
	return len(path) >= 3 && path[1] == ':' && (path[2] == '/' || path[2] == '\\')
}

// migrate 建表 + 建索引（幂等，v1 契约表结构）。
func (s *Store) migrate(busyTimeout time.Duration) error {
	if s == nil || s.db == nil {
		return nil
	}
	if busyTimeout <= 0 {
		busyTimeout = defaultBusyTimeout
	}
	statements := []string{
		fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeout.Milliseconds()),
		"PRAGMA journal_mode=WAL",
		fmt.Sprintf("PRAGMA journal_size_limit=%d", defaultWALSizeLimit),
		"PRAGMA synchronous=NORMAL",
		"PRAGMA foreign_keys=ON",
		`CREATE TABLE IF NOT EXISTS usage_monitor_attempts (
  session_id TEXT NOT NULL, archive_id TEXT NOT NULL, attempt INTEGER NOT NULL,
  provider TEXT NOT NULL, generation INTEGER NOT NULL, window_id INTEGER NOT NULL,
  started_at_unix_nano INTEGER NOT NULL, payload_bytes INTEGER NOT NULL,
  eligible INTEGER NOT NULL, reported_input INTEGER, cache_read INTEGER,
  request_json TEXT NOT NULL, tools_json TEXT NOT NULL, tool_count INTEGER NOT NULL,
  PRIMARY KEY(session_id, archive_id, attempt)
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_monitor_time ON usage_monitor_attempts(started_at_unix_nano)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_monitor_thread ON usage_monitor_attempts(session_id, archive_id, provider, generation, attempt, tool_count)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_monitor_window ON usage_monitor_attempts(session_id, archive_id, provider, generation, window_id, attempt)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_monitor_turn ON usage_monitor_attempts(session_id, archive_id, provider, generation, ` + monitorTurnRefSQL + `, attempt)`,
		`CREATE TABLE IF NOT EXISTS usage_monitor_heads (
  session_id TEXT NOT NULL, archive_id TEXT NOT NULL, through_attempt INTEGER NOT NULL,
  PRIMARY KEY(session_id, archive_id)
)`,
		`CREATE TABLE IF NOT EXISTS usage_monitor_retention (
  id INTEGER PRIMARY KEY CHECK(id=1), cutoff_ns INTEGER NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS usage_requests (
  llm_request_id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  parent_session_id TEXT NOT NULL DEFAULT '',
  root_session_id TEXT NOT NULL DEFAULT '',
  subagent_id TEXT NOT NULL DEFAULT '',
  trace_id TEXT NOT NULL DEFAULT '',
  turn_id TEXT NOT NULL DEFAULT '',
  step INTEGER NOT NULL DEFAULT 0,
  provider TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  cache_status TEXT NOT NULL DEFAULT '',
  success INTEGER NOT NULL DEFAULT 0,
  error_category TEXT NOT NULL DEFAULT '',
  started_at_unix_nano INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  first_token_ms INTEGER NOT NULL DEFAULT 0,
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
  uncached_input_tokens INTEGER NOT NULL DEFAULT 0,
  input_total_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  usage_available INTEGER NOT NULL DEFAULT 0,
  cache_hit_ratio REAL,
  cache_write_ratio REAL,
  record_json BLOB NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_session_started ON usage_requests(session_id, started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_started ON usage_requests(started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_time_step_id ON usage_requests(started_at_unix_nano DESC, step DESC, llm_request_id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_provider ON usage_requests(provider)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_model ON usage_requests(model)`,
		// 查询侧使用 LOWER(provider/model) 做大小写不敏感过滤；原始值列上的
		// 普通索引不会被该表达式命中，补表达式索引（仍保留旧索引兼容旧库）。
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_provider_lower ON usage_requests(LOWER(provider), started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_model_lower ON usage_requests(LOWER(model), started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_requests_trace ON usage_requests(session_id, trace_id, step)`,
		`CREATE TABLE IF NOT EXISTS usage_sessions (
  session_id TEXT PRIMARY KEY,
  parent_session_id TEXT NOT NULL DEFAULT '',
  subagent_id TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  project_path TEXT NOT NULL DEFAULT '',
  working_directory TEXT NOT NULL DEFAULT '',
  provider TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  protocol TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  started_at_unix_nano INTEGER NOT NULL DEFAULT 0,
  ended_at_unix_nano INTEGER NOT NULL DEFAULT 0,
  updated_at_unix_nano INTEGER NOT NULL DEFAULT 0,
  meta_json BLOB
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_sessions_started ON usage_sessions(started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_sessions_project ON usage_sessions(project_path)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_sessions_provider ON usage_sessions(provider)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_sessions_status ON usage_sessions(status)`,
		// 复合索引：时间窗 + 常用过滤维度，覆盖 Summarize/ListSessions 的 WHERE + ORDER BY
		`CREATE INDEX IF NOT EXISTS idx_usage_sessions_time_provider_model_status ON usage_sessions(started_at_unix_nano DESC, provider, model, status)`,
		// ---- schema v2（方案 §5.1）：工具调用 / 子代理 / 回合级终值 ----
		`CREATE TABLE IF NOT EXISTS usage_tool_calls (
  tool_call_id            TEXT PRIMARY KEY,
  session_id              TEXT NOT NULL DEFAULT '',
  trace_id                TEXT NOT NULL DEFAULT '',
  turn_id                 TEXT NOT NULL DEFAULT '',
  step                    INTEGER NOT NULL DEFAULT 0,
  tool_name               TEXT NOT NULL DEFAULT '',
  source                  TEXT NOT NULL DEFAULT '',
  kind                    TEXT NOT NULL DEFAULT '',
  outcome                 TEXT NOT NULL DEFAULT '',
  ok                      INTEGER,
  empty_result            INTEGER NOT NULL DEFAULT 0,
  error_code              TEXT NOT NULL DEFAULT '',
  retryable               INTEGER,
  failed_count            INTEGER NOT NULL DEFAULT 0,
  succeeded_count         INTEGER NOT NULL DEFAULT 0,
  started_at_unix_nano    INTEGER NOT NULL DEFAULT 0,
  completed_at_unix_nano  INTEGER NOT NULL DEFAULT 0,
  duration_ms             INTEGER NOT NULL DEFAULT 0,
  record_json             BLOB
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_tool_calls_session ON usage_tool_calls(session_id, started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_tool_calls_name ON usage_tool_calls(tool_name)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_tool_calls_outcome ON usage_tool_calls(outcome, error_code)`,
		// 工具统计按时间窗聚合（无 session）时，原索引只能全表扫描；补时间索引
		// 与 (tool_name, started) 组合索引，覆盖"工具 + 时间窗"查询。
		`CREATE INDEX IF NOT EXISTS idx_usage_tool_calls_started ON usage_tool_calls(started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_tool_calls_tool_started ON usage_tool_calls(tool_name, started_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_tool_calls_time_group ON usage_tool_calls(started_at_unix_nano DESC, tool_name, outcome)`,
		`CREATE TABLE IF NOT EXISTS usage_subagents (
  subagent_id             TEXT NOT NULL DEFAULT '',
  parent_session_id       TEXT NOT NULL DEFAULT '',
  batch_id                TEXT NOT NULL DEFAULT '',
  child_session_id        TEXT NOT NULL DEFAULT '',
  role                    TEXT NOT NULL DEFAULT '',
  task_type               TEXT NOT NULL DEFAULT '',
  task_subject            TEXT NOT NULL DEFAULT '',
  read_only               INTEGER NOT NULL DEFAULT 0,
  success                 INTEGER,
  completion_reason       TEXT NOT NULL DEFAULT '',
  failure_category        TEXT NOT NULL DEFAULT '',
  error_code              TEXT NOT NULL DEFAULT '',
  attempt                 INTEGER NOT NULL DEFAULT 1,
  max_attempts            INTEGER NOT NULL DEFAULT 1,
  retry_reason            TEXT NOT NULL DEFAULT '',
  cancel_source           TEXT NOT NULL DEFAULT '',
  retry_skipped           TEXT NOT NULL DEFAULT '',
  partial_output          INTEGER NOT NULL DEFAULT 0,
  id_synthesized          INTEGER NOT NULL DEFAULT 0,
  duration_ms             INTEGER NOT NULL DEFAULT 0,
  started_at_unix_nano    INTEGER NOT NULL DEFAULT 0,
  completed_at_unix_nano  INTEGER NOT NULL DEFAULT 0,
  usage_total_tokens      INTEGER NOT NULL DEFAULT 0,
  budget_tokens           INTEGER NOT NULL DEFAULT 0,
  source                  TEXT NOT NULL DEFAULT '',
  conflict_count          INTEGER NOT NULL DEFAULT 0,
  record_json             BLOB,
  PRIMARY KEY (subagent_id, parent_session_id, batch_id)
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_session ON usage_subagents(parent_session_id, completed_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_fail ON usage_subagents(success, failure_category)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_completed ON usage_subagents(completed_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_started ON usage_subagents(started_at_unix_nano DESC)`,
		`CREATE TABLE IF NOT EXISTS usage_turns (
  session_id                   TEXT NOT NULL,
  turn_id                      TEXT NOT NULL,
  trace_id                     TEXT NOT NULL DEFAULT '',
  success                      INTEGER,
  completion_reason            TEXT NOT NULL DEFAULT '',
  error_code                   TEXT NOT NULL DEFAULT '',
  steps                        INTEGER NOT NULL DEFAULT 0,
  duration_ms                  INTEGER NOT NULL DEFAULT 0,
  tool_error_count             INTEGER NOT NULL DEFAULT 0,
  recovered_tool_error_count   INTEGER NOT NULL DEFAULT 0,
  unrecovered_tool_error_count INTEGER NOT NULL DEFAULT 0,
  tool_failure_streak          INTEGER NOT NULL DEFAULT 0,
  last_tool_success            TEXT NOT NULL DEFAULT '',
  prompt_tokens                INTEGER NOT NULL DEFAULT 0,
  completion_tokens            INTEGER NOT NULL DEFAULT 0,
  total_tokens                 INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens            INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens             INTEGER NOT NULL DEFAULT 0,
  started_at_unix_nano         INTEGER NOT NULL DEFAULT 0,
  ended_at_unix_nano           INTEGER NOT NULL DEFAULT 0,
  record_json                  BLOB,
  PRIMARY KEY (session_id, turn_id)
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_turns_time ON usage_turns(session_id, ended_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_turns_started ON usage_turns(started_at_unix_nano DESC)`,
		// ---- 路由切换观测（主 Agent / 子 Agent）：统一表 + 维度索引 ----
		// 幂等 DDL：老库打开时自动补表，无需单独版本迁移（与 v2 三表同策略）。
		`CREATE TABLE IF NOT EXISTS usage_routes (
  route_event_id          TEXT PRIMARY KEY,
  session_id              TEXT NOT NULL DEFAULT '',
  parent_session_id       TEXT NOT NULL DEFAULT '',
  child_session_id        TEXT NOT NULL DEFAULT '',
  trace_id                TEXT NOT NULL DEFAULT '',
  scope                   TEXT NOT NULL DEFAULT '',
  kind                    TEXT NOT NULL DEFAULT '',
  agent_id                TEXT NOT NULL DEFAULT '',
  role                    TEXT NOT NULL DEFAULT '',
  goal                    TEXT NOT NULL DEFAULT '',
  task_type               TEXT NOT NULL DEFAULT '',
  task_subject            TEXT NOT NULL DEFAULT '',
  step                    INTEGER NOT NULL DEFAULT 0,
  reason                  TEXT NOT NULL DEFAULT '',
  source                  TEXT NOT NULL DEFAULT '',
  difficulty              TEXT NOT NULL DEFAULT '',
  difficulty_source       TEXT NOT NULL DEFAULT '',
  provider                TEXT NOT NULL DEFAULT '',
  model                   TEXT NOT NULL DEFAULT '',
  reasoning_effort        TEXT NOT NULL DEFAULT '',
  route_changed           INTEGER,
  fallback_used           INTEGER,
  fallback_reason         TEXT NOT NULL DEFAULT '',
  candidate_count         INTEGER NOT NULL DEFAULT 0,
  warning_count           INTEGER NOT NULL DEFAULT 0,
  attempt                 INTEGER NOT NULL DEFAULT 0,
  max_attempts            INTEGER NOT NULL DEFAULT 0,
  batch_id                TEXT NOT NULL DEFAULT '',
  recorded_at_unix_nano   INTEGER NOT NULL DEFAULT 0,
  warnings_json           TEXT NOT NULL DEFAULT '',
  candidates_json         TEXT NOT NULL DEFAULT '',
  record_json             BLOB
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_routes_session ON usage_routes(session_id, recorded_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_routes_time ON usage_routes(recorded_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_routes_scope ON usage_routes(scope, kind, recorded_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_routes_route ON usage_routes(provider, model)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_routes_source ON usage_routes(source, difficulty)`,
		// ---- 渲染围栏丢弃诊断（P1-1b）：/analytics/errors 的 "fence" 来源 ----
		// 幂等 DDL：老库打开时自动补表（与 v2 三表 / usage_routes 同策略）。
		`CREATE TABLE IF NOT EXISTS usage_render_fence_drops (
  session_id             TEXT NOT NULL DEFAULT '',
  turn_id                TEXT NOT NULL DEFAULT '',
  dropped_class          TEXT NOT NULL,
  reason                 TEXT NOT NULL DEFAULT '',
  count                  INTEGER NOT NULL DEFAULT 0,
  first_at_unix_nano     INTEGER NOT NULL DEFAULT 0,
  last_at_unix_nano      INTEGER NOT NULL DEFAULT 0,
  record_json            BLOB,
  PRIMARY KEY (session_id, turn_id, dropped_class)
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_render_fence_drops_time ON usage_render_fence_drops(last_at_unix_nano DESC)`,
		// ---- LSP 后写请求（§4.3 基线的事实源，从此不再回扫 chat-logs）----
		//
		// 为什么入库而不继续读 runtime-events.jsonl：那份日志有保留策略，会清理
		// 老会话（docs/analysis/nondb-error-deep-analysis-and-optimization-20260927.md
		// 记录 184 个采样会话里 146 个文件已被清理）。以日志为事实源意味着基线
		// 数字会随轮转无声退化，而 UI 不会提示覆盖率不足。
		//
		// 幂等 DDL：老库打开时自动补表（与 v2 三表 / usage_routes / fence 同策略）。
		// 复合主键是"一次后写请求"的自然标识：(会话, 文件指纹, 池成员, 时刻)。
		// 同一文件同一纳秒被写两次不是真实场景，故该键足以保证重复投递不重复计数。
		`CREATE TABLE IF NOT EXISTS usage_lsp_requests (
  session_id            TEXT NOT NULL DEFAULT '',
  path_fingerprint      TEXT NOT NULL DEFAULT '',
  server                TEXT NOT NULL DEFAULT '',
  started_unix_nano     INTEGER NOT NULL DEFAULT 0,
  trigger               TEXT NOT NULL DEFAULT '',
  outcome               TEXT NOT NULL DEFAULT '',
  duration_ms           INTEGER NOT NULL DEFAULT 0,
  diag_count            INTEGER NOT NULL DEFAULT 0,
  total_diag_count      INTEGER NOT NULL DEFAULT 0,
  new_diag_count        INTEGER NOT NULL DEFAULT 0,
  appended_bytes        INTEGER NOT NULL DEFAULT 0,
  appended_diag_bytes   INTEGER NOT NULL DEFAULT 0,
  appended_note_bytes   INTEGER NOT NULL DEFAULT 0,
  appended_empty_bytes  INTEGER NOT NULL DEFAULT 0,
  omitted_items         INTEGER NOT NULL DEFAULT 0,
  omitted_by_chars      INTEGER NOT NULL DEFAULT 0,
  attempted_members     INTEGER NOT NULL DEFAULT 0,
  cold_probe_classified INTEGER NOT NULL DEFAULT 0,
  cold_fast_fail        INTEGER NOT NULL DEFAULT 0,
  tool_call_id          TEXT NOT NULL DEFAULT '',
  turn_id               TEXT NOT NULL DEFAULT '',
  reason_category       TEXT NOT NULL DEFAULT '',
  diag_fingerprint      TEXT NOT NULL DEFAULT '',
  record_json           BLOB,
  PRIMARY KEY (session_id, path_fingerprint, server, started_unix_nano)
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_lsp_requests_time ON usage_lsp_requests(started_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_lsp_requests_session ON usage_lsp_requests(session_id, started_unix_nano DESC)`,
		// ---- LSP 冷启动首发布延迟 ----
		//
		// 这个指标过去依赖 lsp.server.state，而该类型被 contract.go 声明为
		// ChannelLiveOnly（"不落盘，刷新即丢"）。契约确实被强制执行：实测今天的
		// 事件文件里该类型为 0 条，磁盘上仅存的 282 条全是历史残留。也就是说
		// 基线的 cold_first_publish 早已冻结在一个永不更新的历史样本上，却仍以
		// 确定的口吻展示。
		//
		// 修法不是把它改成落盘（那会让每会话 JSONL 体积随池生命周期增长），
		// 而是让分析库采集：collector 订阅的是**实时总线**，与事件是否落盘无关。
		// 通道仍是 live-only，体积约束不变，但事实进了库。
		`CREATE TABLE IF NOT EXISTS usage_lsp_first_publish (
  session_id         TEXT NOT NULL DEFAULT '',
  server             TEXT NOT NULL DEFAULT '',
  first_publish_ms   INTEGER NOT NULL DEFAULT 0,
  observed_unix_nano INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (session_id, server)
)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_lsp_first_publish_time ON usage_lsp_first_publish(observed_unix_nano DESC)`,
	}
	for _, statement := range statements {
		if _, err := s.db.Exec(statement); err != nil {
			return fmt.Errorf("migrate usage analytics db: %w", err)
		}
	}
	// v4 增量列：旧库（v1/v2/v3）缺 first_token_ms 时补齐（SQLite 无
	// ADD COLUMN IF NOT EXISTS）。只读库不改库：读路径按列存在性退化，
	// 显示"未采集"而不是报错。
	if !s.readOnly {
		if hasFirstToken, err := s.hasColumn("usage_requests", "first_token_ms"); err != nil {
			return err
		} else if !hasFirstToken {
			if _, err := s.db.Exec("ALTER TABLE usage_requests ADD COLUMN first_token_ms INTEGER NOT NULL DEFAULT 0"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// 增量列：usage_requests.uncached_input_tokens（未命中缓存的输入 token，
	// 由解析端按协议口径归一化后下发；旧记录缺列/缺值时前端按可用字段降级推导）。
	// 旧库缺列时补齐；只读库不改库，读路径按列存在性退化（见 cachesource.go）。
	if !s.readOnly {
		if hasUncached, err := s.hasColumn("usage_requests", "uncached_input_tokens"); err != nil {
			return err
		} else if !hasUncached {
			if _, err := s.db.Exec("ALTER TABLE usage_requests ADD COLUMN uncached_input_tokens INTEGER NOT NULL DEFAULT 0"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// 增量列：usage_requests.input_total_tokens（完整输入总量，含缓存读写；
	// 命中率/写入率的分母。不含式口径 Anthropic 下 = prompt+read+creation）。
	// 旧库缺列时补齐；只读库不改库，读路径按列存在性退化（见 cachesource.go）。
	if !s.readOnly {
		if hasInputTotal, err := s.hasColumn("usage_requests", "input_total_tokens"); err != nil {
			return err
		} else if !hasInputTotal {
			if _, err := s.db.Exec("ALTER TABLE usage_requests ADD COLUMN input_total_tokens INTEGER NOT NULL DEFAULT 0"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// 可选索引：旧库可能缺少 error_category 列（v1 部分 schema），先探测再建。
	// v5 增量列：usage_routes.goal（子代理任务目标）。旧库缺列时补齐；只读库不改库，
	// 读路径按列存在性退化（见 query_routes.go 的 goalExpr）。
	if !s.readOnly {
		if hasGoal, err := s.hasColumn("usage_routes", "goal"); err != nil {
			return err
		} else if !hasGoal {
			if _, err := s.db.Exec("ALTER TABLE usage_routes ADD COLUMN goal TEXT NOT NULL DEFAULT ''"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// v6 增量列：usage_routes.task_type / task_subject（路由分类轴与短说明）。
	// 约束风格对齐同表自由文本列 goal（TEXT NOT NULL DEFAULT ''）。旧库缺列时补齐；
	// 只读库不改库，读路径按列存在性退化（见 query_routes.go 的 routeColumnExpr）。
	// 列名是包内常量，不接受外部输入。
	if !s.readOnly {
		for _, column := range []string{"task_type", "task_subject"} {
			exists, err := s.hasColumn("usage_routes", column)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := s.db.Exec("ALTER TABLE usage_routes ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// v7 增量列：usage_subagents.task_type / task_subject（子代理分类轴与短说明）。
	// 约束风格对齐同表自由文本列 role（TEXT NOT NULL DEFAULT ''）。旧库缺列时补齐；
	// 只读库不改库，读路径按列存在性退化（见 query_v2.go 的 columnExpr 用法）。
	// 列名是包内常量，不接受外部输入。
	if !s.readOnly {
		for _, column := range []string{"task_type", "task_subject"} {
			exists, err := s.hasColumn("usage_subagents", column)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := s.db.Exec("ALTER TABLE usage_subagents ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// 错误模式部分索引（Phase 4）只服务 usage_requests(error_category)。
	if hasErrorCategory, err := s.hasColumn("usage_requests", "error_category"); err != nil {
		return err
	} else if hasErrorCategory {
		if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_usage_requests_error_category ON usage_requests(error_category) WHERE error_category <> ''`); err != nil {
			return fmt.Errorf("migrate usage analytics db: %w", err)
		}
	}
	// §3.1 工具错误级联：usage_turns 补"回合内最长连续失败"与"最后一次成功
	// 工具名"两列（老库幂等迁移，与新库 DDL 同源）。
	if !s.readOnly {
		if hasStreak, err := s.hasColumn("usage_turns", "tool_failure_streak"); err != nil {
			return err
		} else if !hasStreak {
			if _, err := s.db.Exec("ALTER TABLE usage_turns ADD COLUMN tool_failure_streak INTEGER NOT NULL DEFAULT 0"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
		if hasLastSuccess, err := s.hasColumn("usage_turns", "last_tool_success"); err != nil {
			return err
		} else if !hasLastSuccess {
			if _, err := s.db.Exec("ALTER TABLE usage_turns ADD COLUMN last_tool_success TEXT NOT NULL DEFAULT ''"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
		// §4.2 子代理任务预算：usage_subagents 补 budget_tokens（老库幂等迁移）。
		if hasBudget, err := s.hasColumn("usage_subagents", "budget_tokens"); err != nil {
			return err
		} else if !hasBudget {
			if _, err := s.db.Exec("ALTER TABLE usage_subagents ADD COLUMN budget_tokens INTEGER NOT NULL DEFAULT 0"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// v8：usage_subagents 主键补 batch_id（subagent_spawn_batch 的合成 id 在同一父会话的
	// 第二个批次会复用，旧主键 (subagent_id, parent_session_id) 会把两次独立运行并成
	// 一行，token 取 MAX、read_only 被后到者覆盖）。新库 DDL 已直接带 batch_id；老库
	// 需要重建表并整行搬移，历史行 batch_id 补空串（无从恢复批次归属，不猜测）。
	// 列存在即视为已迁移（二次打开幂等）；只读库不改库，读路径按列存在性退化
	// （见 query_v2.go 的 columnExpr）。
	if !s.readOnly {
		if hasBatch, err := s.hasColumn("usage_subagents", "batch_id"); err != nil {
			return err
		} else if !hasBatch {
			if err := s.migrateSubagentsBatchID(); err != nil {
				return err
			}
		}
	}
	// v9：父链维度（子代理请求归集）。usage_requests 增 parent/root/subagent 列，
	// usage_sessions 增 parent/subagent 列；历史行 root 回填为 session_id（顶层
	// 口径；历史子会话无父链来源，不猜测）。只读库不改库，读路径按列存在性退化
	// （见 cachesource.go / query.go 的 root 表达式分支）。
	if !s.readOnly {
		if hasParent, err := s.hasColumn("usage_requests", "parent_session_id"); err != nil {
			return err
		} else if !hasParent {
			for _, column := range []string{"parent_session_id", "root_session_id", "subagent_id"} {
				if _, err := s.db.Exec("ALTER TABLE usage_requests ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
					return fmt.Errorf("migrate usage analytics db: %w", err)
				}
			}
			// 历史行回填 root=session_id：让"父会话视图 = 自身"在新口径下仍然成立。
			if _, err := s.db.Exec("UPDATE usage_requests SET root_session_id = session_id WHERE root_session_id = ''"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
		if hasSessionParent, err := s.hasColumn("usage_sessions", "parent_session_id"); err != nil {
			return err
		} else if !hasSessionParent {
			for _, column := range []string{"parent_session_id", "subagent_id"} {
				if _, err := s.db.Exec("ALTER TABLE usage_sessions ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
					return fmt.Errorf("migrate usage analytics db: %w", err)
				}
			}
		}
		// 幂等修复（2026-10-09 实测）：父会话在子代理在途期间替子代理代跑的请求
		// 带 parent_session_id=自身/subagent_id=子会话；早期版本把请求级归因写进了
		// 会话行，导致根会话被列表过滤（s.parent_session_id = ''）漏掉、会话视图的
		// rollup 口径退化为"仅自身"。自指父值按 schema 语义非法（顶层=空），抹平。
		if _, err := s.db.Exec(`UPDATE usage_sessions SET parent_session_id = '', subagent_id = '' WHERE parent_session_id <> '' AND parent_session_id = session_id`); err != nil {
			return fmt.Errorf("migrate usage analytics db: %w", err)
		}
		// 索引刻意不用 partial：查询是参数化等值（root_session_id = ?），SQLite
		// 在 prepare 期无法证明 partial 谓词（<> ''），partial 索引会被规划器忽略
		// （EXPLAIN 实测），root 展开会退化为全表扫描。先 DROP 兼容早期 partial 版本。
		for _, statement := range []string{
			`DROP INDEX IF EXISTS idx_usage_requests_root_started`,
			`CREATE INDEX IF NOT EXISTS idx_usage_requests_root_started ON usage_requests(root_session_id, started_at_unix_nano DESC, llm_request_id DESC)`,
			`DROP INDEX IF EXISTS idx_usage_requests_parent`,
			`DROP INDEX IF EXISTS idx_usage_sessions_parent`,
			`CREATE INDEX IF NOT EXISTS idx_usage_sessions_parent ON usage_sessions(parent_session_id)`,
		} {
			if _, err := s.db.Exec(statement); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// 增量列（§6.1-4 收口 / §6.3）：usage_subagents 补 cancel_source /
	// retry_skipped / partial_output——取消来源分层、未重试原因与"失败但保留部分
	// 产出"必须可查询（此前只在 record_json 里）。老库幂等迁移，与新库 DDL
	// 同源；只读库不改库，读路径按列存在性退化（见 query_v2.go 的 columnExpr）。
	if !s.readOnly {
		for _, column := range []string{"cancel_source", "retry_skipped"} {
			exists, err := s.hasColumn("usage_subagents", column)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := s.db.Exec("ALTER TABLE usage_subagents ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
		if hasPartial, err := s.hasColumn("usage_subagents", "partial_output"); err != nil {
			return err
		} else if !hasPartial {
			if _, err := s.db.Exec("ALTER TABLE usage_subagents ADD COLUMN partial_output INTEGER NOT NULL DEFAULT 0"); err != nil {
				return fmt.Errorf("migrate usage analytics db: %w", err)
			}
		}
	}
	// 版本门控迁移：v1/v2 基础表 → v2 版本号 → v3 预聚合列（§6.1）。
	// 各步骤幂等；v3 迁移失败回滚后库保持 v2 可读。
	version, err := s.schemaVersion()
	if err != nil {
		return err
	}
	if version < 2 {
		if _, err := s.db.Exec("PRAGMA user_version = 2"); err != nil {
			return fmt.Errorf("migrate usage analytics db: %w", err)
		}
	}
	if err := s.migrateStatsV3(); err != nil {
		return err
	}
	return s.migrateCacheRatioV5()
}

// migrateSubagentsBatchID 把 v7 形态的 usage_subagents 重建为 v8 形态：主键
// (subagent_id, parent_session_id, batch_id)，历史行整行搬移、batch_id 补空串。
// 重建在单事务内完成（失败回滚，库保持 v7 可读）；调用方以 batch_id 列存在性
// 做幂等门控，不会重复进入。表名/列名是包内常量，不接受外部输入。
func (s *Store) migrateSubagentsBatchID() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("migrate usage analytics db: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS usage_subagents_v8`,
		`CREATE TABLE usage_subagents_v8 (
  subagent_id             TEXT NOT NULL DEFAULT '',
  parent_session_id       TEXT NOT NULL DEFAULT '',
  batch_id                TEXT NOT NULL DEFAULT '',
  child_session_id        TEXT NOT NULL DEFAULT '',
  role                    TEXT NOT NULL DEFAULT '',
  task_type               TEXT NOT NULL DEFAULT '',
  task_subject            TEXT NOT NULL DEFAULT '',
  read_only               INTEGER NOT NULL DEFAULT 0,
  success                 INTEGER,
  completion_reason       TEXT NOT NULL DEFAULT '',
  failure_category        TEXT NOT NULL DEFAULT '',
  error_code              TEXT NOT NULL DEFAULT '',
  attempt                 INTEGER NOT NULL DEFAULT 1,
  max_attempts            INTEGER NOT NULL DEFAULT 1,
  retry_reason            TEXT NOT NULL DEFAULT '',
  id_synthesized          INTEGER NOT NULL DEFAULT 0,
  duration_ms             INTEGER NOT NULL DEFAULT 0,
  started_at_unix_nano    INTEGER NOT NULL DEFAULT 0,
  completed_at_unix_nano  INTEGER NOT NULL DEFAULT 0,
  usage_total_tokens      INTEGER NOT NULL DEFAULT 0,
  budget_tokens           INTEGER NOT NULL DEFAULT 0,
  source                  TEXT NOT NULL DEFAULT '',
  conflict_count          INTEGER NOT NULL DEFAULT 0,
  record_json             BLOB,
  PRIMARY KEY (subagent_id, parent_session_id, batch_id)
)`,
		`INSERT INTO usage_subagents_v8 (
  subagent_id, parent_session_id, batch_id, child_session_id, role, task_type, task_subject, read_only,
  success, completion_reason, failure_category, error_code, attempt, max_attempts, retry_reason,
  id_synthesized, duration_ms, started_at_unix_nano, completed_at_unix_nano, usage_total_tokens,
  budget_tokens, source, conflict_count, record_json
) SELECT
  subagent_id, parent_session_id, '', child_session_id, role, task_type, task_subject, read_only,
  success, completion_reason, failure_category, error_code, attempt, max_attempts, retry_reason,
  id_synthesized, duration_ms, started_at_unix_nano, completed_at_unix_nano, usage_total_tokens,
  budget_tokens, source, conflict_count, record_json
FROM usage_subagents`,
		`DROP TABLE usage_subagents`,
		`ALTER TABLE usage_subagents_v8 RENAME TO usage_subagents`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_session ON usage_subagents(parent_session_id, completed_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_fail ON usage_subagents(success, failure_category)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_completed ON usage_subagents(completed_at_unix_nano DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_subagents_started ON usage_subagents(started_at_unix_nano DESC)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("migrate usage analytics db: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate usage analytics db: %w", err)
	}
	return nil
}

// readDB 返回查询用连接池：可写 Store 优先使用独立只读池；只读 Store 或
// 只读池打开失败时回退唯一连接。
func (s *Store) readDB() *sql.DB {
	if s == nil {
		return nil
	}
	if s.reader != nil {
		return s.reader
	}
	return s.db
}

// query 在只读降级时返回 (nil, false)：调用方给出空结果。
func (s *Store) query(query string, args ...interface{}) (*sql.Rows, bool, error) {
	if s == nil || s.db == nil || s.empty {
		return nil, false, nil
	}
	rows, err := s.readDB().Query(query, args...)
	if err != nil {
		if isMissingTableError(err) {
			return nil, false, nil
		}
		return nil, true, err
	}
	return rows, true, nil
}

// execContext 在只读降级时静默跳过。
func (s *Store) exec(query string, args ...interface{}) (bool, error) {
	if s == nil || s.db == nil || s.empty || s.readOnly {
		return false, nil
	}
	if _, err := s.db.Exec(query, args...); err != nil {
		return true, err
	}
	return true, nil
}

// execWithLockRetry 写一条语句，瞬时锁冲突时重试一次。
//
// 多进程共享同一分析库是常态：事件写入是短事务，重试一次即可覆盖绝大多数
// 竞争窗口；仍失败时把错误交回调用方（collector 会留下诊断而不是静默丢行）。
func (s *Store) execWithLockRetry(query string, args ...interface{}) error {
	_, err := s.exec(query, args...)
	if err == nil || !isLockedError(err) {
		return err
	}
	time.Sleep(writeLockRetryWait)
	if _, retryErr := s.exec(query, args...); retryErr != nil {
		return retryErr
	}
	return nil
}

func isMissingTableError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "no such table") || strings.Contains(message, "does not exist")
}
