package artifact

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// StoreConfig 控制 artifact store 的持久化方式。
type StoreConfig struct {
	Path string
	DSN  string
}

// Record 表示一条窗口外归档的工具输出。
type Record struct {
	ID         string
	SessionID  string
	ToolName   string
	ToolCallID string
	Summary    string
	Content    string
	Metadata   map[string]interface{}
	CreatedAt  time.Time
}

// SearchResult 表示一次召回命中。
type SearchResult struct {
	ID         string
	SessionID  string
	ToolName   string
	ToolCallID string
	Summary    string
	Preview    string
	Metadata   map[string]interface{}
	SourceRefs []string
	CreatedAt  time.Time
}

// MemoryEntry 表示一条持久化 ledger 记录。
type MemoryEntry struct {
	ID         string
	SessionID  string
	TaskID     string
	Kind       string
	Priority   int
	Content    map[string]interface{}
	SourceRefs []string
	SourceHash string
	CreatedAt  time.Time
}

// Checkpoint 表示一次 compaction/checkpoint 快照。
type Checkpoint struct {
	ID           string
	SessionID    string
	TaskID       string
	Reason       string
	HistoryHash  string
	MessageCount int
	Ledger       []MemoryEntry
	Metadata     map[string]interface{}
	CreatedAt    time.Time
}

// Store 负责将原始输出落到 SQLite，并在可能时启用 FTS5。
// Path-backed construction is cheap: the durable database is opened on first use
// so chat bootstrap/warmup can prepare an artifact store without creating
// artifacts.sqlite early.
type Store struct {
	cfg  StoreConfig
	dsn  string
	path string

	openOnce sync.Once
	openMu   sync.RWMutex
	openErr  error
	closed   bool
	db       *sql.DB
	index    artifactIndex
}

// NewStore 创建一个 artifact store。
// Path-backed stores open lazily on the first real operation.
func NewStore(cfg *StoreConfig) (*Store, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	cfgCopy := *cfg
	dsn, path, err := resolveLazyDSN(&cfgCopy)
	if err != nil {
		return nil, err
	}
	store := &Store{
		cfg:  cfgCopy,
		dsn:  dsn,
		path: path,
	}
	// In-memory stores stay eager so tests can inspect the connection immediately.
	if path == "" || isArtifactSQLiteMemoryDSN(dsn) {
		if err := store.ensure(); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Opened reports whether the durable backend has been opened.
func (s *Store) Opened() bool {
	if s == nil {
		return false
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.db != nil
}

// Path returns the configured on-disk path when one is used.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.path)
}

// CompactionDestination binds pending deliveries to the configured store,
// without putting a database path or DSN in the session DB.
func (s *Store) CompactionDestination() string {
	if s == nil || isArtifactSQLiteMemoryDSN(s.dsn) {
		return ""
	}
	path, err := filepath.Abs(strings.TrimPrefix(s.dsn, "file:"))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(path)))
}

func (s *Store) ensure() error {
	if s == nil {
		return fmt.Errorf("artifact store is not initialized")
	}
	s.openMu.RLock()
	if s.closed {
		s.openMu.RUnlock()
		return fmt.Errorf("artifact store is closed")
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
			s.openErr = fmt.Errorf("artifact store is closed")
			return
		}
		if s.db != nil || s.openErr != nil {
			return
		}
		if err := ensureArtifactStoreDirectory(s.path); err != nil {
			s.openErr = err
			return
		}
		var db *sql.DB
		var err error
		if isArtifactSQLiteMemoryDSN(s.dsn) {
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
			s.openErr = fmt.Errorf("open artifact db: %w", err)
			return
		}
		bootstrap := &Store{
			db:   db,
			dsn:  s.dsn,
			path: s.path,
		}
		if err := bootstrap.init(context.Background()); err != nil {
			_ = db.Close()
			s.openErr = err
			return
		}
		s.db = db
		s.index = bootstrap.index
	})

	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.openErr
}

func (s *Store) durableFileExists() bool {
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
// absent file as an empty result set without creating artifacts.sqlite.
func (s *Store) ensureForRead() (skipEmpty bool, err error) {
	if s == nil {
		return false, fmt.Errorf("artifact store is not initialized")
	}
	if s.Opened() || s.durableFileExists() {
		return false, s.ensure()
	}
	if strings.TrimSpace(s.path) == "" {
		return false, s.ensure()
	}
	return true, nil
}

// Close 关闭底层数据库。
func (s *Store) Close() error {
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

// Put 存储一条原始输出并返回 artifact id。
func (s *Store) Put(ctx context.Context, record Record) (string, error) {
	if s == nil {
		return "", fmt.Errorf("artifact store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return "", err
	}

	if record.ID == "" {
		record.ID = "art_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now().UTC()
	}

	metadataJSON := "{}"
	if len(record.Metadata) > 0 {
		payload, err := json.Marshal(record.Metadata)
		if err != nil {
			return "", fmt.Errorf("marshal artifact metadata: %w", err)
		}
		metadataJSON = string(payload)
	}

	// v6 triggers run in the INSERT's transaction. A v5 database still
	// needs two statements; commit them together or neither.
	exec := s.db.ExecContext
	var tx *sql.Tx
	if s.index == indexLegacy {
		var err error
		tx, err = s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
		if err != nil {
			return "", fmt.Errorf("begin artifact insert: %w", err)
		}
		defer tx.Rollback()
		exec = tx.ExecContext
	}
	_, err := exec(ctx, `
		INSERT INTO artifacts (
			id, session_id, tool_name, tool_call_id, summary, content, metadata_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`,
		record.ID,
		record.SessionID,
		record.ToolName,
		record.ToolCallID,
		record.Summary,
		record.Content,
		metadataJSON,
		record.CreatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return "", fmt.Errorf("insert artifact: %w", err)
	}

	if tx != nil {
		_, err = exec(ctx, `
			INSERT INTO artifacts_fts (id, session_id, tool_name, content)
			VALUES (?, ?, ?, ?)
		`, record.ID, record.SessionID, record.ToolName, record.Content)
		if err != nil {
			return "", fmt.Errorf("index artifact: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return "", fmt.Errorf("commit artifact insert: %w", err)
		}
	}

	return record.ID, nil
}

// Get 读取一条 artifact。
func (s *Store) Get(ctx context.Context, id string) (*Record, error) {
	if s == nil {
		return nil, fmt.Errorf("artifact store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, tool_name, tool_call_id, summary, content, metadata_json, created_at
		FROM artifacts
		WHERE id = ?
	`, id)

	var (
		record       Record
		metadataJSON string
		createdAtRaw string
	)
	if err := row.Scan(
		&record.ID,
		&record.SessionID,
		&record.ToolName,
		&record.ToolCallID,
		&record.Summary,
		&record.Content,
		&metadataJSON,
		&createdAtRaw,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("load artifact: %w", err)
	}

	if metadataJSON != "" {
		record.Metadata = map[string]interface{}{}
		_ = json.Unmarshal([]byte(metadataJSON), &record.Metadata)
	}
	if createdAtRaw != "" {
		record.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
	}

	return &record, nil
}

// ReadScope constrains which artifact owners a caller may dereference.
//
// The zero value denies every owner: callers that intentionally bypass
// ownership checks (host/TUI/diagnostic paths) must say so explicitly with
// Unrestricted. Tool execution must never rely on an implicit bypass.
type ReadScope struct {
	// Unrestricted disables the ownership check.
	Unrestricted bool
	// SessionIDs is the allowed owner set. nil or empty denies every owner.
	SessionIDs map[string]bool
}

var (
	// ErrArtifactReadOutOfScope reports a record owned by a session outside
	// the caller's lineage.
	ErrArtifactReadOutOfScope = errors.New("artifact read out of scope")
	// ErrArtifactReadUnscoped reports a legacy record with no session owner.
	// Restricted reads fail closed instead of treating an empty owner as a
	// wildcard.
	ErrArtifactReadUnscoped = errors.New("artifact has no owning session")
)

// GetOwned reads an artifact and enforces the caller's read scope.
//
// Get remains the unrestricted accessor for host/diagnostic paths. Tool
// execution uses GetOwned so a pointer can only be dereferenced by the session
// (or lineage) that produced it.
func (s *Store) GetOwned(ctx context.Context, id string, scope ReadScope) (*Record, error) {
	if s == nil {
		return nil, fmt.Errorf("artifact store is not initialized")
	}
	if scope.Unrestricted {
		return s.Get(ctx, id)
	}
	// Check ownership before loading the content blob. A rejected cross-session
	// read must not pay the IO cost of a full artifact, and a legacy record with
	// no owner must fail closed without returning its body to the caller.
	owner, found, err := s.ownerSessionID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return nil, fmt.Errorf("%w: artifact %s", ErrArtifactReadUnscoped, id)
	}
	if !scope.SessionIDs[owner] {
		return nil, fmt.Errorf("%w: artifact %s belongs to session %s", ErrArtifactReadOutOfScope, id, owner)
	}
	return s.Get(ctx, id)
}

// ownerSessionID performs the scope preflight with a narrow projection. It
// deliberately does not load summary/content/metadata; those are only needed
// after the caller proves membership in the allowed session set.
func (s *Store) ownerSessionID(ctx context.Context, id string) (string, bool, error) {
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return "", false, err
	}
	if skipEmpty {
		return "", false, nil
	}
	row := s.db.QueryRowContext(ctx, `SELECT session_id FROM artifacts WHERE id = ?`, id)
	var owner string
	if err := row.Scan(&owner); err != nil {
		if err == sql.ErrNoRows {
			return "", false, nil
		}
		return "", false, fmt.Errorf("load artifact owner: %w", err)
	}
	return owner, true, nil
}

// Search 在当前 session 内执行召回搜索。
func (s *Store) Search(ctx context.Context, sessionID, query string, limit int) ([]SearchResult, error) {
	if s == nil {
		return nil, fmt.Errorf("artifact store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}

	indexed := s.index != indexNone && strings.TrimSpace(query) != ""
	searchWithFallback := func(useFTS bool) (*sql.Rows, error) {
		if useFTS && indexed {
			join := "a.docid = f.rowid"
			if s.index == indexLegacy {
				join = "a.id = f.id AND a.session_id = f.session_id"
			}
			return s.db.QueryContext(ctx, `
				SELECT a.id, a.session_id, a.tool_name, a.tool_call_id, a.summary, a.content, a.metadata_json, a.created_at
				FROM artifacts_fts f
				JOIN artifacts a ON `+join+`
				WHERE a.session_id = ? AND artifacts_fts MATCH ?
				ORDER BY a.created_at DESC
				LIMIT ?
			`, sessionID, query, limit)
		}

		needle := "%" + query + "%"
		return s.db.QueryContext(ctx, `
			SELECT id, session_id, tool_name, tool_call_id, summary, content, metadata_json, created_at
			FROM artifacts
			WHERE session_id = ?
			  AND (content LIKE ? OR summary LIKE ? OR tool_name LIKE ?)
			ORDER BY created_at DESC
			LIMIT ?
		`, sessionID, needle, needle, needle, limit)
	}

	rows, err := searchWithFallback(true)
	if err != nil {
		rows, err = searchWithFallback(false)
	}
	if err != nil {
		return nil, fmt.Errorf("search artifacts: %w", err)
	}
	results, err := scanSearchResults(rows, limit)
	if err != nil && indexed {
		rows, fallbackErr := searchWithFallback(false)
		if fallbackErr != nil {
			return nil, fmt.Errorf("search artifacts fallback: %w", fallbackErr)
		}
		return scanSearchResults(rows, limit)
	}
	if err != nil {
		return nil, err
	}
	if len(results) > 0 || !indexed {
		return results, nil
	}

	rows, err = searchWithFallback(false)
	if err != nil {
		return nil, fmt.Errorf("search artifacts fallback: %w", err)
	}
	return scanSearchResults(rows, limit)
}

// InsertMemoryEntry 持久化一条 ledger，并基于 source hash 去重。
func (s *Store) InsertMemoryEntry(ctx context.Context, entry MemoryEntry) (string, error) {
	if s == nil {
		return "", fmt.Errorf("artifact store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return "", err
	}
	if strings.TrimSpace(entry.SessionID) == "" {
		return "", fmt.Errorf("session id is required")
	}
	if strings.TrimSpace(entry.Kind) == "" {
		return "", fmt.Errorf("memory entry kind is required")
	}
	if entry.Content == nil {
		entry.Content = map[string]interface{}{}
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	if entry.ID == "" {
		entry.ID = "mem_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if entry.SourceHash == "" {
		entry.SourceHash = hashMemoryEntry(entry)
	}

	contentJSON, err := json.Marshal(entry.Content)
	if err != nil {
		return "", fmt.Errorf("marshal memory content: %w", err)
	}
	sourceRefsJSON, err := json.Marshal(entry.SourceRefs)
	if err != nil {
		return "", fmt.Errorf("marshal memory source refs: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO memory_entries (
			id, session_id, task_id, kind, priority, content_json, source_refs_json, source_hash, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, kind, source_hash) DO NOTHING
	`,
		entry.ID,
		entry.SessionID,
		entry.TaskID,
		entry.Kind,
		entry.Priority,
		string(contentJSON),
		string(sourceRefsJSON),
		entry.SourceHash,
		entry.CreatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return "", fmt.Errorf("insert memory entry: %w", err)
	}

	return entry.ID, nil
}

// LoadMemoryEntries 读取 ledger 项。
func (s *Store) LoadMemoryEntries(ctx context.Context, sessionID string, kinds []string, limit int) ([]MemoryEntry, error) {
	return s.queryMemoryEntries(ctx, sessionID, kinds, nil, limit, "priority DESC, created_at DESC")
}

// LoadMemoryEntriesRecent 按时间倒序读取 ledger 项。
//
// LoadMemoryEntries 以 priority 为主排序键：长期会话里低优先级但最新的记录（例如
// 最近一次工具执行结果）会在窗口截断时被高优先级旧记录挤出，读取方拿到的是"历史上
// 最重要的"而不是"当前最新的"状态。事实账本必须反映世界现状，所以它改用本方法。
func (s *Store) LoadMemoryEntriesRecent(ctx context.Context, sessionID string, kinds []string, limit int) ([]MemoryEntry, error) {
	return s.queryMemoryEntries(ctx, sessionID, kinds, nil, limit, "created_at DESC")
}

// LoadMemoryEntriesByContentKind 把 content_json 里的语义 kind 下推到 SQL 后按时间倒序读取。
//
// memory_entries.kind 存的是条目类型（例如 structured_fact），而语义 kind 藏在
// content_json 的 $.kind。只按行数开窗时，长期会话里稀疏的声明式事实会被大量早已
// 不再使用的过程产物行挤出窗口（实测：某会话最新一条声明式事实排在第 387 行）。
// 过滤下推之后 LIMIT 统计的是"匹配行数"，稀疏事实不再依赖它新旧。
func (s *Store) LoadMemoryEntriesByContentKind(ctx context.Context, sessionID, entryKind string, contentKinds []string, limit int) ([]MemoryEntry, error) {
	if len(contentKinds) == 0 {
		return s.LoadMemoryEntriesRecent(ctx, sessionID, []string{entryKind}, limit)
	}
	return s.queryMemoryEntries(ctx, sessionID, []string{entryKind}, contentKinds, limit, "created_at DESC")
}

// memoryEntryPlaceholders builds one or more "?" bind markers. Values are always
// bound as parameters, never interpolated into the statement.
func memoryEntryPlaceholders(count int) string {
	if count <= 0 {
		return "?"
	}
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

func (s *Store) queryMemoryEntries(ctx context.Context, sessionID string, kinds []string, contentKinds []string, limit int, orderBy string) ([]MemoryEntry, error) {
	// orderBy is interpolated into SQL, so only the two known literals may pass.
	switch orderBy {
	case "priority DESC, created_at DESC", "created_at DESC":
	default:
		return nil, fmt.Errorf("unsupported memory order %q", orderBy)
	}
	if s == nil {
		return nil, fmt.Errorf("artifact store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	if limit <= 0 {
		limit = 12
	}

	where := "WHERE session_id = ?"
	args := make([]interface{}, 0, len(kinds)+len(contentKinds)+2)
	args = append(args, sessionID)
	if len(kinds) > 0 {
		where += " AND kind IN (" + memoryEntryPlaceholders(len(kinds)) + ")"
		for _, kind := range kinds {
			args = append(args, kind)
		}
	}
	if len(contentKinds) > 0 {
		where += " AND coalesce(json_extract(content_json, '$.kind'), '') IN (" + memoryEntryPlaceholders(len(contentKinds)) + ")"
		for _, contentKind := range contentKinds {
			args = append(args, strings.ToLower(strings.TrimSpace(contentKind)))
		}
	}
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, task_id, kind, priority, content_json, source_refs_json, source_hash, created_at
		FROM memory_entries
		`+where+`
		ORDER BY `+orderBy+`
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("load memory entries: %w", err)
	}
	defer rows.Close()

	entries := make([]MemoryEntry, 0, limit)
	for rows.Next() {
		var (
			entry          MemoryEntry
			contentJSON    string
			sourceRefsJSON string
			createdAtRaw   string
		)
		if err := rows.Scan(
			&entry.ID,
			&entry.SessionID,
			&entry.TaskID,
			&entry.Kind,
			&entry.Priority,
			&contentJSON,
			&sourceRefsJSON,
			&entry.SourceHash,
			&createdAtRaw,
		); err != nil {
			return nil, fmt.Errorf("scan memory entry: %w", err)
		}
		entry.Content = map[string]interface{}{}
		_ = json.Unmarshal([]byte(contentJSON), &entry.Content)
		_ = json.Unmarshal([]byte(sourceRefsJSON), &entry.SourceRefs)
		entry.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
		entries = append(entries, entry)
	}

	return entries, rows.Err()
}

// SaveCheckpoint 持久化一次 checkpoint 快照。
func (s *Store) SaveCheckpoint(ctx context.Context, checkpoint Checkpoint) (string, error) {
	if s == nil {
		return "", fmt.Errorf("artifact store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return "", err
	}
	if checkpoint.SessionID == "" {
		return "", fmt.Errorf("session id is required")
	}
	if checkpoint.CreatedAt.IsZero() {
		checkpoint.CreatedAt = time.Now().UTC()
	}
	if checkpoint.ID == "" {
		checkpoint.ID = "chk_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if checkpoint.Metadata == nil {
		checkpoint.Metadata = map[string]interface{}{}
	}

	ledgerJSON, err := json.Marshal(checkpoint.Ledger)
	if err != nil {
		return "", fmt.Errorf("marshal checkpoint ledger: %w", err)
	}
	metadataJSON, err := json.Marshal(checkpoint.Metadata)
	if err != nil {
		return "", fmt.Errorf("marshal checkpoint metadata: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO checkpoints (
			id, session_id, task_id, reason, history_hash, message_count, ledger_json, metadata_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, checkpoint.ID, checkpoint.SessionID, checkpoint.TaskID, checkpoint.Reason, checkpoint.HistoryHash, checkpoint.MessageCount, string(ledgerJSON), string(metadataJSON), checkpoint.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return "", fmt.Errorf("save checkpoint: %w", err)
	}

	return checkpoint.ID, nil
}

// SaveCheckpointOnce accepts an interrupted delivery only if the same
// checkpoint is already present. Never overwrite a conflicting ID.
func (s *Store) SaveCheckpointOnce(ctx context.Context, checkpoint Checkpoint) error {
	if checkpoint.ID == "" {
		return errors.New("missing compaction checkpoint id")
	}
	_, err := s.SaveCheckpoint(ctx, checkpoint)
	if err == nil || s == nil || s.db == nil {
		return err
	}
	ledger, ledgerErr := json.Marshal(checkpoint.Ledger)
	metadata, metadataErr := json.Marshal(checkpoint.Metadata)
	if ledgerErr != nil || metadataErr != nil {
		return err
	}
	var exists int
	if matchErr := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM checkpoints WHERE id = ? AND session_id = ? AND task_id = ?
		  AND reason = ? AND history_hash = ? AND message_count = ?
		  AND ledger_json = ? AND metadata_json = ?`,
		checkpoint.ID, checkpoint.SessionID, checkpoint.TaskID, checkpoint.Reason,
		checkpoint.HistoryHash, checkpoint.MessageCount, string(ledger), string(metadata)).Scan(&exists); matchErr != nil {
		return err
	}
	return nil
}

// UpdateCheckpoint updates an existing checkpoint record.
func (s *Store) UpdateCheckpoint(ctx context.Context, checkpoint Checkpoint) error {
	if s == nil {
		return fmt.Errorf("artifact store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if strings.TrimSpace(checkpoint.ID) == "" {
		return fmt.Errorf("checkpoint id is required")
	}
	if strings.TrimSpace(checkpoint.SessionID) == "" {
		return fmt.Errorf("session id is required")
	}
	if checkpoint.CreatedAt.IsZero() {
		checkpoint.CreatedAt = time.Now().UTC()
	}
	if checkpoint.Metadata == nil {
		checkpoint.Metadata = map[string]interface{}{}
	}

	ledgerJSON, err := json.Marshal(checkpoint.Ledger)
	if err != nil {
		return fmt.Errorf("marshal checkpoint ledger: %w", err)
	}
	metadataJSON, err := json.Marshal(checkpoint.Metadata)
	if err != nil {
		return fmt.Errorf("marshal checkpoint metadata: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		UPDATE checkpoints
		SET session_id = ?, task_id = ?, reason = ?, history_hash = ?, message_count = ?, ledger_json = ?, metadata_json = ?, created_at = ?
		WHERE id = ?
	`, checkpoint.SessionID, checkpoint.TaskID, checkpoint.Reason, checkpoint.HistoryHash, checkpoint.MessageCount, string(ledgerJSON), string(metadataJSON), checkpoint.CreatedAt.Format(time.RFC3339Nano), checkpoint.ID)
	if err != nil {
		return fmt.Errorf("update checkpoint: %w", err)
	}
	return nil
}

// LatestCheckpoint 返回 session 最近的 checkpoint。
func (s *Store) LatestCheckpoint(ctx context.Context, sessionID string) (*Checkpoint, error) {
	if s == nil {
		return nil, fmt.Errorf("artifact store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, task_id, reason, history_hash, message_count, ledger_json, metadata_json, created_at
		FROM checkpoints
		WHERE session_id = ?
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1
	`, sessionID)

	var (
		checkpoint   Checkpoint
		ledgerJSON   string
		metadataJSON string
		createdAtRaw string
	)
	if err := row.Scan(
		&checkpoint.ID,
		&checkpoint.SessionID,
		&checkpoint.TaskID,
		&checkpoint.Reason,
		&checkpoint.HistoryHash,
		&checkpoint.MessageCount,
		&ledgerJSON,
		&metadataJSON,
		&createdAtRaw,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("load latest checkpoint: %w", err)
	}

	_ = json.Unmarshal([]byte(ledgerJSON), &checkpoint.Ledger)
	checkpoint.Metadata = map[string]interface{}{}
	_ = json.Unmarshal([]byte(metadataJSON), &checkpoint.Metadata)
	checkpoint.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
	return &checkpoint, nil
}

// GetCheckpoint returns a checkpoint by id.
func (s *Store) GetCheckpoint(ctx context.Context, id string) (*Checkpoint, error) {
	if s == nil {
		return nil, fmt.Errorf("artifact store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, task_id, reason, history_hash, message_count, ledger_json, metadata_json, created_at
		FROM checkpoints
		WHERE id = ?
	`, id)

	var (
		checkpoint   Checkpoint
		ledgerJSON   string
		metadataJSON string
		createdAtRaw string
	)
	if err := row.Scan(
		&checkpoint.ID,
		&checkpoint.SessionID,
		&checkpoint.TaskID,
		&checkpoint.Reason,
		&checkpoint.HistoryHash,
		&checkpoint.MessageCount,
		&ledgerJSON,
		&metadataJSON,
		&createdAtRaw,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("load checkpoint: %w", err)
	}

	_ = json.Unmarshal([]byte(ledgerJSON), &checkpoint.Ledger)
	checkpoint.Metadata = map[string]interface{}{}
	_ = json.Unmarshal([]byte(metadataJSON), &checkpoint.Metadata)
	checkpoint.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
	return &checkpoint, nil
}

// ListCheckpoints returns checkpoints for a session ordered by recency.
func (s *Store) ListCheckpoints(ctx context.Context, sessionID string, limit, offset int) ([]Checkpoint, error) {
	if s == nil {
		return nil, fmt.Errorf("artifact store is not initialized")
	}
	skipEmpty, err := s.ensureForRead()
	if err != nil {
		return nil, err
	}
	if skipEmpty {
		return nil, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}

	query := `
		SELECT id, session_id, task_id, reason, history_hash, message_count, ledger_json, metadata_json, created_at
		FROM checkpoints
		WHERE session_id = ?
		ORDER BY created_at DESC, rowid DESC
	`
	args := []interface{}{sessionID}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
		if offset > 0 {
			query += " OFFSET ?"
			args = append(args, offset)
		}
	} else if offset > 0 {
		query += " LIMIT -1 OFFSET ?"
		args = append(args, offset)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list checkpoints: %w", err)
	}
	defer rows.Close()

	results := make([]Checkpoint, 0)
	for rows.Next() {
		var (
			checkpoint   Checkpoint
			ledgerJSON   string
			metadataJSON string
			createdAtRaw string
		)
		if err := rows.Scan(
			&checkpoint.ID,
			&checkpoint.SessionID,
			&checkpoint.TaskID,
			&checkpoint.Reason,
			&checkpoint.HistoryHash,
			&checkpoint.MessageCount,
			&ledgerJSON,
			&metadataJSON,
			&createdAtRaw,
		); err != nil {
			return nil, fmt.Errorf("scan checkpoint: %w", err)
		}
		if ledgerJSON != "" {
			_ = json.Unmarshal([]byte(ledgerJSON), &checkpoint.Ledger)
		}
		checkpoint.Metadata = map[string]interface{}{}
		if metadataJSON != "" {
			_ = json.Unmarshal([]byte(metadataJSON), &checkpoint.Metadata)
		}
		if createdAtRaw != "" {
			checkpoint.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
		}
		results = append(results, checkpoint)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) init(ctx context.Context) error {
	// Optional fail-closed integrity gate.  This must run before migrations:
	// schema writes cannot repair a malformed B-tree and may make forensic
	// recovery harder.  The gate is shared with the runtime store and remains
	// opt-in because quick_check scans the complete database.
	if s != nil && !sqliteutil.IsMemoryDSN(s.dsn) && sqliteutil.HealthProbeEnabled() {
		probeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		result, err := sqliteutil.QuickCheck(probeCtx, s.db)
		if err != nil {
			return fmt.Errorf(
				"artifact store health probe: quick_check 未能完成（库可能损坏；设置 %s 可跳过探测）：%w",
				sqliteutil.HealthProbeEnv, err)
		}
		if !strings.EqualFold(strings.TrimSpace(result), "ok") {
			return fmt.Errorf(
				"artifact store health probe: quick_check 未通过（库已损坏；修复前禁止写入，设置 %s 可跳过探测）：%s",
				sqliteutil.HealthProbeEnv, clampArtifactHealthDetail(result))
		}
	}

	// Keep file-backed artifact stores on the same conservative SQLite baseline
	// as the runtime store.  The shared opener selects WAL on the main build
	// (and rollback journaling for win7compat) and bounds WAL growth where it
	// applies; these connection-local settings complete the baseline.
	if s != nil && !sqliteutil.IsMemoryDSN(s.dsn) {
		for _, statement := range []string{
			"PRAGMA synchronous=NORMAL",
			"PRAGMA temp_store=FILE",
			"PRAGMA mmap_size=0",
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("configure artifact sqlite: %w", err)
			}
		}
	}

	migrations := []migrate.Migration{
		{
			Version: 1,
			Name:    "artifacts",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS artifacts (
					id TEXT PRIMARY KEY,
					session_id TEXT NOT NULL,
					tool_name TEXT NOT NULL,
					tool_call_id TEXT,
					summary TEXT,
					content TEXT NOT NULL,
					metadata_json TEXT NOT NULL DEFAULT '{}',
					created_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_artifacts_session_created
				ON artifacts(session_id, created_at DESC);
			`,
		},
		{
			Version: 2,
			Name:    "memory_entries",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS memory_entries (
					id TEXT PRIMARY KEY,
					session_id TEXT NOT NULL,
					task_id TEXT,
					kind TEXT NOT NULL,
					priority INTEGER NOT NULL DEFAULT 0,
					content_json TEXT NOT NULL,
					source_refs_json TEXT NOT NULL DEFAULT '[]',
					source_hash TEXT NOT NULL,
					created_at TEXT NOT NULL
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_entries_session_kind_hash
				ON memory_entries(session_id, kind, source_hash);
				CREATE INDEX IF NOT EXISTS idx_memory_entries_session_priority
				ON memory_entries(session_id, priority DESC, created_at DESC);
			`,
		},
		{
			Version: 3,
			Name:    "checkpoints",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS checkpoints (
					id TEXT PRIMARY KEY,
					session_id TEXT NOT NULL,
					task_id TEXT,
					reason TEXT,
					history_hash TEXT NOT NULL,
					message_count INTEGER NOT NULL DEFAULT 0,
					ledger_json TEXT NOT NULL,
					metadata_json TEXT NOT NULL DEFAULT '{}',
					created_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_checkpoints_session_created
				ON checkpoints(session_id, created_at DESC);
			`,
		},
		{
			Version: 4,
			Name:    "checkpoint_files",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS checkpoint_files (
					id TEXT PRIMARY KEY,
					checkpoint_id TEXT NOT NULL,
					path TEXT NOT NULL,
					op TEXT NOT NULL,
					before_blob_id TEXT,
					after_blob_id TEXT,
					before_hash TEXT,
					after_hash TEXT,
					diff_text BLOB
				);
				CREATE INDEX IF NOT EXISTS idx_checkpoint_files_checkpoint
				ON checkpoint_files(checkpoint_id);
			`,
		},
		{
			Version: 5,
			Name:    "blobs",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS blobs (
					id TEXT PRIMARY KEY,
					sha256 TEXT NOT NULL UNIQUE,
					encoding TEXT NOT NULL,
					data BLOB NOT NULL
				);
			`,
		},
	}
	return s.initArtifactSchema(ctx, migrations)
}

// clampArtifactHealthDetail keeps a damaged database from producing an
// unbounded startup error.  The full output remains available through the
// offline diagnostic command.
func clampArtifactHealthDetail(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "unknown"
	}
	const (
		maxLines = 3
		maxRunes = 400
	)
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], fmt.Sprintf("…（共 %d 行，已截断）", len(lines)))
	}
	result := strings.Join(lines, "\n")
	if runes := []rune(result); len(runes) > maxRunes {
		result = string(runes[:maxRunes]) + "…（已截断）"
	}
	return result
}

func resolveLazyDSN(cfg *StoreConfig) (string, string, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	if path := strings.TrimSpace(cfg.Path); path != "" {
		return path, path, nil
	}
	if dsn := strings.TrimSpace(cfg.DSN); dsn != "" {
		return dsn, "", nil
	}
	return fmt.Sprintf("file:runtime-artifacts-%s?mode=memory&cache=shared", uuid.NewString()), "", nil
}

func ensureArtifactStoreDirectory(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if dir == "." || dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create artifact directory: %w", err)
	}
	return nil
}

// resolveDSN keeps the historical helper for callers/tests that only need a DSN.
// Directory creation is deferred until ensure() for path-backed stores.
func resolveDSN(cfg *StoreConfig) (string, error) {
	dsn, _, err := resolveLazyDSN(cfg)
	return dsn, err
}

func isArtifactSQLiteMemoryDSN(dsn string) bool {
	lower := strings.ToLower(strings.TrimSpace(dsn))
	return lower == ":memory:" || strings.Contains(lower, "mode=memory")
}

func preview(content string, maxLen int) string {
	content = strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if maxLen <= 0 || len(content) <= maxLen {
		return content
	}
	if maxLen <= 3 {
		return content[:maxLen]
	}
	return content[:maxLen-3] + "..."
}

func scanSearchResults(rows *sql.Rows, limit int) ([]SearchResult, error) {
	defer rows.Close()

	results := make([]SearchResult, 0, limit)
	for rows.Next() {
		var (
			item         SearchResult
			summary      string
			content      string
			metadataJSON string
			createdAtRaw string
		)
		if err := rows.Scan(
			&item.ID,
			&item.SessionID,
			&item.ToolName,
			&item.ToolCallID,
			&summary,
			&content,
			&metadataJSON,
			&createdAtRaw,
		); err != nil {
			return nil, fmt.Errorf("scan artifact search result: %w", err)
		}
		item.Summary = strings.TrimSpace(summary)
		item.Preview = preview(content, 280)
		if strings.TrimSpace(metadataJSON) != "" {
			item.Metadata = map[string]interface{}{}
			_ = json.Unmarshal([]byte(metadataJSON), &item.Metadata)
			item.SourceRefs = extractSourceRefs(item.Metadata)
		}
		item.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAtRaw)
		results = append(results, item)
	}

	return results, rows.Err()
}

func extractSourceRefs(metadata map[string]interface{}) []string {
	if len(metadata) == 0 {
		return nil
	}
	refs := make([]string, 0)
	for _, key := range []string{"source_refs", "artifact_refs"} {
		value, ok := metadata[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case []string:
			refs = append(refs, typed...)
		case []interface{}:
			for _, item := range typed {
				if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
					refs = append(refs, strings.TrimSpace(text))
				}
			}
		}
	}
	if len(refs) == 0 {
		return nil
	}
	return dedupeStrings(refs)
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func hashMemoryEntry(entry MemoryEntry) string {
	payload := map[string]interface{}{
		"kind":        entry.Kind,
		"task_id":     entry.TaskID,
		"content":     entry.Content,
		"source_refs": entry.SourceRefs,
	}

	keys := make([]string, 0, len(payload))
	for key := range payload {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	ordered := make(map[string]interface{}, len(keys))
	for _, key := range keys {
		ordered[key] = payload[key]
	}

	data, _ := json.Marshal(ordered)
	sum := sha1.Sum(data)
	return fmt.Sprintf("%x", sum[:])
}
