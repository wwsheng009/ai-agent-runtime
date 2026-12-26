package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
)

// errTaskLeaseNotExpired indicates that a reclaim CAS lost to a heartbeat
// which renewed the same fencing attempt. Lease sweeps treat this as a benign
// miss and leave the task with its current runner.
var errTaskLeaseNotExpired = errors.New("task lease is no longer expired")

// SQLiteStore persists team data in SQLite.
// Construction is cheap: the durable database is opened on first use so new
// chat bootstrap can prepare a TeamStore without creating team_store.sqlite.
type SQLiteStore struct {
	cfg  StoreConfig
	dsn  string
	path string

	openOnce sync.Once
	openMu   sync.RWMutex
	openErr  error
	closed   bool
	db       *sql.DB

	globalMailboxWriterMu sync.RWMutex
	globalMailboxWriter   agentcontrol.GlobalMailboxWriter

	mailboxWatchMu     sync.Mutex
	nextMailboxWatchID int64
	mailboxWatchers    map[int64]mailboxWatcher

	agentControlWakeWatchMu     sync.Mutex
	nextAgentControlWakeWatchID int64
	agentControlWakeWatchers    map[int64]agentControlWakeWatcher

	sessionLivenessMu    sync.RWMutex
	sessionLiveness      TeamRunSessionLiveness
	sessionProvisionMu   sync.RWMutex
	sessionProvision     TeamRunSessionProvisioner
	teamRunSessionBindMu sync.Mutex

	routePreviewMu sync.RWMutex
	routeResolver  TaskRouteResolver
}

var _ atomicTaskPlanStore = (*SQLiteStore)(nil)

// SetGlobalMailboxWriter configures an optional write-through target for the
// durable cross-workflow AgentControl mailbox registry.
func (s *SQLiteStore) SetGlobalMailboxWriter(writer agentcontrol.GlobalMailboxWriter) {
	if s == nil {
		return
	}
	s.globalMailboxWriterMu.Lock()
	s.globalMailboxWriter = writer
	s.globalMailboxWriterMu.Unlock()
}

// AgentControlMailboxProjectionStatus reports the team store's local to global
// AgentControl mailbox projection semantics.
func (s *SQLiteStore) AgentControlMailboxProjectionStatus() agentcontrol.MailboxProjectionStatus {
	status := agentcontrol.MailboxProjectionStatus{Store: "team_sqlite"}
	if s == nil {
		status.Mode = agentcontrol.MailboxProjectionModeLocalOnly
		status.Reason = "store_not_configured"
		return status.Normalize()
	}
	s.globalMailboxWriterMu.RLock()
	writer := s.globalMailboxWriter
	s.globalMailboxWriterMu.RUnlock()
	if writer == nil {
		status.Mode = agentcontrol.MailboxProjectionModeLocalOnly
		status.Reason = "global_writer_not_configured"
		return status.Normalize()
	}
	if txWriter, ok := writer.(agentcontrol.GlobalMailboxSQLiteTxWriter); ok && txWriter != nil {
		if _, ok := txWriter.GlobalMailboxAttachDSN(); ok {
			status.Mode = agentcontrol.MailboxProjectionModeTransactional
			status.Reason = "global_registry_attachable"
			return status.Normalize()
		}
	}
	status.Mode = agentcontrol.MailboxProjectionModeWriteThrough
	status.Reason = "global_registry_not_attachable"
	return status.Normalize()
}

const globalMailReceiptAgent = "*"

type mailboxWatcher struct {
	workflow string
	teamID   string
	ch       chan MailMessage
}

type agentControlWakeWatcher struct {
	workflow string
	kind     string
	teamID   string
	ch       chan agentcontrol.WakeEvent
}

// NewSQLiteStore creates a SQLite-backed team store.
// The underlying database is opened lazily on the first real operation so chat
// bootstrap can wire a TeamStore without paying the open/migrate cost up front.
func NewSQLiteStore(cfg *StoreConfig) (*SQLiteStore, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	cfgCopy := *cfg
	dsn, path, err := resolveLazyDSN(&cfgCopy)
	if err != nil {
		return nil, err
	}
	cfgCopy = normalizeTeamRunArtifactStoreConfig(cfgCopy, path)
	store := &SQLiteStore{
		cfg:  cfgCopy,
		dsn:  dsn,
		path: path,
	}
	// In-memory stores are cheap and commonly used by tests that inspect the
	// underlying *sql.DB immediately after construction. Path-backed stores stay
	// lazy so new chat bootstrap does not create team_store.sqlite.
	if path == "" || isSQLiteMemoryDSN(dsn) {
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
	return !s.closed && s.db != nil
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
		return fmt.Errorf("team store is not initialized")
	}
	s.openMu.RLock()
	if s.closed {
		s.openMu.RUnlock()
		return fmt.Errorf("team store is closed")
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
			s.openErr = fmt.Errorf("team store is closed")
			return
		}
		if s.db != nil || s.openErr != nil {
			return
		}
		if err := ensureTeamStoreDirectory(s.path); err != nil {
			s.openErr = err
			return
		}
		var db *sql.DB
		var err error
		if isSQLiteMemoryDSN(s.dsn) {
			db, err = sql.Open("sqlite3", s.dsn)
			if err == nil {
				db.SetMaxOpenConns(1)
				db.SetMaxIdleConns(1)
			}
		} else {
			// 共享文件库统一并发基线：WAL + busy_timeout + 单连接池 +
			// 锁重试（多 aicli/runtime-server 实例并发打开同一库）。
			db, err = sqliteutil.OpenFile(s.dsn, true)
		}
		if err != nil {
			s.openErr = fmt.Errorf("open team db: %w", err)
			return
		}
		// Foreign-key enforcement is connection-local in SQLite. The Team store
		// uses a single-connection pool, so enable it before migrations and keep
		// profile-version ownership/restrict semantics consistent for both
		// in-memory and file-backed stores.
		if _, err := db.ExecContext(context.Background(), "PRAGMA foreign_keys = ON"); err != nil {
			_ = db.Close()
			s.openErr = fmt.Errorf("configure team db foreign keys: %w", err)
			return
		}
		store := &SQLiteStore{db: db}
		if err := store.init(context.Background()); err != nil {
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
// absent file as an empty result set without creating team_store.sqlite.
func (s *SQLiteStore) ensureForRead() (skipEmpty bool, err error) {
	if s == nil {
		return false, fmt.Errorf("team store is not initialized")
	}
	s.openMu.RLock()
	closed := s.closed
	opened := s.db != nil
	s.openMu.RUnlock()
	if closed {
		return false, fmt.Errorf("team store is closed")
	}
	if opened || s.durableFileExists() {
		return false, s.ensure()
	}
	// Memory/DSN-backed stores always open eagerly in NewSQLiteStore, so reaching
	// here with an empty path means there is nothing durable to read yet.
	if strings.TrimSpace(s.path) == "" {
		return false, s.ensure()
	}
	s.openMu.RLock()
	closed = s.closed
	s.openMu.RUnlock()
	if closed {
		return false, fmt.Errorf("team store is closed")
	}
	return true, nil
}

// dbHandle returns a stable local database handle for the duration of one
// operation. Close may still close the returned *sql.DB concurrently (which is
// safe for database/sql), but callers never race on SQLiteStore.db or invoke a
// method through a nil handle.
func (s *SQLiteStore) dbHandle() (*sql.DB, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	s.openMu.RLock()
	db := s.db
	closed := s.closed
	s.openMu.RUnlock()
	if closed {
		return nil, fmt.Errorf("team store is closed")
	}
	if db == nil {
		return nil, fmt.Errorf("team store is not open")
	}
	return db, nil
}

// Close closes the underlying database if it was opened.
func (s *SQLiteStore) Close() error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	defer s.openMu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.db == nil {
		return nil
	}
	// Keep the pointer stable after closing so lifecycle state is represented
	// solely by closed. Operations holding a local handle may still be winding
	// down; database/sql permits Close to run concurrently with them. Opened and
	// dbHandle report the store as unavailable after this point.
	return s.db.Close()
}

// WithImmediateTx executes fn inside a SQLite IMMEDIATE transaction.
// The transaction opens with sqliteutil.WriteTxOptions (driver maps
// sql.LevelSerializable to BEGIN IMMEDIATE), so read-then-write bodies cannot
// fail with SQLITE_BUSY_SNAPSHOT when another process writes to the WAL.
func (s *SQLiteStore) WithImmediateTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if fn == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return fmt.Errorf("begin immediate tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit immediate tx: %w", err)
	}
	committed = true
	return nil
}

// CreateRun inserts a runtime Team Run row for stores and internal callers
// that seed execution state directly. Product Runs use the Team Run resource
// APIs; this helper writes the same authoritative team_runs row rather than a
// separate Team execution record.
func (s *SQLiteStore) CreateRun(ctx context.Context, team RunRecord) (string, error) {
	if s == nil {
		return "", fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return "", err
	}
	if team.ID == "" {
		team.ID = "team_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	now := time.Now().UTC()
	if team.CreatedAt.IsZero() {
		team.CreatedAt = now
	}
	if team.UpdatedAt.IsZero() {
		team.UpdatedAt = now
	}
	if team.Status == "" {
		team.Status = RunStatusActive
	}
	configJSON, err := json.Marshal(teamRunStartConfig{
		Strategy:      strings.TrimSpace(team.Strategy),
		LeadSessionID: strings.TrimSpace(team.LeadSessionID),
		MaxTeammates:  team.MaxTeammates,
		MaxWriters:    team.MaxWriters,
	})
	if err != nil {
		return "", fmt.Errorf("encode runtime Team Run config: %w", err)
	}
	idempotencyHash := digestTeamResource([]byte("runtime-team\x00" + team.ID))
	envelope := teamRunSnapshotEnvelope{
		SchemaVersion:   TeamRunSnapshotSchemaVersion,
		OwnerID:         "runtime",
		WorkspaceID:     team.WorkspaceID,
		Goal:            "",
		Config:          configJSON,
		IdempotencyHash: idempotencyHash,
	}
	if team.MaxConcurrency > 0 {
		maxConcurrency := team.MaxConcurrency
		envelope.EffectiveSettings = &TeamRunEffectiveSettings{
			SchemaVersion: TeamRunEffectiveSettingsSchemaVersion,
			Team: TeamEffectiveSettings{
				Preferences: TeamPreferences{
					Execution: &TeamExecutionPreferences{MaxConcurrency: &maxConcurrency},
				},
			},
		}
	}
	snapshot, err := json.Marshal(envelope)
	if err != nil {
		return "", fmt.Errorf("encode runtime Team Run snapshot: %w", err)
	}
	phase := TeamRunPhaseRunning
	summaryState := TeamRunSummaryPending
	var terminalAt interface{}
	switch {
	case team.Status == RunStatusPaused:
		phase = "paused"
	case IsTerminalRunStatus(team.Status):
		phase = TeamRunPhaseTerminal
		terminalAt = formatTime(team.UpdatedAt)
		if team.Status == RunStatusCanceled {
			summaryState = TeamRunSummaryNotApplicable
		}
	}
	db, err := s.dbHandle()
	if err != nil {
		return "", err
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO team_runs (
			id, owner_id, workspace_id, goal, status, phase,
			snapshot_schema_version, config_snapshot_json, snapshot_checksum,
			version, event_seq, summary_state, idempotency_key_hash, request_digest,
			created_at, started_at, terminal_at, updated_at
		) VALUES (?, ?, ?, '', ?, ?, ?, ?, ?, 1, 0, ?, ?, '', ?, ?, ?, ?)
	`, team.ID, "runtime", team.WorkspaceID, string(team.Status), phase,
		TeamRunSnapshotSchemaVersion, string(snapshot), digestTeamResource(snapshot),
		summaryState, idempotencyHash,
		formatTime(team.CreatedAt), formatTime(team.CreatedAt), terminalAt, formatTime(team.UpdatedAt))
	if err != nil {
		return "", fmt.Errorf("insert runtime Team Run state: %w", err)
	}
	return team.ID, nil
}

// GetRun loads the runtime view of a started Team Run.
func (s *SQLiteStore) GetRun(ctx context.Context, id string) (*RunRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, workspace_id, status, config_snapshot_json, snapshot_checksum, created_at, updated_at
		FROM team_runs
		WHERE id = ? AND started_at IS NOT NULL
	`, id)
	var (
		teamID       string
		workspaceID  string
		status       string
		snapshotJSON string
		checksum     string
		createdAtRaw string
		updatedAtRaw string
	)
	if err := row.Scan(&teamID, &workspaceID, &status, &snapshotJSON, &checksum, &createdAtRaw, &updatedAtRaw); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("load Team Run runtime state: %w", err)
	}
	team, err := teamRuntimeFromRunColumns(teamID, workspaceID, status, snapshotJSON, checksum, createdAtRaw, updatedAtRaw)
	if err != nil {
		return nil, err
	}
	return &team, nil
}

func teamRuntimeFromRunColumns(teamID, workspaceID, status, snapshotJSON, checksum, createdAtRaw, updatedAtRaw string) (RunRecord, error) {
	team := RunRecord{
		ID:                      strings.TrimSpace(teamID),
		WorkspaceID:             strings.TrimSpace(workspaceID),
		Status:                  RunStatus(strings.TrimSpace(status)),
		CreatedAt:               parseTime(createdAtRaw),
		UpdatedAt:               parseTime(updatedAtRaw),
		ExecutionPromptSnapshot: json.RawMessage(append([]byte(nil), snapshotJSON...)),
		ExecutionPromptChecksum: strings.TrimSpace(checksum),
	}
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal([]byte(snapshotJSON), &envelope); err != nil {
		return RunRecord{}, fmt.Errorf("decode Team Run runtime snapshot %s: %w", team.ID, err)
	}
	config, err := decodeTeamRunStartConfig(envelope.Config)
	if err != nil {
		return RunRecord{}, fmt.Errorf("decode Team Run runtime config %s: %w", team.ID, err)
	}
	team.LeadSessionID = strings.TrimSpace(config.LeadSessionID)
	team.Strategy = strings.TrimSpace(config.Strategy)
	if team.Strategy == "" {
		team.Strategy = "manual"
	}
	team.MaxTeammates = config.MaxTeammates
	team.MaxWriters = config.MaxWriters
	ApplyTeamRunEffectiveSettingsLimits(&team, envelope.EffectiveSettings)
	return team, nil
}

// ListRuns returns started Team Runs matching the runtime filter.
func (s *SQLiteStore) ListRuns(ctx context.Context, filter RunFilter) ([]RunRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	query := strings.Builder{}
	query.WriteString(`
		SELECT id, workspace_id, status, config_snapshot_json, snapshot_checksum, created_at, updated_at
		FROM team_runs
	`)
	clauses := []string{"started_at IS NOT NULL"}
	args := make([]interface{}, 0)
	if strings.TrimSpace(filter.WorkspaceID) != "" {
		clauses = append(clauses, "workspace_id = ?")
		args = append(args, filter.WorkspaceID)
	}
	if filter.Status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, string(filter.Status))
	}
	query.WriteString(" WHERE ")
	query.WriteString(strings.Join(clauses, " AND "))
	query.WriteString(" ORDER BY created_at DESC")
	if filter.Limit > 0 {
		query.WriteString(" LIMIT ?")
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list Team Run runtime state: %w", err)
	}
	defer rows.Close()

	teams := make([]RunRecord, 0)
	for rows.Next() {
		var (
			teamID       string
			workspaceID  string
			status       string
			snapshotJSON string
			checksum     string
			createdAtRaw string
			updatedAtRaw string
		)
		if err := rows.Scan(&teamID, &workspaceID, &status, &snapshotJSON, &checksum, &createdAtRaw, &updatedAtRaw); err != nil {
			return nil, fmt.Errorf("scan Team Run runtime state: %w", err)
		}
		team, err := teamRuntimeFromRunColumns(teamID, workspaceID, status, snapshotJSON, checksum, createdAtRaw, updatedAtRaw)
		if err != nil {
			return nil, err
		}
		teams = append(teams, team)
	}
	return teams, rows.Err()
}

// UpdateRunStatus updates the execution status stored on the Team Run.
// Product pauses require PauseTeamRun's scoped, versioned lifecycle operation.
func (s *SQLiteStore) UpdateRunStatus(ctx context.Context, id string, status RunStatus) error {
	if status == RunStatusPaused {
		return s.PauseRuntimeOnlyRun(ctx, id)
	}
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("team id is required")
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE team_runs SET status = ?, updated_at = ? WHERE id = ? AND started_at IS NOT NULL
	`, string(status), formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("update Team Run runtime status: %w", err)
	}
	return nil
}

// ListRunIDs returns all started Team Run ids.
func (s *SQLiteStore) ListRunIDs(ctx context.Context) ([]string, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id FROM team_runs WHERE started_at IS NOT NULL ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("list Team Run ids: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan Team Run id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// UpsertRunWorker inserts or updates a worker record.
func (s *SQLiteStore) UpsertRunWorker(ctx context.Context, teammate RunWorker) (string, error) {
	if s == nil {
		return "", fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return "", err
	}
	if teammate.ID == "" {
		teammate.ID = "mate_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	now := time.Now().UTC()
	if teammate.CreatedAt.IsZero() {
		teammate.CreatedAt = now
	}
	if teammate.UpdatedAt.IsZero() {
		teammate.UpdatedAt = now
	}
	if teammate.State == "" {
		teammate.State = RunWorkerStateIdle
	}
	capabilitiesJSON, err := encodeStringSlice(teammate.Capabilities)
	if err != nil {
		return "", err
	}
	db, err := s.dbHandle()
	if err != nil {
		return "", err
	}
	// Worker rows are keyed by id alone, so an id owned by another Run must
	// fail loudly instead of being silently re-parented (which dropped the
	// worker from the original Run with a 200 response).
	var existingRunID string
	switch err := db.QueryRowContext(ctx, `SELECT run_id FROM team_run_workers WHERE id = ?`, teammate.ID).Scan(&existingRunID); {
	case err == nil:
		if existingRunID != teammate.TeamID {
			return "", &RunWorkerConflictError{
				RunWorkerID:    teammate.ID,
				ExistingRunID:  existingRunID,
				RequestedRunID: teammate.TeamID,
			}
		}
	case err == sql.ErrNoRows:
		// New worker id: fall through to the insert.
	default:
		return "", fmt.Errorf("check worker ownership: %w", err)
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO team_run_workers (
			id, run_id, name, member_key, session_id, state, last_heartbeat, capabilities_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			member_key = excluded.member_key,
			session_id = excluded.session_id,
			state = excluded.state,
			last_heartbeat = excluded.last_heartbeat,
			capabilities_json = excluded.capabilities_json,
			updated_at = excluded.updated_at
	`, teammate.ID, teammate.TeamID, teammate.Name, teammate.MemberKey, teammate.SessionID, string(teammate.State), formatTime(teammate.LastHeartbeat), capabilitiesJSON, formatTime(teammate.CreatedAt), formatTime(teammate.UpdatedAt))
	if err != nil {
		return "", fmt.Errorf("upsert Team Run worker: %w", err)
	}
	if err := s.refreshAgentControlTaskAssigneeProjection(ctx, teammate.TeamID, teammate.ID); err != nil {
		return "", err
	}
	return teammate.ID, nil
}

// GetRunWorker loads a worker by id.
func (s *SQLiteStore) GetRunWorker(ctx context.Context, id string) (*RunWorker, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, run_id, name, member_key, session_id, state, last_heartbeat, capabilities_json, created_at, updated_at
		FROM team_run_workers WHERE id = ?
	`, id)
	var (
		teammate     RunWorker
		state        string
		heartbeatRaw string
		capabilities string
		createdAtRaw string
		updatedAtRaw string
	)
	if err := row.Scan(&teammate.ID, &teammate.TeamID, &teammate.Name, &teammate.MemberKey, &teammate.SessionID, &state, &heartbeatRaw, &capabilities, &createdAtRaw, &updatedAtRaw); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("load teammate: %w", err)
	}
	teammate.State = RunWorkerState(state)
	teammate.LastHeartbeat = parseTime(heartbeatRaw)
	teammate.Capabilities = decodeStringSlice(capabilities)
	teammate.CreatedAt = parseTime(createdAtRaw)
	teammate.UpdatedAt = parseTime(updatedAtRaw)
	return &teammate, nil
}

// ListRunWorkers returns all workers within a Run.
func (s *SQLiteStore) ListRunWorkers(ctx context.Context, teamID string) ([]RunWorker, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, run_id, name, member_key, session_id, state, last_heartbeat, capabilities_json, created_at, updated_at
		FROM team_run_workers WHERE run_id = ?
		ORDER BY created_at ASC
	`, teamID)
	if err != nil {
		return nil, fmt.Errorf("list teammates: %w", err)
	}
	defer rows.Close()

	teammates := make([]RunWorker, 0)
	for rows.Next() {
		var (
			teammate     RunWorker
			state        string
			heartbeatRaw string
			capabilities string
			createdAtRaw string
			updatedAtRaw string
		)
		if err := rows.Scan(&teammate.ID, &teammate.TeamID, &teammate.Name, &teammate.MemberKey, &teammate.SessionID, &state, &heartbeatRaw, &capabilities, &createdAtRaw, &updatedAtRaw); err != nil {
			return nil, fmt.Errorf("scan teammate: %w", err)
		}
		teammate.State = RunWorkerState(state)
		teammate.LastHeartbeat = parseTime(heartbeatRaw)
		teammate.Capabilities = decodeStringSlice(capabilities)
		teammate.CreatedAt = parseTime(createdAtRaw)
		teammate.UpdatedAt = parseTime(updatedAtRaw)
		teammates = append(teammates, teammate)
	}
	return teammates, rows.Err()
}

// UpdateRunWorkerState updates the state for a worker.
func (s *SQLiteStore) UpdateRunWorkerState(ctx context.Context, id string, state RunWorkerState) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE team_run_workers SET state = ?, updated_at = ? WHERE id = ?
	`, string(state), formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("update teammate state: %w", err)
	}
	return nil
}

// UpdateRunWorkerHeartbeat updates a worker heartbeat timestamp.
func (s *SQLiteStore) UpdateRunWorkerHeartbeat(ctx context.Context, id string, heartbeat time.Time) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE team_run_workers SET last_heartbeat = ?, updated_at = ? WHERE id = ?
	`, formatTime(heartbeat), formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("update teammate heartbeat: %w", err)
	}
	return nil
}

// CreateTask inserts a new task record.
func (s *SQLiteStore) CreateTask(ctx context.Context, task Task) (string, error) {
	return s.CreateAgentControlTaskRecord(ctx, task)
}

// CreateAgentControlTaskRecord inserts a task through the AgentControl task
// graph table. Legacy team_tasks is migration-only and is no longer written.
func (s *SQLiteStore) CreateAgentControlTaskRecord(ctx context.Context, task Task) (string, error) {
	if s == nil {
		return "", fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return "", err
	}
	if task.ID == "" {
		task.ID = "task_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if task.Status == "" {
		task.Status = TaskStatusPending
	}
	difficulty, ok := NormalizeTaskDifficulty(task.Difficulty)
	if !ok {
		return "", fmt.Errorf("unsupported task difficulty: %s", task.Difficulty)
	}
	task.Difficulty = difficulty
	task.DifficultyRationale = strings.TrimSpace(task.DifficultyRationale)
	task.TaskType = strings.TrimSpace(task.TaskType)
	task.TaskSubject = strings.TrimSpace(task.TaskSubject)
	now := time.Now().UTC()
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	if task.UpdatedAt.IsZero() {
		task.UpdatedAt = now
	}
	if task.Version == 0 {
		task.Version = 1
	}
	record, err := s.agentControlTaskRecordForTask(ctx, task)
	if err != nil {
		return "", err
	}
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		return s.insertAgentControlTaskRecordTx(ctx, tx, task, record, false)
	}); err != nil {
		return "", err
	}
	if task.Status != TaskStatusPending {
		_ = s.appendTaskSignal(ctx, TaskSignal{
			TeamID: task.TeamID,
			TaskID: task.ID,
			Kind:   TaskSignalTaskCreated,
			Status: task.Status,
		})
	}
	return task.ID, nil
}

func validateTaskPlanDependencies(dependencies []TaskDependency) error {
	dependenciesByTask := make(map[string][]string, len(dependencies))
	for _, dependency := range dependencies {
		taskID := strings.TrimSpace(dependency.TaskID)
		dependsOnID := strings.TrimSpace(dependency.DependsOnID)
		if taskID == dependsOnID {
			return fmt.Errorf("task plan dependency cycle: %s depends on itself", taskID)
		}
		dependenciesByTask[taskID] = append(dependenciesByTask[taskID], dependsOnID)
	}

	// Edges point from a task to its prerequisites. A back-edge in this
	// depth-first traversal means the generated plan cannot become runnable.
	state := make(map[string]uint8, len(dependenciesByTask))
	var visit func(string) bool
	visit = func(taskID string) bool {
		switch state[taskID] {
		case 1:
			return false
		case 2:
			return true
		}
		state[taskID] = 1
		for _, dependsOnID := range dependenciesByTask[taskID] {
			if !visit(dependsOnID) {
				return false
			}
		}
		state[taskID] = 2
		return true
	}
	for taskID := range dependenciesByTask {
		if !visit(taskID) {
			return fmt.Errorf("task plan dependency cycle detected")
		}
	}
	return nil
}

// PersistTaskPlanWithVersion materializes a replan in one SQLite transaction.
// The failed task version is advanced as part of the same transaction, which
// makes the reviewed failure snapshot a single-use fence: a concurrent or
// repeated replan using the same version cannot create another plan.
func (s *SQLiteStore) PersistTaskPlanWithVersion(
	ctx context.Context,
	failedTaskID string,
	expectedVersion int64,
	tasks []Task,
	dependencies []TaskDependency,
) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	failedTaskID = strings.TrimSpace(failedTaskID)
	if failedTaskID == "" {
		return fmt.Errorf("failed task id is required")
	}
	if expectedVersion <= 0 {
		return fmt.Errorf("expected task version is required")
	}
	if len(tasks) == 0 {
		return fmt.Errorf("plan tasks are required")
	}

	// Normalize and validate the plan before opening the write transaction.
	// In particular, all plan rows must belong to the same team; the transaction
	// below then verifies that team against the failed task row.
	teamID := strings.TrimSpace(tasks[0].TeamID)
	if teamID == "" {
		return fmt.Errorf("plan task team id is required")
	}
	normalizedTasks := make([]Task, len(tasks))
	records := make([]agentcontrol.TaskRecord, len(tasks))
	planIDs := make(map[string]struct{}, len(tasks))
	for i := range tasks {
		task := tasks[i]
		task.ID = strings.TrimSpace(task.ID)
		task.TeamID = strings.TrimSpace(task.TeamID)
		if task.ID == "" {
			return fmt.Errorf("plan task id is required at index %d", i)
		}
		if task.TeamID == "" {
			return fmt.Errorf("plan task team id is required for %s", task.ID)
		}
		if !strings.EqualFold(task.TeamID, teamID) {
			return fmt.Errorf("plan task %s does not belong to team: %s", task.ID, teamID)
		}
		if _, exists := planIDs[task.ID]; exists {
			return fmt.Errorf("duplicate plan task id: %s", task.ID)
		}
		planIDs[task.ID] = struct{}{}

		difficulty, ok := NormalizeTaskDifficulty(task.Difficulty)
		if !ok {
			return fmt.Errorf("invalid task difficulty: %s", strings.TrimSpace(task.Difficulty))
		}
		task.Difficulty = difficulty
		if task.Status == "" {
			task.Status = TaskStatusPending
		}
		if task.Status != TaskStatusPending {
			return fmt.Errorf("replan task %s must start pending, got %s", task.ID, task.Status)
		}
		if !isAgentControlWritableTaskStatus(task.Status) {
			return fmt.Errorf("unsupported task status: %s", task.Status)
		}
		// Execution state is owned by the Runtime, never by the generated plan.
		task.Version = 1
		task.Attempt = 0
		task.RetryCount = 0
		task.FencingToken = ""
		task.LeaseUntil = nil
		now := time.Now().UTC()
		if task.CreatedAt.IsZero() {
			task.CreatedAt = now
		}
		if task.UpdatedAt.IsZero() {
			task.UpdatedAt = now
		}
		var mate *RunWorker
		if assignee := taskAssigneeID(task); assignee != "" {
			var err error
			mate, err = s.GetRunWorker(ctx, assignee)
			if err != nil {
				return err
			}
			if mate == nil {
				return fmt.Errorf("plan task %s has unknown assignee: %s", task.ID, assignee)
			}
			if !strings.EqualFold(strings.TrimSpace(mate.TeamID), task.TeamID) {
				return fmt.Errorf("plan task %s assignee does not belong to team: %s", task.ID, assignee)
			}
		}
		normalizedTasks[i] = task
		records[i] = AgentControlTaskRecord(task, mate)
	}

	normalizedDependencies := make([]TaskDependency, len(dependencies))
	for i := range dependencies {
		dependency := dependencies[i]
		dependency.TaskID = strings.TrimSpace(dependency.TaskID)
		dependency.DependsOnID = strings.TrimSpace(dependency.DependsOnID)
		if dependency.TaskID == "" || dependency.DependsOnID == "" {
			return fmt.Errorf("task dependency ids are required")
		}
		if _, ok := planIDs[dependency.TaskID]; !ok {
			return fmt.Errorf("plan dependency task not found: %s", dependency.TaskID)
		}
		if _, ok := planIDs[dependency.DependsOnID]; !ok {
			return fmt.Errorf("plan dependency task not found: %s", dependency.DependsOnID)
		}
		normalizedDependencies[i] = dependency
	}
	if err := validateTaskPlanDependencies(normalizedDependencies); err != nil {
		return err
	}

	wakeEvents := make([]agentcontrol.WakeEvent, 0, len(normalizedDependencies))
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var (
			failedTeamID   string
			currentVersion int64
		)
		err := tx.QueryRowContext(ctx, `
			SELECT team_id, version
			FROM agent_control_task_records
			WHERE workflow = ? AND task_id = ?
		`, agentcontrol.WorkflowSpawnTeam, failedTaskID).Scan(&failedTeamID, &currentVersion)
		if err == sql.ErrNoRows {
			return fmt.Errorf("failed task not found: %s", failedTaskID)
		}
		if err != nil {
			return fmt.Errorf("load failed task for replan: %w", err)
		}
		if !strings.EqualFold(strings.TrimSpace(failedTeamID), teamID) {
			return fmt.Errorf("failed task does not belong to team: %s", failedTaskID)
		}
		if _, productRun := teamRunProjectionRunID(teamID); productRun {
			return ErrTeamRunPlanFrozen
		}
		if currentVersion != expectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", agentcontrol.ErrTaskVersionConflict, expectedVersion, currentVersion)
		}

		// Advance the fence before inserting any plan rows. Any subsequent
		// insertion failure rolls the version advance back together with the
		// plan, preserving all-or-nothing semantics.
		now := time.Now().UTC()
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET version = version + 1, updated_at = ?
			WHERE workflow = ? AND task_id = ? AND team_id = ? AND version = ?
		`, formatTime(now), agentcontrol.WorkflowSpawnTeam, failedTaskID, teamID, expectedVersion)
		if err != nil {
			return fmt.Errorf("fence failed task for replan: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected != 1 {
			return fmt.Errorf("%w: expected %d", agentcontrol.ErrTaskVersionConflict, expectedVersion)
		}

		for i, task := range normalizedTasks {
			if err := s.insertAgentControlTaskRecordTx(ctx, tx, task, records[i], false); err != nil {
				return fmt.Errorf("persist replan task %s: %w", task.ID, err)
			}
		}
		for _, dependency := range normalizedDependencies {
			dependencyID := "dep_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			createdAt := time.Now().UTC()
			result, err := tx.ExecContext(ctx, `
				INSERT INTO agent_control_task_dependencies (
					workflow, dependency_id, team_id, task_id, depends_on_id, created_at
				) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(workflow, task_id, depends_on_id) DO NOTHING
			`, agentcontrol.WorkflowSpawnTeam, dependencyID, teamID, dependency.TaskID, dependency.DependsOnID, formatTime(createdAt))
			if err != nil {
				return fmt.Errorf("persist replan dependency %s -> %s: %w", dependency.TaskID, dependency.DependsOnID, err)
			}
			affected, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("check persisted replan dependency %s -> %s: %w", dependency.TaskID, dependency.DependsOnID, err)
			}
			if affected == 0 {
				continue
			}

			payload := map[string]interface{}{
				"dependency_id": dependencyID,
				"task_id":       dependency.TaskID,
				"depends_on_id": dependency.DependsOnID,
				"team_id":       teamID,
			}
			_, wake, err := appendTeamRunEventTx(ctx, tx, TeamEvent{
				Type:      TaskDependencyCreatedEvent,
				TeamID:    teamID,
				Payload:   payload,
				Timestamp: createdAt,
			})
			if err != nil {
				return fmt.Errorf("persist replan dependency event: %w", err)
			}
			wakeEvents = append(wakeEvents, wake)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("persist task plan with version: %w", err)
	}
	for _, wake := range wakeEvents {
		s.notifyAgentControlWakeWatchers(wake)
	}
	return nil
}

// GetTask loads a task by id.
func (s *SQLiteStore) GetTask(ctx context.Context, id string) (*Task, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	if task, err := s.getAgentControlTask(ctx, id); err != nil {
		return nil, err
	} else if task != nil {
		return task, nil
	}
	return nil, nil
}

func (s *SQLiteStore) getAgentControlTask(ctx context.Context, id string) (*Task, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, `SELECT `+teamTaskColumns+`
		FROM agent_control_task_records
		WHERE workflow = ? AND task_id = ?
	`, agentcontrol.WorkflowSpawnTeam, id)
	task, err := scanTaskRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load agent control task: %w", err)
	}
	return task, nil
}

type taskRowScanner interface {
	Scan(dest ...interface{}) error
}

const teamTaskColumns = `task_id, team_id, parent_task_id, title, goal, difficulty, difficulty_rationale,
	task_type, task_subject, best_effort, status, priority, assignee, lease_until, retry_count,
	inputs_json, read_paths_json, write_paths_json, deliverables_json, summary, result_ref,
	version, attempt, fencing_token, created_at, updated_at`

func scanTaskRow(row taskRowScanner) (*Task, error) {
	var (
		task            Task
		status          string
		assigneeRaw     sql.NullString
		leaseUntilRaw   sql.NullString
		inputsJSON      string
		readJSON        string
		writeJSON       string
		deliverableJSON string
		resultRefRaw    sql.NullString
		parentID        sql.NullString
		createdAtRaw    string
		updatedAtRaw    string
	)
	if err := row.Scan(&task.ID, &task.TeamID, &parentID, &task.Title, &task.Goal, &task.Difficulty, &task.DifficultyRationale,
		&task.TaskType, &task.TaskSubject, &task.BestEffort, &status, &task.Priority, &assigneeRaw, &leaseUntilRaw, &task.RetryCount,
		&inputsJSON, &readJSON, &writeJSON, &deliverableJSON, &task.Summary, &resultRefRaw,
		&task.Version, &task.Attempt, &task.FencingToken, &createdAtRaw, &updatedAtRaw); err != nil {
		return nil, err
	}
	if parentID.Valid {
		parent := parentID.String
		task.ParentTaskID = &parent
	}
	task.Status = TaskStatus(status)
	if assigneeRaw.Valid {
		assignee := assigneeRaw.String
		task.Assignee = &assignee
	}
	if leaseUntilRaw.Valid {
		lease := parseTime(leaseUntilRaw.String)
		task.LeaseUntil = &lease
	}
	if resultRefRaw.Valid {
		resultRef := resultRefRaw.String
		task.ResultRef = &resultRef
	}
	task.Inputs = decodeStringSlice(inputsJSON)
	task.ReadPaths = decodeStringSlice(readJSON)
	task.WritePaths = decodeStringSlice(writeJSON)
	task.Deliverables = decodeStringSlice(deliverableJSON)
	task.CreatedAt = parseTime(createdAtRaw)
	task.UpdatedAt = parseTime(updatedAtRaw)
	return &task, nil
}

// ListTasks returns tasks matching the filter.
func (s *SQLiteStore) ListTasks(ctx context.Context, filter TaskFilter) ([]Task, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	return s.listAgentControlTasks(ctx, filter)
}

func (s *SQLiteStore) listAgentControlTasks(ctx context.Context, filter TaskFilter) ([]Task, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	query := strings.Builder{}
	query.WriteString(`SELECT ` + teamTaskColumns + `
		FROM agent_control_task_records
	`)
	clauses := []string{"workflow = ?"}
	args := []interface{}{agentcontrol.WorkflowSpawnTeam}
	if strings.TrimSpace(filter.TeamID) != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	if len(filter.Status) > 0 {
		placeholders := make([]string, 0, len(filter.Status))
		for _, status := range filter.Status {
			placeholders = append(placeholders, "?")
			args = append(args, string(status))
		}
		clauses = append(clauses, fmt.Sprintf("status IN (%s)", strings.Join(placeholders, ",")))
	}
	if filter.Assignee != nil {
		clauses = append(clauses, "assignee = ?")
		args = append(args, *filter.Assignee)
	}
	if filter.ParentTaskID != nil {
		parentID := strings.TrimSpace(*filter.ParentTaskID)
		if parentID == "" {
			clauses = append(clauses, "parent_task_id IS NULL")
		} else {
			clauses = append(clauses, "parent_task_id = ?")
			args = append(args, parentID)
		}
	}
	query.WriteString(" WHERE ")
	query.WriteString(strings.Join(clauses, " AND "))
	query.WriteString(" ORDER BY priority DESC, created_at ASC")
	if filter.Limit > 0 {
		query.WriteString(" LIMIT ?")
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list agent control tasks: %w", err)
	}
	defer rows.Close()
	tasks := make([]Task, 0)
	for rows.Next() {
		task, err := scanTaskRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan agent control task: %w", err)
		}
		tasks = append(tasks, *task)
	}
	return tasks, rows.Err()
}

// UpdateTask updates a task record.
func (s *SQLiteStore) UpdateTask(ctx context.Context, task Task) error {
	return s.UpdateAgentControlTaskRecord(ctx, task)
}

// UpdateAgentControlTaskRecord updates the AgentControl task table. Legacy
// team_tasks is migration-only and is no longer synchronized.
func (s *SQLiteStore) UpdateAgentControlTaskRecord(ctx context.Context, task Task) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if strings.TrimSpace(task.ID) == "" {
		return fmt.Errorf("task id is required")
	}
	if task.Status == "" {
		task.Status = TaskStatusPending
	}
	difficulty, ok := NormalizeTaskDifficulty(task.Difficulty)
	if !ok {
		return fmt.Errorf("unsupported task difficulty: %s", task.Difficulty)
	}
	task.Difficulty = difficulty
	task.DifficultyRationale = strings.TrimSpace(task.DifficultyRationale)
	task.TaskType = strings.TrimSpace(task.TaskType)
	task.TaskSubject = strings.TrimSpace(task.TaskSubject)
	task.UpdatedAt = time.Now().UTC()
	if task.CreatedAt.IsZero() {
		task.CreatedAt = task.UpdatedAt
	}
	if task.Version == 0 {
		task.Version = 1
	}
	record, err := s.agentControlTaskRecordForTask(ctx, task)
	if err != nil {
		return err
	}
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var currentStatus string
		var currentFencingToken string
		loadErr := tx.QueryRowContext(ctx, `
			SELECT status, fencing_token
			FROM agent_control_task_records
			WHERE workflow = ? AND task_id = ?
		`, agentcontrol.WorkflowSpawnTeam, task.ID).Scan(&currentStatus, &currentFencingToken)
		if loadErr != nil && loadErr != sql.ErrNoRows {
			return fmt.Errorf("load task before update: %w", loadErr)
		}
		if loadErr == nil {
			current := TaskStatus(currentStatus)
			if task.Status != current {
				return fmt.Errorf("%w: task status transitions must use a dedicated lifecycle action", agentcontrol.ErrTaskLifecycleActionRequired)
			}
			if current == TaskStatusRunning || strings.TrimSpace(currentFencingToken) != "" {
				return fmt.Errorf("%w: claimed or running tasks must use a controlled lifecycle action", agentcontrol.ErrTaskLifecycleActionRequired)
			}
		}
		return s.insertAgentControlTaskRecordTx(ctx, tx, task, record, true)
	}); err != nil {
		return err
	}
	_ = s.appendTaskSignal(ctx, TaskSignal{
		TeamID: task.TeamID,
		TaskID: task.ID,
		Kind:   TaskSignalTaskUpdated,
		Status: task.Status,
	})
	return nil
}

// UpdateTaskStatus updates a task status and summary.
func (s *SQLiteStore) UpdateTaskStatus(ctx context.Context, id string, status TaskStatus, summary string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET status = ?, summary = ?, updated_at = ?
			WHERE workflow = ? AND task_id = ?
		`, string(status), summary, formatTime(now), agentcontrol.WorkflowSpawnTeam, id)
		if err != nil {
			return fmt.Errorf("update agent control task status: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return nil
		}
		changed = true
		return nil
	}); err != nil {
		return err
	}
	if changed {
		_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskStatus, status)
	}
	return nil
}

// UpdateTaskStatusWithFencing performs the lease-reclaim status transition
// while holding the task's claim token in the SQL predicate. The token remains
// attached to the task during reclaim_pending so the current runner can still
// renew its lease during the grace window.
func (s *SQLiteStore) UpdateTaskStatusWithFencing(ctx context.Context, id string, status TaskStatus, summary, fencingToken string) error {
	if status != TaskStatusReclaimPending {
		return fmt.Errorf("fenced task status update only supports reclaim_pending")
	}
	return s.MarkTaskReclaimPendingWithFencing(ctx, id, time.Now().UTC(), summary, fencingToken)
}

// MarkTaskReclaimPendingWithFencing atomically transitions an expired running
// task into reclaim_pending at the supplied clock time. The lease predicate
// makes a concurrent successful heartbeat win instead of being reclaimed.
func (s *SQLiteStore) MarkTaskReclaimPendingWithFencing(ctx context.Context, id string, reclaimAt time.Time, summary, fencingToken string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	fencingToken = strings.TrimSpace(fencingToken)
	if id == "" {
		return fmt.Errorf("task id is required")
	}
	if reclaimAt.IsZero() {
		return fmt.Errorf("reclaim time is required")
	}
	reclaimAt = reclaimAt.UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET status = ?, summary = ?, lease_until = ?, updated_at = ?
			WHERE workflow = ? AND task_id = ? AND status = ? AND fencing_token = ?
			  AND lease_until IS NOT NULL AND lease_until <= ?
		`, string(TaskStatusReclaimPending), summary, formatTime(reclaimAt), formatTime(reclaimAt),
			agentcontrol.WorkflowSpawnTeam, id, string(TaskStatusRunning), fencingToken, formatTime(reclaimAt))
		if err != nil {
			return fmt.Errorf("update fenced agent control task status: %w", err)
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		if changed {
			if _, err := tx.ExecContext(ctx, `
				UPDATE team_run_path_claims
				SET lease_until = ?
				WHERE task_id = ? AND run_id = (
					SELECT team_id FROM agent_control_task_records
					WHERE workflow = ? AND task_id = ? AND fencing_token = ?
				)
			`, formatTime(reclaimAt), id, agentcontrol.WorkflowSpawnTeam, id, fencingToken); err != nil {
				return fmt.Errorf("set reclaim grace path claim lease: %w", err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if !changed {
		task, err := s.getAgentControlTask(ctx, id)
		if err != nil {
			return err
		}
		if task != nil &&
			task.Status == TaskStatusRunning &&
			strings.TrimSpace(task.FencingToken) == fencingToken &&
			task.LeaseUntil != nil &&
			task.LeaseUntil.After(reclaimAt) {
			return errTaskLeaseNotExpired
		}
		return s.fencedTaskMutationFailure(ctx, id, fencingToken, "status update")
	}
	_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskStatus, TaskStatusReclaimPending)
	return nil
}

// RenewTaskLeaseWithFencing extends a task lease only for the current claim
// attempt. reclaim_pending is accepted because the reclaim grace window still
// belongs to the attempt that held the expired lease.
func (s *SQLiteStore) RenewTaskLeaseWithFencing(ctx context.Context, id string, leaseUntil time.Time, fencingToken string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	fencingToken = strings.TrimSpace(fencingToken)
	if id == "" {
		return fmt.Errorf("task id is required")
	}
	if leaseUntil.IsZero() {
		return fmt.Errorf("lease_until is required")
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET lease_until = ?, updated_at = ?
			WHERE workflow = ? AND task_id = ?
			  AND status IN (?, ?) AND fencing_token = ?
		`, formatTime(leaseUntil), formatTime(now), agentcontrol.WorkflowSpawnTeam, id,
			string(TaskStatusRunning), string(TaskStatusReclaimPending), fencingToken)
		if err != nil {
			return fmt.Errorf("renew fenced agent control task lease: %w", err)
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		if changed {
			if _, err := tx.ExecContext(ctx, `
				UPDATE team_run_path_claims
				SET lease_until = ?
				WHERE task_id = ? AND run_id = (
					SELECT team_id FROM agent_control_task_records
					WHERE workflow = ? AND task_id = ? AND fencing_token = ?
				)
			`, formatTime(leaseUntil), id, agentcontrol.WorkflowSpawnTeam, id, fencingToken); err != nil {
				return fmt.Errorf("renew fenced task path claims: %w", err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if !changed {
		return s.fencedTaskMutationFailure(ctx, id, fencingToken, "lease renewal")
	}
	_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskLeaseRenewed, TaskStatusRunning)
	return nil
}

// ReleaseTaskWithFencing atomically releases a task claim. A non-empty token
// is an executor-fenced release. Empty tokens only match unclaimed tasks,
// except cancellation, which is an explicit control-plane revoke and may
// intentionally revoke an active claim.
func (s *SQLiteStore) ReleaseTaskWithFencing(ctx context.Context, id string, status TaskStatus, summary, fencingToken string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	fencingToken = strings.TrimSpace(fencingToken)
	if id == "" {
		return fmt.Errorf("task id is required")
	}
	switch status {
	case TaskStatusPending, TaskStatusReady, TaskStatusReclaimPending, TaskStatusCancelled:
	default:
		return fmt.Errorf("release cannot transition task to %s", status)
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var assignee sql.NullString
		if err := tx.QueryRowContext(ctx, `
			SELECT assignee
			FROM agent_control_task_records
			WHERE workflow = ? AND task_id = ?
		`, agentcontrol.WorkflowSpawnTeam, id).Scan(&assignee); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("task not found: %s", id)
			}
			return fmt.Errorf("load task before fenced release: %w", err)
		}
		query := `
			UPDATE agent_control_task_records
			SET status = ?,
				summary = CASE WHEN ? <> '' THEN ? ELSE summary END,
				assignee = NULL, session_id = NULL, agent_path = NULL,
				lease_until = NULL, fencing_token = '', updated_at = ?
			WHERE workflow = ? AND task_id = ?
			  AND status NOT IN (?, ?, ?)
		`
		args := []interface{}{
			string(status), summary, summary, formatTime(now),
			agentcontrol.WorkflowSpawnTeam, id,
			string(TaskStatusDone), string(TaskStatusFailed), string(TaskStatusCancelled),
		}
		if fencingToken != "" || status != TaskStatusCancelled {
			query += " AND fencing_token = ?"
			args = append(args, fencingToken)
		}
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("release fenced agent control task: %w", err)
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		if !changed {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM team_run_path_claims
			WHERE task_id = ? AND run_id = (
				SELECT team_id FROM agent_control_task_records
				WHERE workflow = ? AND task_id = ?
			)
		`, id, agentcontrol.WorkflowSpawnTeam, id); err != nil {
			return fmt.Errorf("release fenced task path claims: %w", err)
		}
		if !assignee.Valid || strings.TrimSpace(assignee.String) == "" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_run_workers SET state = ?, updated_at = ?
			WHERE id = ? AND run_id = (
				SELECT team_id FROM agent_control_task_records
				WHERE workflow = ? AND task_id = ?
			)
		`, string(RunWorkerStateIdle), formatTime(now), strings.TrimSpace(assignee.String),
			agentcontrol.WorkflowSpawnTeam, id); err != nil {
			return fmt.Errorf("release fenced task teammate state: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	if !changed {
		if fencingToken != "" || status != TaskStatusCancelled {
			return s.fencedTaskMutationFailure(ctx, id, fencingToken, "release")
		}
		return s.taskMutationFailure(ctx, id, "release")
	}
	_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskReleased, status)
	return nil
}

// RetryTaskWithFencing atomically increments retry_count and returns a task to
// a non-running queue state. Empty fencingToken is the forced control-plane
// reclaim path; a non-empty token must match the current attempt. When
// expectedVersion is positive, the update is also compare-and-swap fenced
// against the task version observed by the caller.
func (s *SQLiteStore) RetryTaskWithFencing(ctx context.Context, id string, status TaskStatus, summary, fencingToken string, expectedVersion int64) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	fencingToken = strings.TrimSpace(fencingToken)
	if id == "" {
		return fmt.Errorf("task id is required")
	}
	switch status {
	case TaskStatusPending, TaskStatusReady, TaskStatusReclaimPending:
	default:
		return fmt.Errorf("retry cannot transition task to %s", status)
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var assignee sql.NullString
		if err := tx.QueryRowContext(ctx, `
			SELECT assignee
			FROM agent_control_task_records
			WHERE workflow = ? AND task_id = ?
		`, agentcontrol.WorkflowSpawnTeam, id).Scan(&assignee); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("task not found: %s", id)
			}
			return fmt.Errorf("load task before fenced retry: %w", err)
		}
		query := `
			UPDATE agent_control_task_records
			SET status = ?,
				summary = CASE WHEN ? <> '' THEN ? ELSE summary END,
				assignee = NULL, session_id = NULL, agent_path = NULL,
				lease_until = NULL, fencing_token = '',
				retry_count = retry_count + 1, version = version + 1, updated_at = ?
			WHERE workflow = ? AND task_id = ?
			  AND status NOT IN (?, ?, ?)
			  AND fencing_token = ?
		`
		args := []interface{}{
			string(status), summary, summary, formatTime(now),
			agentcontrol.WorkflowSpawnTeam, id,
			string(TaskStatusDone), string(TaskStatusFailed), string(TaskStatusCancelled),
			fencingToken,
		}
		if expectedVersion > 0 {
			query += " AND version = ?"
			args = append(args, expectedVersion)
		}
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("retry fenced agent control task: %w", err)
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		if !changed {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM team_run_path_claims
			WHERE task_id = ? AND run_id = (
				SELECT team_id FROM agent_control_task_records
				WHERE workflow = ? AND task_id = ?
			)
		`, id, agentcontrol.WorkflowSpawnTeam, id); err != nil {
			return fmt.Errorf("retry fenced task path claims: %w", err)
		}
		if !assignee.Valid || strings.TrimSpace(assignee.String) == "" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_run_workers SET state = ?, updated_at = ?
			WHERE id = ? AND run_id = (
				SELECT team_id FROM agent_control_task_records
				WHERE workflow = ? AND task_id = ?
			)
		`, string(RunWorkerStateIdle), formatTime(now), strings.TrimSpace(assignee.String),
			agentcontrol.WorkflowSpawnTeam, id); err != nil {
			return fmt.Errorf("retry fenced task teammate state: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	if !changed {
		if expectedVersion > 0 {
			task, err := s.getAgentControlTask(ctx, id)
			if err != nil {
				return err
			}
			if task != nil && task.Version != expectedVersion {
				return agentcontrol.ErrTaskVersionConflict
			}
		}
		if fencingToken != "" {
			return s.fencedTaskMutationFailure(ctx, id, fencingToken, "retry")
		}
		return s.taskMutationFailure(ctx, id, "retry")
	}
	_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskRetry, status)
	return nil
}

// ReclaimExpiredPendingTaskWithFencing returns a reclaim_pending task to ready
// only when its current lease is still beyond the grace cutoff. The lease
// predicate makes a heartbeat that renews during the grace window win the race.
func (s *SQLiteStore) ReclaimExpiredPendingTaskWithFencing(ctx context.Context, id string, graceCutoff time.Time, expectedVersion int64, fencingToken string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	fencingToken = strings.TrimSpace(fencingToken)
	if id == "" {
		return fmt.Errorf("task id is required")
	}
	if graceCutoff.IsZero() {
		return fmt.Errorf("reclaim grace cutoff is required")
	}

	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var (
			assignee sql.NullString
			teamID   string
		)
		if err := tx.QueryRowContext(ctx, `
			SELECT assignee, team_id
			FROM agent_control_task_records
			WHERE workflow = ? AND task_id = ?
		`, agentcontrol.WorkflowSpawnTeam, id).Scan(&assignee, &teamID); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("task not found: %s", id)
			}
			return fmt.Errorf("load task before grace reclaim: %w", err)
		}

		query := `
			UPDATE agent_control_task_records
			SET status = ?, assignee = NULL, session_id = NULL, agent_path = NULL,
				lease_until = NULL, fencing_token = '', retry_count = retry_count + 1,
				version = version + 1, updated_at = ?
			WHERE workflow = ? AND task_id = ? AND status = ?
			  AND fencing_token = ? AND lease_until IS NOT NULL AND lease_until <= ?
		`
		args := []interface{}{
			string(TaskStatusReady), formatTime(now),
			agentcontrol.WorkflowSpawnTeam, id, string(TaskStatusReclaimPending),
			fencingToken, formatTime(graceCutoff.UTC()),
		}
		if expectedVersion > 0 {
			query += " AND version = ?"
			args = append(args, expectedVersion)
		}
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("reclaim expired fenced task: %w", err)
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		if !changed {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM team_run_path_claims WHERE task_id = ? AND run_id = ?
		`, id, teamID); err != nil {
			return fmt.Errorf("release reclaimed task path claims: %w", err)
		}
		if assignee.Valid && strings.TrimSpace(assignee.String) != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE team_run_workers SET state = ?, updated_at = ?
				WHERE id = ? AND run_id = ?
			`, string(RunWorkerStateIdle), formatTime(now), strings.TrimSpace(assignee.String), teamID); err != nil {
				return fmt.Errorf("release reclaimed task teammate: %w", err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if !changed {
		task, err := s.getAgentControlTask(ctx, id)
		if err != nil {
			return err
		}
		if task == nil {
			return fmt.Errorf("task not found: %s", id)
		}
		if task.FencingToken != fencingToken {
			return agentcontrol.ErrTaskFencingMismatch
		}
		if expectedVersion > 0 && task.Version != expectedVersion {
			return agentcontrol.ErrTaskVersionConflict
		}
		if task.Status == TaskStatusReclaimPending &&
			task.LeaseUntil != nil &&
			task.LeaseUntil.After(graceCutoff) {
			return errTaskLeaseNotExpired
		}
		return fmt.Errorf("grace reclaim rejected for task %s in status %s", id, task.Status)
	}
	_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskRetry, TaskStatusReady)
	return nil
}

// BlockTaskWithFencing applies a blocked outcome to the current claim attempt.
// The assignee is retained for handoff compatibility, but the fencing token is
// cleared so a late duplicate outcome cannot mutate the blocked task again.
func (s *SQLiteStore) BlockTaskWithFencing(ctx context.Context, id, summary, fencingToken string) error {
	return s.BlockTaskWithFencingAndState(ctx, id, summary, fencingToken, true)
}

// BlockTaskWithFencingAndState atomically blocks the current task attempt and,
// unless requested otherwise, updates its persisted teammate only when that
// teammate belongs to the task's team.
func (s *SQLiteStore) BlockTaskWithFencingAndState(ctx context.Context, id, summary, fencingToken string, skipStateUpdate bool) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	fencingToken = strings.TrimSpace(fencingToken)
	if id == "" {
		return fmt.Errorf("task id is required")
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var (
			assignee sql.NullString
			teamID   string
		)
		if err := tx.QueryRowContext(ctx, `
			SELECT assignee, team_id
			FROM agent_control_task_records
			WHERE workflow = ? AND task_id = ?
		`, agentcontrol.WorkflowSpawnTeam, id).Scan(&assignee, &teamID); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("task not found: %s", id)
			}
			return fmt.Errorf("load task before fenced block: %w", err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET status = ?, summary = ?, lease_until = NULL,
				fencing_token = '', version = version + 1, updated_at = ?
			WHERE workflow = ? AND task_id = ?
			  AND status IN (?, ?) AND fencing_token = ?
		`, string(TaskStatusBlocked), summary, formatTime(now), agentcontrol.WorkflowSpawnTeam, id,
			string(TaskStatusRunning), string(TaskStatusReclaimPending), fencingToken)
		if err != nil {
			return fmt.Errorf("block fenced agent control task: %w", err)
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		if !changed {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM team_run_path_claims WHERE task_id = ? AND run_id = ?
		`, id, teamID); err != nil {
			return fmt.Errorf("block fenced task path claims: %w", err)
		}
		if skipStateUpdate || !assignee.Valid || strings.TrimSpace(assignee.String) == "" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_run_workers SET state = ?, updated_at = ?
			WHERE id = ? AND run_id = ?
		`, string(RunWorkerStateBlocked), formatTime(now), strings.TrimSpace(assignee.String), teamID); err != nil {
			return fmt.Errorf("block fenced task teammate state: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	if !changed {
		return s.fencedTaskMutationFailure(ctx, id, fencingToken, "block")
	}
	_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskBlocked, TaskStatusBlocked)
	return nil
}

func (s *SQLiteStore) fencedTaskMutationFailure(ctx context.Context, id, fencingToken, operation string) error {
	task, err := s.getAgentControlTask(ctx, id)
	if err != nil {
		return err
	}
	if task == nil {
		return fmt.Errorf("task not found: %s", id)
	}
	if strings.TrimSpace(task.FencingToken) != strings.TrimSpace(fencingToken) {
		return agentcontrol.ErrTaskFencingMismatch
	}
	return fmt.Errorf("%s rejected for task %s in status %s", operation, id, task.Status)
}

func (s *SQLiteStore) taskMutationFailure(ctx context.Context, id, operation string) error {
	task, err := s.getAgentControlTask(ctx, id)
	if err != nil {
		return err
	}
	if task == nil {
		return fmt.Errorf("task not found: %s", id)
	}
	return fmt.Errorf("%s rejected for task %s in status %s", operation, id, task.Status)
}

// UpdateAgentControlTaskRouteAudit updates latest route audit metadata without
// changing task lifecycle, lease, assignee, version, or path-claim state.
func (s *SQLiteStore) UpdateAgentControlTaskRouteAudit(ctx context.Context, request agentcontrol.TaskRouteAuditUpdateRequest) (*agentcontrol.TaskRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	request = request.Normalize()
	if request.ID == "" {
		return nil, fmt.Errorf("task id is required")
	}
	if request.Workflow != "" && request.Workflow != agentcontrol.WorkflowSpawnTeam {
		return nil, fmt.Errorf("unsupported task workflow: %s", request.Workflow)
	}
	if request.Workflow == "" {
		request.Workflow = agentcontrol.WorkflowSpawnTeam
	}
	warningsJSON, err := encodeStringSlice(request.RouteWarnings)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	updated := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		query := `
			UPDATE agent_control_task_records
			SET route_provider = ?, route_model = ?, route_reasoning_effort = ?, route_source = ?,
				route_warnings_json = ?, fallback_used = ?, fallback_reason = ?, route_resolved_at = ?,
				route_attempt = ?, updated_at = ?
			WHERE workflow = ? AND task_id = ?
		`
		args := []interface{}{
			request.RouteProvider,
			request.RouteModel,
			request.RouteReasoningEffort,
			request.RouteSource,
			warningsJSON,
			boolInt(request.FallbackUsed),
			request.FallbackReason,
			nullableTimeValue(request.RouteResolvedAt),
			request.RouteAttempt,
			formatTime(now),
			request.Workflow,
			request.ID,
		}
		if request.TeamID != "" {
			query += " AND team_id = ?"
			args = append(args, request.TeamID)
		}
		if request.RouteAttempt > 0 {
			query += " AND route_attempt <= ?"
			args = append(args, request.RouteAttempt)
		}
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("update agent control task route audit: %w", err)
		}
		affected, _ := result.RowsAffected()
		updated = affected > 0
		return nil
	}); err != nil {
		return nil, err
	}
	if !updated {
		current, err := s.getAgentControlTaskRecord(ctx, request.Workflow, request.ID)
		if err != nil {
			return nil, err
		}
		if current != nil &&
			(request.TeamID == "" || strings.EqualFold(strings.TrimSpace(current.TeamID), request.TeamID)) &&
			request.RouteAttempt > 0 &&
			current.RouteAttempt > request.RouteAttempt {
			return current, nil
		}
		return nil, fmt.Errorf("task not found: %s", request.ID)
	}
	return s.getAgentControlTaskRecord(ctx, request.Workflow, request.ID)
}

// IncrementTaskRetry increments the retry counter for a task.
func (s *SQLiteStore) IncrementTaskRetry(ctx context.Context, id string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET retry_count = retry_count + 1, updated_at = ?
			WHERE workflow = ? AND task_id = ?
		`, formatTime(now), agentcontrol.WorkflowSpawnTeam, id)
		if err != nil {
			return fmt.Errorf("increment agent control task retry: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return nil
		}
		changed = true
		return nil
	}); err != nil {
		return err
	}
	if changed {
		_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskRetry, "")
	}
	return nil
}

// MarkReadyTasks promotes pending tasks whose dependencies are satisfied.
func (s *SQLiteStore) MarkReadyTasks(ctx context.Context, teamID string) (int64, error) {
	return s.MarkAgentControlTaskRecordsReady(ctx, teamID)
}

// MarkAgentControlTaskRecordsReady promotes dependency-satisfied AgentControl
// task records.
func (s *SQLiteStore) MarkAgentControlTaskRecordsReady(ctx context.Context, teamID string) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return 0, err
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return 0, fmt.Errorf("team id is required")
	}
	now := time.Now().UTC()
	taskIDs := make([]string, 0)
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT task_id
			FROM agent_control_task_records
			WHERE workflow = ? AND team_id = ? AND status = ?
			  AND NOT EXISTS (
				SELECT 1
				FROM agent_control_task_dependencies d
				JOIN agent_control_task_records dep
				  ON dep.workflow = d.workflow AND dep.task_id = d.depends_on_id
				WHERE d.workflow = agent_control_task_records.workflow
				  AND d.task_id = agent_control_task_records.task_id
				  AND dep.status != ?
				  AND NOT (dep.best_effort = 1 AND dep.status IN (?, ?))
			  )
			ORDER BY priority DESC, created_at ASC, task_id ASC
		`, agentcontrol.WorkflowSpawnTeam, teamID, TaskStatusPending, TaskStatusDone, TaskStatusFailed, TaskStatusCancelled)
		if err != nil {
			return fmt.Errorf("select agent control ready tasks: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var taskID string
			if err := rows.Scan(&taskID); err != nil {
				return fmt.Errorf("scan agent control ready task: %w", err)
			}
			taskID = strings.TrimSpace(taskID)
			if taskID != "" {
				taskIDs = append(taskIDs, taskID)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, taskID := range taskIDs {
			if _, err := tx.ExecContext(ctx, `
				UPDATE agent_control_task_records
				SET status = ?, updated_at = ?
				WHERE workflow = ? AND task_id = ?
			`, string(TaskStatusReady), formatTime(now), agentcontrol.WorkflowSpawnTeam, taskID); err != nil {
				return fmt.Errorf("mark agent control task ready: %w", err)
			}
		}
		if len(taskIDs) > 0 {
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(taskIDs)), ",")
			args := make([]interface{}, 0, len(taskIDs)+2)
			args = append(args, formatTime(now), teamID)
			for _, taskID := range taskIDs {
				args = append(args, taskID)
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE team_run_gates
				SET status = ?, updated_at = ?
				WHERE run_id = ? AND status IN ('pending', 'fix_required')
				  AND review_task_id IN (`+placeholders+`)
			`, append([]interface{}{TeamRunGateStatusWaitingReview}, args...)...); err != nil {
				return fmt.Errorf("mark Team Run gate waiting_review: %w", err)
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if len(taskIDs) > 0 {
		_ = s.appendTaskSignal(ctx, TaskSignal{
			TeamID: teamID,
			Kind:   TaskSignalTasksMarkedReady,
			Status: TaskStatusReady,
		})
	}
	return int64(len(taskIDs)), nil
}

// ClaimTask attempts to claim a ready task.
func (s *SQLiteStore) ClaimTask(ctx context.Context, id string, assignee string, leaseUntil time.Time, expectedVersion int64) (bool, error) {
	return s.claimTask(ctx, id, assignee, leaseUntil, expectedVersion, "", "")
}

// ClaimTaskWithOwnerFence claims a ready task only while the supplied
// orchestrator owner lease remains valid in the claim transaction.
func (s *SQLiteStore) ClaimTaskWithOwnerFence(ctx context.Context, id string, assignee string, leaseUntil time.Time, expectedVersion int64, ownerID, ownerToken string) (bool, error) {
	return s.claimTask(ctx, id, assignee, leaseUntil, expectedVersion, ownerID, ownerToken)
}

func (s *SQLiteStore) claimTask(ctx context.Context, id string, assignee string, leaseUntil time.Time, expectedVersion int64, ownerID, ownerToken string) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return false, err
	}
	id = strings.TrimSpace(id)
	assignee = strings.TrimSpace(assignee)
	if id == "" || assignee == "" {
		return false, fmt.Errorf("task id and assignee are required")
	}
	if leaseUntil.IsZero() {
		leaseUntil = time.Now().UTC().Add(5 * time.Minute)
	}
	existing, err := s.getAgentControlTask(ctx, id)
	if err != nil {
		return false, err
	}
	if existing == nil {
		return false, nil
	}
	mate, err := s.GetRunWorker(ctx, assignee)
	if err != nil {
		return false, err
	}
	sessionID, agentPath := agentControlTaskAssigneeProjection(existing.TeamID, assignee, mate)
	now := time.Now().UTC()
	claimed := false
	query := `
		UPDATE agent_control_task_records
		SET status = ?, assignee = ?, session_id = ?, agent_path = ?, lease_until = ?, version = version + 1,
			attempt = attempt + 1, fencing_token = lower(hex(randomblob(16))), updated_at = ?
		WHERE workflow = ? AND task_id = ? AND status = ?
		  AND EXISTS (
			SELECT 1 FROM team_runs
			WHERE team_runs.id = agent_control_task_records.team_id
			  AND team_runs.started_at IS NOT NULL AND team_runs.status = ?
		  )
		  AND EXISTS (
				SELECT 1 FROM team_run_workers AS target_mate
				WHERE target_mate.id = ? AND target_mate.run_id = agent_control_task_records.team_id
			  AND target_mate.state = ? AND TRIM(target_mate.session_id) <> ''
			  AND NOT EXISTS (
				SELECT 1 FROM agent_control_task_records AS active_task
				WHERE active_task.status IN (?, ?)
				  AND TRIM(active_task.session_id) <> ''
				  AND LOWER(TRIM(active_task.session_id)) = LOWER(TRIM(target_mate.session_id))
			  )
		  )
	`
	args := []interface{}{
		string(TaskStatusRunning),
		assignee,
		nullablePlainString(sessionID),
		nullablePlainString(agentPath),
		formatTime(leaseUntil),
		formatTime(now),
		agentcontrol.WorkflowSpawnTeam,
		id,
		string(TaskStatusReady),
		string(RunStatusActive),
		assignee,
		string(RunWorkerStateIdle),
		string(TaskStatusRunning),
		string(TaskStatusReclaimPending),
	}
	if strings.TrimSpace(ownerToken) != "" {
		query += `
		  AND EXISTS (
			SELECT 1 FROM team_run_owner_leases
			WHERE team_run_owner_leases.run_id = agent_control_task_records.team_id
			  AND team_run_owner_leases.owner_id = ?
			  AND team_run_owner_leases.fencing_token = ?
			  AND team_run_owner_leases.lease_until >= ?
		  )
		`
		args = append(args, strings.TrimSpace(ownerID), strings.TrimSpace(ownerToken), formatTime(now))
	}
	if expectedVersion > 0 {
		query += " AND version = ?"
		args = append(args, expectedVersion)
	}
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("claim agent control task: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return nil
		}
		teammateResult, err := tx.ExecContext(ctx, `
			UPDATE team_run_workers
			SET state = ?, updated_at = ?
			WHERE id = ?
			  AND run_id = (
				SELECT team_id FROM agent_control_task_records
				WHERE workflow = ? AND task_id = ?
			  )
			  AND state = ? AND TRIM(session_id) <> ''
		`, string(RunWorkerStateBusy), formatTime(now), assignee, agentcontrol.WorkflowSpawnTeam, id, string(RunWorkerStateIdle))
		if err != nil {
			return fmt.Errorf("mark claimed teammate busy: %w", err)
		}
		teammateAffected, _ := teammateResult.RowsAffected()
		if teammateAffected == 0 {
			return fmt.Errorf("teammate is no longer eligible to claim task %s", id)
		}
		claimed = true
		return nil
	}); err != nil {
		return false, err
	}
	if claimed {
		_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskClaimed, TaskStatusRunning)
	}
	return claimed, nil
}

// ClaimTaskWithPathClaims atomically claims a task and records any path claims.
func (s *SQLiteStore) ClaimTaskWithPathClaims(ctx context.Context, task Task, assignee string, leaseUntil time.Time, workspaceRoot string) (bool, error) {
	return s.claimTaskWithPathClaims(ctx, task, assignee, leaseUntil, workspaceRoot, "", "")
}

// ClaimTaskWithPathClaimsAndOwnerFence atomically validates the orchestrator
// owner lease, claims the task, and records its path claims.
func (s *SQLiteStore) ClaimTaskWithPathClaimsAndOwnerFence(ctx context.Context, task Task, assignee string, leaseUntil time.Time, workspaceRoot, ownerID, ownerToken string) (bool, error) {
	return s.claimTaskWithPathClaims(ctx, task, assignee, leaseUntil, workspaceRoot, ownerID, ownerToken)
}

func (s *SQLiteStore) claimTaskWithPathClaims(ctx context.Context, task Task, assignee string, leaseUntil time.Time, workspaceRoot, ownerID, ownerToken string) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return false, err
	}
	taskID := strings.TrimSpace(task.ID)
	teamID := strings.TrimSpace(task.TeamID)
	assignee = strings.TrimSpace(assignee)
	if taskID == "" || teamID == "" || assignee == "" {
		return false, fmt.Errorf("task id, team id, and assignee are required")
	}
	if leaseUntil.IsZero() {
		leaseUntil = time.Now().UTC().Add(5 * time.Minute)
	}
	requestedReads := normalizePaths(workspaceRoot, task.ReadPaths)
	requestedWrites := normalizePaths(workspaceRoot, task.WritePaths)
	mate, err := s.GetRunWorker(ctx, assignee)
	if err != nil {
		return false, err
	}
	sessionID, agentPath := agentControlTaskAssigneeProjection(teamID, assignee, mate)
	now := time.Now().UTC()
	claimed := false

	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		eligibilityQuery := `
			SELECT EXISTS (
				SELECT 1
				FROM agent_control_task_records task
				JOIN team_runs ON team_runs.id = task.team_id
					AND team_runs.started_at IS NOT NULL AND team_runs.status = ?
				JOIN team_run_workers AS target_mate ON target_mate.id = ? AND target_mate.run_id = task.team_id
					AND target_mate.state = ? AND TRIM(target_mate.session_id) <> ''
					AND NOT EXISTS (
						SELECT 1 FROM agent_control_task_records AS active_task
						WHERE active_task.status IN (?, ?)
						  AND TRIM(active_task.session_id) <> ''
						  AND LOWER(TRIM(active_task.session_id)) = LOWER(TRIM(target_mate.session_id))
					)
				WHERE task.workflow = ? AND task.task_id = ? AND task.team_id = ? AND task.status = ?
		`
		eligibilityArgs := []interface{}{
			string(RunStatusActive),
			assignee,
			string(RunWorkerStateIdle),
			string(TaskStatusRunning),
			string(TaskStatusReclaimPending),
			agentcontrol.WorkflowSpawnTeam,
			taskID,
			teamID,
			string(TaskStatusReady),
		}
		if strings.TrimSpace(ownerToken) != "" {
			eligibilityQuery += `
				AND EXISTS (
					SELECT 1 FROM team_run_owner_leases
					WHERE team_run_owner_leases.run_id = task.team_id
					  AND team_run_owner_leases.owner_id = ?
					  AND team_run_owner_leases.fencing_token = ?
					  AND team_run_owner_leases.lease_until >= ?
				)
			`
			eligibilityArgs = append(eligibilityArgs, strings.TrimSpace(ownerID), strings.TrimSpace(ownerToken), formatTime(now))
		}
		if task.Version > 0 {
			eligibilityQuery += " AND task.version = ?"
			eligibilityArgs = append(eligibilityArgs, task.Version)
		}
		eligibilityQuery += ")"
		var eligible int
		if err := tx.QueryRowContext(ctx, eligibilityQuery, eligibilityArgs...).Scan(&eligible); err != nil {
			return fmt.Errorf("check task claim eligibility: %w", err)
		}
		if eligible == 0 {
			return nil
		}

		// Drop expired claims before checking overlap so stale rows do not block assignment.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM team_run_path_claims
			WHERE run_id = ? AND lease_until < ?
			  AND NOT EXISTS (
				SELECT 1
				FROM agent_control_task_records AS active_task
				WHERE active_task.workflow = ?
				  AND active_task.task_id = team_run_path_claims.task_id
				  AND active_task.team_id = team_run_path_claims.run_id
				  AND active_task.status IN (?, ?)
			)
		`, teamID, formatTime(now), agentcontrol.WorkflowSpawnTeam,
			string(TaskStatusRunning), string(TaskStatusReclaimPending)); err != nil {
			return fmt.Errorf("delete expired path claims: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM team_run_path_claims
			WHERE task_id = ? AND run_id = ?
		`, taskID, teamID); err != nil {
			return fmt.Errorf("delete existing task path claims: %w", err)
		}

		existingClaims, err := listPathClaimsTx(ctx, tx, teamID, now)
		if err != nil {
			return err
		}
		if hasPathClaimConflict(existingClaims, workspaceRoot, requestedReads, requestedWrites) {
			return nil
		}

		query := `
			UPDATE agent_control_task_records
			SET status = ?, assignee = ?, session_id = ?, agent_path = ?, lease_until = ?, version = version + 1,
				attempt = attempt + 1, fencing_token = lower(hex(randomblob(16))), updated_at = ?
			WHERE workflow = ? AND task_id = ? AND team_id = ? AND status = ?
		`
		args := []interface{}{
			string(TaskStatusRunning),
			assignee,
			nullablePlainString(sessionID),
			nullablePlainString(agentPath),
			formatTime(leaseUntil),
			formatTime(now),
			agentcontrol.WorkflowSpawnTeam,
			taskID,
			teamID,
			string(TaskStatusReady),
		}
		if task.Version > 0 {
			query += " AND version = ?"
			args = append(args, task.Version)
		}
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("claim agent control task with path claims: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return nil
		}
		claimed = true

		if _, err := tx.ExecContext(ctx, `
			UPDATE team_run_workers SET state = ?, updated_at = ? WHERE id = ? AND run_id = ?
		`, string(RunWorkerStateBusy), formatTime(now), assignee, teamID); err != nil {
			return fmt.Errorf("update teammate state: %w", err)
		}

		claims := buildPathClaims(teamID, taskID, assignee, requestedReads, requestedWrites, leaseUntil)
		for _, claim := range claims {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO team_run_path_claims (
					id, run_id, task_id, owner_agent_id, path, mode, lease_until
				) VALUES (?, ?, ?, ?, ?, ?, ?)
			`, claim.ID, claim.TeamID, claim.TaskID, claim.OwnerAgentID, claim.Path, string(claim.Mode), formatTime(claim.LeaseUntil)); err != nil {
				return fmt.Errorf("insert path claim: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if claimed {
		_ = s.appendTaskSignal(ctx, TaskSignal{
			TeamID: teamID,
			TaskID: taskID,
			Kind:   TaskSignalTaskClaimed,
			Status: TaskStatusRunning,
		})
	}
	return claimed, nil
}

// RenewTaskLease extends a running task lease.
func (s *SQLiteStore) RenewTaskLease(ctx context.Context, id string, leaseUntil time.Time) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET lease_until = ?, updated_at = ?
			WHERE workflow = ? AND task_id = ?
		`, formatTime(leaseUntil), formatTime(now), agentcontrol.WorkflowSpawnTeam, id)
		if err != nil {
			return fmt.Errorf("renew agent control task lease: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return nil
		}
		changed = true
		return nil
	}); err != nil {
		return err
	}
	if changed {
		_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskLeaseRenewed, TaskStatusRunning)
	}
	return nil
}

// ReleaseTask releases a task lease and updates its status.
func (s *SQLiteStore) ReleaseTask(ctx context.Context, id string, status TaskStatus) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	now := time.Now().UTC()
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET status = ?, assignee = NULL, session_id = NULL, agent_path = NULL, lease_until = NULL, fencing_token = '', updated_at = ?
			WHERE workflow = ? AND task_id = ?
		`, string(status), formatTime(now), agentcontrol.WorkflowSpawnTeam, id)
		if err != nil {
			return fmt.Errorf("release agent control task: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return nil
		}
		changed = true
		return nil
	}); err != nil {
		return err
	}
	if changed {
		_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskReleased, status)
	}
	return nil
}

// BlockTask marks a task as blocked while preserving ownership context.
func (s *SQLiteStore) BlockTask(ctx context.Context, id string, summary string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("task id is required")
	}
	now := time.Now().UTC()
	summary = strings.TrimSpace(summary)
	changed := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET status = ?, summary = ?, lease_until = NULL, version = version + 1, updated_at = ?
			WHERE workflow = ? AND task_id = ?
		`, string(TaskStatusBlocked), summary, formatTime(now), agentcontrol.WorkflowSpawnTeam, id)
		if err != nil {
			return fmt.Errorf("block agent control task: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return nil
		}
		changed = true
		return nil
	}); err != nil {
		return err
	}
	if changed {
		_ = s.appendTaskSignalForTask(ctx, id, TaskSignalTaskBlocked, TaskStatusBlocked)
	}
	return nil
}

func (s *SQLiteStore) refreshAgentControlTaskAssigneeProjection(ctx context.Context, teamID, assignee string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	teamID = strings.TrimSpace(teamID)
	assignee = strings.TrimSpace(assignee)
	if teamID == "" || assignee == "" {
		return nil
	}
	records, err := s.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
		Assignee: assignee,
	})
	if err != nil {
		return err
	}
	for _, record := range records {
		task, err := s.GetTask(ctx, record.ID)
		if err != nil {
			return err
		}
		if task == nil {
			continue
		}
		var mate *RunWorker
		if assignee := taskAssigneeID(*task); assignee != "" {
			if teammate, err := s.GetRunWorker(ctx, assignee); err == nil && teammate != nil {
				mate = teammate
			} else if err != nil {
				return err
			}
		}
		if err := s.upsertAgentControlTaskRecordValue(ctx, *task, AgentControlTaskRecord(*task, mate)); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLiteStore) upsertAgentControlTaskRecordValue(ctx context.Context, task Task, record agentcontrol.TaskRecord) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if task.Status == "" {
		task.Status = TaskStatusPending
	}
	if task.Version == 0 {
		task.Version = 1
	}
	record = record.Normalize()
	if record.ID == "" {
		return nil
	}
	if record.Workflow == "" {
		record.Workflow = agentcontrol.WorkflowSpawnTeam
	}
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		return s.insertAgentControlTaskRecordTx(ctx, tx, task, record, true)
	})
}

func (s *SQLiteStore) insertAgentControlTaskRecordTx(ctx context.Context, tx *sql.Tx, task Task, record agentcontrol.TaskRecord, upsert bool) error {
	// Only Start can introduce a best-effort task from a validated frozen Plan.
	task.BestEffort = false
	return s.insertProjectedTaskRecordTx(ctx, tx, task, record, upsert)
}

func (s *SQLiteStore) insertProjectedTaskRecordTx(ctx context.Context, tx *sql.Tx, task Task, record agentcontrol.TaskRecord, upsert bool) error {
	record = record.Normalize()
	if record.ID == "" {
		return nil
	}
	inputsJSON, err := encodeStringSlice(task.Inputs)
	if err != nil {
		return err
	}
	readJSON, err := encodeStringSlice(task.ReadPaths)
	if err != nil {
		return err
	}
	writeJSON, err := encodeStringSlice(task.WritePaths)
	if err != nil {
		return err
	}
	deliverableJSON, err := encodeStringSlice(task.Deliverables)
	if err != nil {
		return err
	}
	if task.Status == "" {
		task.Status = TaskStatusPending
	}
	if task.Version == 0 {
		task.Version = 1
	}
	if task.CreatedAt.IsZero() {
		task.CreatedAt = time.Now().UTC()
	}
	if task.UpdatedAt.IsZero() {
		task.UpdatedAt = task.CreatedAt
	}
	query := `
		INSERT INTO agent_control_task_records (
			workflow, task_id, team_id, parent_task_id, assignee, session_id, agent_path,
			title, goal, difficulty, difficulty_rationale, task_type, task_subject, inputs_json, summary, status, priority, lease_until, retry_count,
			read_paths_json, write_paths_json, deliverables_json, result_ref, version, attempt, fencing_token, created_at, updated_at, best_effort
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	// Dependency policy is frozen on insert. A legacy update must neither
	// downgrade a required task nor erase the flag on a projected optional one.
	if upsert {
		query += `
		ON CONFLICT(workflow, task_id) DO UPDATE SET
			team_id = excluded.team_id,
			parent_task_id = excluded.parent_task_id,
			assignee = excluded.assignee,
			session_id = excluded.session_id,
			agent_path = excluded.agent_path,
			title = excluded.title,
			goal = excluded.goal,
			difficulty = excluded.difficulty,
			difficulty_rationale = excluded.difficulty_rationale,
			task_type = excluded.task_type,
			task_subject = excluded.task_subject,
			inputs_json = excluded.inputs_json,
			summary = excluded.summary,
			status = excluded.status,
			priority = excluded.priority,
			lease_until = excluded.lease_until,
			retry_count = excluded.retry_count,
			read_paths_json = excluded.read_paths_json,
			write_paths_json = excluded.write_paths_json,
			deliverables_json = excluded.deliverables_json,
			result_ref = excluded.result_ref,
			version = excluded.version,
			attempt = excluded.attempt,
			fencing_token = excluded.fencing_token,
			updated_at = excluded.updated_at
	`
	}
	_, err = tx.ExecContext(ctx, query,
		record.Workflow,
		record.ID,
		record.TeamID,
		nullableString(task.ParentTaskID),
		nullableString(task.Assignee),
		nullablePlainString(record.SessionID),
		nullablePlainString(record.Path),
		task.Title,
		task.Goal,
		task.Difficulty,
		task.DifficultyRationale,
		task.TaskType,
		task.TaskSubject,
		inputsJSON,
		task.Summary,
		string(task.Status),
		task.Priority,
		nullableTime(task.LeaseUntil),
		task.RetryCount,
		readJSON,
		writeJSON,
		deliverableJSON,
		nullableString(task.ResultRef),
		task.Version,
		task.Attempt,
		task.FencingToken,
		formatTime(task.CreatedAt),
		formatTime(task.UpdatedAt),
		task.BestEffort && task.TaskType != "review_gate" && task.TaskType != "gate_fix",
	)
	if err != nil {
		return fmt.Errorf("upsert agent control task record: %w", err)
	}
	return nil
}

func (s *SQLiteStore) agentControlTaskRecordForTask(ctx context.Context, task Task) (agentcontrol.TaskRecord, error) {
	var mate *RunWorker
	if assignee := taskAssigneeID(task); assignee != "" {
		record, err := s.GetRunWorker(ctx, assignee)
		if err != nil {
			return agentcontrol.TaskRecord{}, err
		}
		mate = record
	}
	return AgentControlTaskRecord(task, mate), nil
}

func agentControlTaskAssigneeProjection(teamID, assignee string, teammate *RunWorker) (string, string) {
	teamID = strings.TrimSpace(teamID)
	assignee = strings.TrimSpace(assignee)
	if teammate != nil {
		sessionID := strings.TrimSpace(teammate.SessionID)
		return sessionID, agentcontrol.TeamTeammatePath(teamID, teammate.ID, teammate.Name, teammate.SessionID)
	}
	if assignee == "" {
		return "", ""
	}
	return "", agentcontrol.TeamTeammatePath(teamID, assignee, "", "")
}

// AddTaskDependency registers a dependency edge.
func (s *SQLiteStore) AddTaskDependency(ctx context.Context, taskID, dependsOnID string) error {
	return s.CreateAgentControlTaskDependencyRecord(ctx, "", taskID, dependsOnID)
}

// CreateAgentControlTaskDependencyRecord inserts a dependency edge through the
// AgentControl task graph. Legacy team_task_dependencies is migration-only.
func (s *SQLiteStore) CreateAgentControlTaskDependencyRecord(ctx context.Context, teamID, taskID, dependsOnID string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	teamID = strings.TrimSpace(teamID)
	taskID = strings.TrimSpace(taskID)
	dependsOnID = strings.TrimSpace(dependsOnID)
	if taskID == "" || dependsOnID == "" {
		return fmt.Errorf("task dependency ids are required")
	}
	if teamID == "" {
		task, err := s.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		if task != nil {
			teamID = strings.TrimSpace(task.TeamID)
		}
	}
	if teamID == "" {
		return fmt.Errorf("team id is required")
	}
	dependencyID := "dep_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	createdAt := time.Now().UTC()
	created := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			INSERT INTO agent_control_task_dependencies (
				workflow, dependency_id, team_id, task_id, depends_on_id, created_at
			) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(workflow, task_id, depends_on_id) DO NOTHING
		`, agentcontrol.WorkflowSpawnTeam, dependencyID, teamID, taskID, dependsOnID, formatTime(createdAt))
		if err != nil {
			return fmt.Errorf("insert agent control task dependency: %w", err)
		}
		if affected, _ := result.RowsAffected(); affected > 0 {
			created = true
		} else {
			row := tx.QueryRowContext(ctx, `
				SELECT dependency_id, created_at
				FROM agent_control_task_dependencies
				WHERE workflow = ? AND task_id = ? AND depends_on_id = ?
			`, agentcontrol.WorkflowSpawnTeam, taskID, dependsOnID)
			var createdRaw string
			if err := row.Scan(&dependencyID, &createdRaw); err != nil {
				return fmt.Errorf("load agent control task dependency: %w", err)
			}
			createdAt = parseTime(createdRaw)
		}
		return nil
	}); err != nil {
		return err
	}
	if created {
		_ = s.appendTaskDependencyCreatedEvent(ctx, dependencyID, taskID, dependsOnID)
	}
	return nil
}

func (s *SQLiteStore) appendTaskDependencyCreatedEvent(ctx context.Context, dependencyID, taskID, dependsOnID string) error {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task == nil || strings.TrimSpace(task.TeamID) == "" {
		return nil
	}
	payload := map[string]interface{}{
		"dependency_id": dependencyID,
		"task_id":       strings.TrimSpace(taskID),
		"depends_on_id": strings.TrimSpace(dependsOnID),
		"team_id":       strings.TrimSpace(task.TeamID),
	}
	if dependsOn, err := s.GetTask(ctx, dependsOnID); err == nil && dependsOn != nil {
		payload["depends_on_team_id"] = strings.TrimSpace(dependsOn.TeamID)
	}
	_, err = s.AppendTeamEvent(ctx, TeamEvent{
		Type:      TaskDependencyCreatedEvent,
		TeamID:    strings.TrimSpace(task.TeamID),
		Payload:   payload,
		Timestamp: time.Now().UTC(),
	})
	return err
}

// ListTaskDependencies returns dependency ids for a task.
func (s *SQLiteStore) ListTaskDependencies(ctx context.Context, taskID string) ([]string, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT depends_on_id
		FROM agent_control_task_dependencies
		WHERE workflow = ? AND task_id = ?
		ORDER BY created_at ASC, depends_on_id ASC
	`, agentcontrol.WorkflowSpawnTeam, taskID)
	if err != nil {
		return nil, fmt.Errorf("list dependencies: %w", err)
	}
	defer rows.Close()
	deps := make([]string, 0)
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			return nil, fmt.Errorf("scan dependency: %w", err)
		}
		deps = append(deps, dep)
	}
	return deps, rows.Err()
}

// ListTaskDependents returns task ids that depend on the given task.
func (s *SQLiteStore) ListTaskDependents(ctx context.Context, taskID string) ([]string, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT task_id
		FROM agent_control_task_dependencies
		WHERE workflow = ? AND depends_on_id = ?
		ORDER BY created_at ASC, task_id ASC
	`, agentcontrol.WorkflowSpawnTeam, taskID)
	if err != nil {
		return nil, fmt.Errorf("list dependents: %w", err)
	}
	defer rows.Close()
	dependents := make([]string, 0)
	for rows.Next() {
		var dependent string
		if err := rows.Scan(&dependent); err != nil {
			return nil, fmt.Errorf("scan dependent: %w", err)
		}
		dependents = append(dependents, dependent)
	}
	return dependents, rows.Err()
}

// ListTaskDependencyRecords returns full dependency edge records.
func (s *SQLiteStore) ListTaskDependencyRecords(ctx context.Context, filter TaskDependencyFilter) ([]TaskDependency, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	taskID := strings.TrimSpace(filter.TaskID)
	dependsOnID := strings.TrimSpace(filter.DependsOnID)
	if taskID == "" && dependsOnID == "" {
		return nil, fmt.Errorf("task_id or depends_on_id is required")
	}
	clauses := []string{"workflow = ?"}
	args := []interface{}{agentcontrol.WorkflowSpawnTeam}
	if taskID != "" {
		clauses = append(clauses, "task_id = ?")
		args = append(args, taskID)
	}
	if dependsOnID != "" {
		clauses = append(clauses, "depends_on_id = ?")
		args = append(args, dependsOnID)
	}
	query := `
		SELECT dependency_id, task_id, depends_on_id, created_at
		FROM agent_control_task_dependencies
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY created_at ASC, task_id ASC, depends_on_id ASC
	`
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list dependency records: %w", err)
	}
	defer rows.Close()
	records := make([]TaskDependency, 0)
	for rows.Next() {
		var record TaskDependency
		var createdAt string
		if err := rows.Scan(&record.ID, &record.TaskID, &record.DependsOnID, &createdAt); err != nil {
			return nil, fmt.Errorf("scan dependency record: %w", err)
		}
		record.CreatedAt = parseTime(createdAt)
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if filter.IncludeDependents && taskID != "" {
		dependentRecords, err := s.ListTaskDependencyRecords(ctx, TaskDependencyFilter{DependsOnID: taskID})
		if err != nil {
			return nil, err
		}
		records = appendUniqueTaskDependencies(records, dependentRecords...)
	}
	return records, nil
}

func appendUniqueTaskDependencies(records []TaskDependency, extra ...TaskDependency) []TaskDependency {
	seen := make(map[string]struct{}, len(records)+len(extra))
	for _, record := range records {
		key := strings.ToLower(strings.TrimSpace(record.TaskID)) + "\x00" + strings.ToLower(strings.TrimSpace(record.DependsOnID))
		seen[key] = struct{}{}
	}
	for _, record := range extra {
		key := strings.ToLower(strings.TrimSpace(record.TaskID)) + "\x00" + strings.ToLower(strings.TrimSpace(record.DependsOnID))
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		records = append(records, record)
	}
	return records
}

// ListTaskGraphEvents returns task-related events from the AgentControl task
// graph mirror using a store-global cursor while preserving each team's event
// sequence separately.
func (s *SQLiteStore) ListTaskGraphEvents(ctx context.Context, filter TaskGraphEventFilter) ([]TaskGraphEvent, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	afterSeq := filter.AfterSeq
	if afterSeq < 0 {
		afterSeq = 0
	}
	workflow := strings.TrimSpace(filter.Workflow)
	if workflow == "" {
		workflow = "spawn_team"
	}
	clauses := []string{"id > ?", "workflow = ?"}
	args := []interface{}{afterSeq, workflow}
	if teamID := strings.TrimSpace(filter.TeamID); teamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, teamID)
	}
	clauses = append(clauses, "type LIKE ?")
	args = append(args, "task.%")
	eventType := strings.TrimSpace(filter.EventType)
	if eventType != "" && strings.Contains(eventType, "*") {
		clauses = append(clauses, "type LIKE ?")
		args = append(args, strings.ReplaceAll(eventType, "*", "%"))
	} else if eventType != "" {
		clauses = append(clauses, "type = ?")
		args = append(args, eventType)
	}

	query := `
		SELECT id, workflow, team_id, team_seq, type, payload_json, created_at
		FROM agent_control_task_graph_events
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY id ASC
	`
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list task graph events: %w", err)
	}
	defer rows.Close()

	events := make([]TaskGraphEvent, 0)
	for rows.Next() {
		var (
			event      TaskGraphEvent
			payloadRaw string
			createdRaw string
		)
		if err := rows.Scan(&event.Seq, &event.Workflow, &event.TeamID, &event.TeamSeq, &event.Type, &payloadRaw, &createdRaw); err != nil {
			return nil, fmt.Errorf("scan task graph event: %w", err)
		}
		event.Payload = decodeMetadata(payloadRaw)
		event.CreatedAt = parseTime(createdRaw)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// ListAgentControlTaskRecords reads the AgentControl task graph table.
func (s *SQLiteStore) ListAgentControlTaskRecords(ctx context.Context, filter agentcontrol.TaskFilter) ([]agentcontrol.TaskRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	workflow := strings.TrimSpace(filter.Workflow)
	if workflow == "" {
		workflow = agentcontrol.WorkflowSpawnTeam
	}
	if workflow != agentcontrol.WorkflowSpawnTeam {
		return nil, nil
	}
	clauses := []string{"workflow = ?"}
	args := []interface{}{workflow}
	if teamID := strings.TrimSpace(filter.TeamID); teamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, teamID)
	}
	if assignee := strings.TrimSpace(filter.Assignee); assignee != "" {
		clauses = append(clauses, "assignee = ?")
		args = append(args, assignee)
	}
	if pathPrefix := strings.TrimRight(strings.TrimSpace(filter.PathPrefix), "/"); pathPrefix != "" {
		clauses = append(clauses, "(agent_path = ? OR agent_path LIKE ?)")
		args = append(args, pathPrefix, pathPrefix+"/%")
	}
	if len(filter.Status) > 0 {
		placeholders := make([]string, 0, len(filter.Status))
		for _, status := range filter.Status {
			status = strings.TrimSpace(status)
			if status == "" {
				continue
			}
			placeholders = append(placeholders, "?")
			args = append(args, status)
		}
		if len(placeholders) > 0 {
			clauses = append(clauses, fmt.Sprintf("status IN (%s)", strings.Join(placeholders, ",")))
		}
	}
	query := `
		SELECT task_id, workflow, team_id, parent_task_id, assignee, session_id, agent_path,
			title, summary, difficulty, difficulty_rationale, task_type, task_subject, best_effort,
			route_provider, route_model, route_reasoning_effort, route_source, route_warnings_json,
			fallback_used, fallback_reason, route_resolved_at, route_attempt, attempt, fencing_token,
			status, priority, created_at, updated_at
		FROM agent_control_task_records
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY priority DESC, created_at ASC, task_id ASC
	`
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list agent control task records: %w", err)
	}
	defer rows.Close()

	records := make([]agentcontrol.TaskRecord, 0)
	for rows.Next() {
		record, err := scanAgentControlTaskRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("scan agent control task record: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

func (s *SQLiteStore) getAgentControlTaskRecord(ctx context.Context, workflow, taskID string) (*agentcontrol.TaskRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	workflow = strings.TrimSpace(workflow)
	if workflow == "" {
		workflow = agentcontrol.WorkflowSpawnTeam
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, `
		SELECT task_id, workflow, team_id, parent_task_id, assignee, session_id, agent_path,
			title, summary, difficulty, difficulty_rationale, task_type, task_subject, best_effort,
			route_provider, route_model, route_reasoning_effort, route_source, route_warnings_json,
			fallback_used, fallback_reason, route_resolved_at, route_attempt, attempt, fencing_token,
			status, priority, created_at, updated_at
		FROM agent_control_task_records
		WHERE workflow = ? AND task_id = ?
	`, workflow, strings.TrimSpace(taskID))
	record, err := scanAgentControlTaskRecord(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load agent control task record: %w", err)
	}
	return &record, nil
}

func scanAgentControlTaskRecord(row taskRowScanner) (agentcontrol.TaskRecord, error) {
	var (
		record             agentcontrol.TaskRecord
		parentRaw          sql.NullString
		assigneeRaw        sql.NullString
		sessionRaw         sql.NullString
		pathRaw            sql.NullString
		titleRaw           sql.NullString
		summaryRaw         sql.NullString
		statusRaw          sql.NullString
		routeResolvedAtRaw sql.NullString
		routeWarningsRaw   string
		fallbackUsedRaw    int
		createdAtRaw       string
		updatedAtRaw       string
	)
	if err := row.Scan(
		&record.ID,
		&record.Workflow,
		&record.TeamID,
		&parentRaw,
		&assigneeRaw,
		&sessionRaw,
		&pathRaw,
		&titleRaw,
		&summaryRaw,
		&record.Difficulty,
		&record.DifficultyRationale,
		&record.TaskType,
		&record.TaskSubject,
		&record.BestEffort,
		&record.RouteProvider,
		&record.RouteModel,
		&record.RouteReasoningEffort,
		&record.RouteSource,
		&routeWarningsRaw,
		&fallbackUsedRaw,
		&record.FallbackReason,
		&routeResolvedAtRaw,
		&record.RouteAttempt,
		&record.Attempt,
		&record.FencingToken,
		&statusRaw,
		&record.Priority,
		&createdAtRaw,
		&updatedAtRaw,
	); err != nil {
		return agentcontrol.TaskRecord{}, err
	}
	if parentRaw.Valid {
		record.ParentTaskID = parentRaw.String
	}
	if assigneeRaw.Valid {
		record.Assignee = assigneeRaw.String
	}
	if sessionRaw.Valid {
		record.SessionID = sessionRaw.String
	}
	if pathRaw.Valid {
		record.Path = pathRaw.String
	}
	if titleRaw.Valid {
		record.Title = titleRaw.String
	}
	if summaryRaw.Valid {
		record.Summary = summaryRaw.String
	}
	if statusRaw.Valid {
		record.Status = statusRaw.String
	}
	if routeResolvedAtRaw.Valid {
		record.RouteResolvedAt = parseTime(routeResolvedAtRaw.String)
	}
	record.RouteWarnings = decodeStringSlice(routeWarningsRaw)
	record.FallbackUsed = fallbackUsedRaw != 0
	record.CreatedAt = parseTime(createdAtRaw)
	record.UpdatedAt = parseTime(updatedAtRaw)
	return record.Normalize(), nil
}

// InsertMail inserts a mailbox message.
func (s *SQLiteStore) InsertMail(ctx context.Context, message MailMessage) (string, error) {
	if s == nil {
		return "", fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return "", err
	}
	message.TeamID = strings.TrimSpace(message.TeamID)
	if message.TeamID == "" {
		return "", fmt.Errorf("team id is required")
	}
	if message.ID == "" {
		message.ID = "mail_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now().UTC()
	}
	if id, ok, err := s.insertMailSameTx(ctx, message); ok {
		return id, err
	}
	var globalPrimaryUsed bool
	var err error
	message, globalPrimaryUsed, err = s.appendPrimaryGlobalMailboxRecord(ctx, message)
	if err != nil {
		return "", err
	}
	metadataJSON, err := encodeMetadata(message.Metadata)
	if err != nil {
		return "", err
	}
	controlMessage := message
	controlMessage.ControlSeq = 0
	wakeEvent := agentcontrol.WakeEvent{}
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		seq, err := nextAgentControlMailboxTeamSeqTx(ctx, tx, message.TeamID)
		if err != nil {
			return err
		}
		message.Seq = seq
		result, err := tx.ExecContext(ctx, `
			INSERT INTO agent_control_mailbox_records (
				scope, global_seq, workflow, session_id, session_mailbox_seq, team_id, team_seq, message_id, from_agent, to_agent, task_id,
				kind, body, metadata_json, created_at, acked_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, agentcontrol.MailboxScopeTeam, message.GlobalSeq, agentcontrol.WorkflowSpawnTeam, nil, 0, message.TeamID, message.Seq, message.ID,
			message.FromAgent, message.ToAgent, nullableString(message.TaskID), message.Kind, message.Body, metadataJSON,
			formatTime(message.CreatedAt), nullableTime(message.AckedAt))
		if err != nil {
			return fmt.Errorf("insert agent control mailbox record: %w", err)
		}
		recordSeq, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("agent control mailbox record id: %w", err)
		}
		result, err = tx.ExecContext(ctx, `
			INSERT INTO agent_control_wake_events (
				workflow, kind, team_id, team_seq, message_id, from_agent, to_agent, task_id, event_kind, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, agentcontrol.WorkflowSpawnTeam, agentcontrol.WakeKindMailbox, message.TeamID, message.Seq, message.ID, message.FromAgent, message.ToAgent, nullableString(message.TaskID), message.Kind, formatTime(message.CreatedAt))
		if err != nil {
			return fmt.Errorf("insert agent control wake event: %w", err)
		}
		wakeSeq, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("agent control wake event id: %w", err)
		}
		taskID := ""
		if message.TaskID != nil {
			taskID = strings.TrimSpace(*message.TaskID)
		}
		wakeEvent = agentcontrol.WakeEvent{
			Seq:       wakeSeq,
			Workflow:  agentcontrol.WorkflowSpawnTeam,
			Kind:      agentcontrol.WakeKindMailbox,
			TeamID:    message.TeamID,
			TeamSeq:   message.Seq,
			MessageID: message.ID,
			TaskID:    taskID,
			EventKind: message.Kind,
			FromAgent: message.FromAgent,
			ToAgent:   message.ToAgent,
			CreatedAt: message.CreatedAt,
		}.Normalize()
		controlMessage = message
		controlMessage.ControlSeq = recordSeq
		return nil
	}); err != nil {
		return "", err
	}
	if globalPrimaryUsed {
		if refreshed, _, err := s.appendPrimaryGlobalMailboxRecord(ctx, controlMessage); err != nil {
			return "", err
		} else if refreshed.GlobalSeq > 0 {
			message.GlobalSeq = refreshed.GlobalSeq
			controlMessage.GlobalSeq = refreshed.GlobalSeq
		}
	} else if globalSeq, _ := s.appendGlobalMailboxRecord(ctx, controlMessage); globalSeq > 0 {
		message.GlobalSeq = globalSeq
		controlMessage.GlobalSeq = globalSeq
	}
	s.notifyMailboxWatchers(message)
	s.notifyAgentControlWakeWatchers(wakeEvent)
	return message.ID, nil
}

func (s *SQLiteStore) insertMailSameTx(ctx context.Context, message MailMessage) (string, bool, error) {
	if s == nil {
		return "", false, nil
	}
	if err := s.ensure(); err != nil {
		return "", false, err
	}
	s.globalMailboxWriterMu.RLock()
	writer := s.globalMailboxWriter
	s.globalMailboxWriterMu.RUnlock()
	txWriter, ok := writer.(agentcontrol.GlobalMailboxSQLiteTxWriter)
	if !ok || txWriter == nil {
		return "", false, nil
	}
	if _, ok := txWriter.GlobalMailboxAttachDSN(); !ok {
		return "", false, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return "", false, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", false, nil
	}
	defer conn.Close()
	txWriter, schema, detach, attached, err := agentcontrol.AttachGlobalMailboxSQLiteTx(ctx, conn, writer)
	if err != nil || !attached {
		return "", false, nil
	}
	defer detach()

	metadataJSON, err := encodeMetadata(message.Metadata)
	if err != nil {
		return "", true, err
	}
	controlMessage := message
	controlMessage.ControlSeq = 0
	wakeEvent := agentcontrol.WakeEvent{}
	tx, err := conn.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return "", true, fmt.Errorf("begin insert mail tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	appended, err := txWriter.AppendPrimaryGlobalMailboxRecordTx(ctx, tx, schema, AgentControlMailboxRecord(message))
	if err != nil {
		return "", true, fmt.Errorf("append primary global team mailbox record: %w", err)
	}
	if appended.GlobalSeq > 0 {
		message.GlobalSeq = appended.GlobalSeq
	}
	if strings.TrimSpace(appended.MessageID) != "" {
		message.ID = appended.MessageID
	}
	seq, err := nextAgentControlMailboxTeamSeqTx(ctx, tx, message.TeamID)
	if err != nil {
		return "", true, err
	}
	message.Seq = seq
	result, err := tx.ExecContext(ctx, `
		INSERT INTO agent_control_mailbox_records (
			scope, global_seq, workflow, session_id, session_mailbox_seq, team_id, team_seq, message_id, from_agent, to_agent, task_id,
			kind, body, metadata_json, created_at, acked_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, agentcontrol.MailboxScopeTeam, message.GlobalSeq, agentcontrol.WorkflowSpawnTeam, nil, 0, message.TeamID, message.Seq, message.ID,
		message.FromAgent, message.ToAgent, nullableString(message.TaskID), message.Kind, message.Body, metadataJSON,
		formatTime(message.CreatedAt), nullableTime(message.AckedAt))
	if err != nil {
		return "", true, fmt.Errorf("insert agent control mailbox record: %w", err)
	}
	recordSeq, err := result.LastInsertId()
	if err != nil {
		return "", true, fmt.Errorf("agent control mailbox record id: %w", err)
	}
	result, err = tx.ExecContext(ctx, `
		INSERT INTO agent_control_wake_events (
			workflow, kind, team_id, team_seq, message_id, from_agent, to_agent, task_id, event_kind, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, agentcontrol.WorkflowSpawnTeam, agentcontrol.WakeKindMailbox, message.TeamID, message.Seq, message.ID, message.FromAgent, message.ToAgent, nullableString(message.TaskID), message.Kind, formatTime(message.CreatedAt))
	if err != nil {
		return "", true, fmt.Errorf("insert agent control wake event: %w", err)
	}
	wakeSeq, err := result.LastInsertId()
	if err != nil {
		return "", true, fmt.Errorf("agent control wake event id: %w", err)
	}
	taskID := ""
	if message.TaskID != nil {
		taskID = strings.TrimSpace(*message.TaskID)
	}
	wakeEvent = agentcontrol.WakeEvent{
		Seq:       wakeSeq,
		Workflow:  agentcontrol.WorkflowSpawnTeam,
		Kind:      agentcontrol.WakeKindMailbox,
		TeamID:    message.TeamID,
		TeamSeq:   message.Seq,
		MessageID: message.ID,
		TaskID:    taskID,
		EventKind: message.Kind,
		FromAgent: message.FromAgent,
		ToAgent:   message.ToAgent,
		CreatedAt: message.CreatedAt,
	}.Normalize()
	controlMessage = message
	controlMessage.ControlSeq = recordSeq
	refreshed, err := txWriter.AppendPrimaryGlobalMailboxRecordTx(ctx, tx, schema, AgentControlMailboxRecord(controlMessage))
	if err != nil {
		return "", true, fmt.Errorf("refresh primary global team mailbox record: %w", err)
	}
	if refreshed.GlobalSeq > 0 {
		appended = refreshed
		message.GlobalSeq = refreshed.GlobalSeq
		controlMessage.GlobalSeq = refreshed.GlobalSeq
	}
	if err := tx.Commit(); err != nil {
		return "", true, fmt.Errorf("commit insert mail tx: %w", err)
	}
	committed = true

	if notifier, ok := txWriter.(agentcontrol.GlobalMailboxWakeNotifier); ok {
		notifier.NotifyGlobalMailboxWake(appended)
	}
	s.notifyMailboxWatchers(message)
	s.notifyAgentControlWakeWatchers(wakeEvent)
	return message.ID, true, nil
}

func (s *SQLiteStore) appendGlobalMailboxRecord(ctx context.Context, message MailMessage) (int64, error) {
	if s == nil || message.ControlSeq <= 0 {
		return 0, nil
	}
	s.globalMailboxWriterMu.RLock()
	writer := s.globalMailboxWriter
	s.globalMailboxWriterMu.RUnlock()
	if writer == nil {
		return 0, nil
	}
	record := AgentControlMailboxRecord(message)
	record.Seq = message.ControlSeq
	record.SourceSeq = message.ControlSeq
	globalSeq, err := writer.AppendGlobalMailboxRecord(ctx, agentcontrol.MailboxSourceTeams, record)
	if err != nil {
		return 0, fmt.Errorf("append global team mailbox record: %w", err)
	}
	if globalSeq > 0 {
		if err := s.updateTeamMailboxGlobalSeq(ctx, message.ControlSeq, globalSeq); err != nil {
			return globalSeq, err
		}
	}
	return globalSeq, nil
}

func (s *SQLiteStore) appendPrimaryGlobalMailboxRecord(ctx context.Context, message MailMessage) (MailMessage, bool, error) {
	if s == nil {
		return message, false, nil
	}
	s.globalMailboxWriterMu.RLock()
	writer := s.globalMailboxWriter
	s.globalMailboxWriterMu.RUnlock()
	primary, ok := writer.(agentcontrol.GlobalMailboxPrimaryWriter)
	if !ok || primary == nil {
		return message, false, nil
	}
	record := AgentControlMailboxRecord(message)
	appended, err := primary.AppendPrimaryGlobalMailboxRecord(ctx, record)
	if err != nil {
		return message, false, fmt.Errorf("append primary global team mailbox record: %w", err)
	}
	if appended.GlobalSeq > 0 {
		message.GlobalSeq = appended.GlobalSeq
	}
	if strings.TrimSpace(appended.MessageID) != "" {
		message.ID = appended.MessageID
	}
	return message, true, nil
}

func (s *SQLiteStore) updateTeamMailboxGlobalSeq(ctx context.Context, controlSeq int64, globalSeq int64) error {
	if s == nil {
		return nil
	}
	if controlSeq <= 0 || globalSeq <= 0 {
		return nil
	}
	if err := s.ensure(); err != nil {
		return err
	}
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE agent_control_mailbox_records
			SET global_seq = ?
			WHERE scope = ? AND id = ?
		`, globalSeq, agentcontrol.MailboxScopeTeam, controlSeq)
		if err != nil {
			return fmt.Errorf("update team mailbox global sequence: %w", err)
		}
		return nil
	})
}

// RepairAgentControlMailboxProjection materializes local AgentControl mailbox
// rows that are missing a global registry backlink, then records the returned
// global sequence on each repaired local row.
func (s *SQLiteStore) RepairAgentControlMailboxProjection(ctx context.Context, filter agentcontrol.MailboxRecordFilter) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if !s.Opened() && !s.durableFileExists() {
		// Bootstrap reconcile must not create an empty team store on new chats.
		return 0, nil
	}
	if err := s.ensure(); err != nil {
		return 0, err
	}
	s.globalMailboxWriterMu.RLock()
	writer := s.globalMailboxWriter
	s.globalMailboxWriterMu.RUnlock()
	if writer == nil {
		return 0, nil
	}
	records, err := s.listUnprojectedTeamMailboxRecords(ctx, filter)
	if err != nil {
		return 0, err
	}
	var repaired int64
	for _, record := range records {
		record.SourceSeq = record.Seq
		globalSeq, err := writer.AppendGlobalMailboxRecord(ctx, agentcontrol.MailboxSourceTeams, record)
		if err != nil {
			return repaired, fmt.Errorf("repair global team mailbox record: %w", err)
		}
		if globalSeq <= 0 {
			continue
		}
		if err := s.updateTeamMailboxGlobalSeq(ctx, record.Seq, globalSeq); err != nil {
			return repaired, err
		}
		repaired++
	}
	return repaired, nil
}

func (s *SQLiteStore) listUnprojectedTeamMailboxRecords(ctx context.Context, filter agentcontrol.MailboxRecordFilter) ([]agentcontrol.MailboxRecord, error) {
	filter = filter.Normalize()
	if filter.Scope != "" && filter.Scope != agentcontrol.MailboxScopeTeam {
		return nil, nil
	}
	workflow := normalizeAgentControlTaskWorkflow(filter.Workflow)
	if workflow != agentcontrol.WorkflowSpawnTeam {
		return nil, nil
	}
	clauses := []string{"scope = ?", "workflow = ?", "global_seq = 0"}
	args := []interface{}{agentcontrol.MailboxScopeTeam, workflow}
	if filter.TeamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	if filter.AfterSeq > 0 {
		clauses = append(clauses, "id > ?")
		args = append(args, filter.AfterSeq)
	}
	query := `
		SELECT id, global_seq, workflow, scope, session_id, session_mailbox_seq, team_id, team_seq, message_id,
			from_agent, to_agent, task_id, kind, body, metadata_json, created_at, acked_at
		FROM agent_control_mailbox_records
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY id ASC
	`
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list unprojected team mailbox records: %w", err)
	}
	defer rows.Close()

	records := make([]agentcontrol.MailboxRecord, 0)
	for rows.Next() {
		var (
			record      agentcontrol.MailboxRecord
			metadataRaw string
			createdRaw  string
			ackedRaw    sql.NullString
			workflowRaw sql.NullString
			scopeRaw    sql.NullString
			sessionID   sql.NullString
			teamID      sql.NullString
			fromAgent   sql.NullString
			toAgent     sql.NullString
			taskIDRaw   sql.NullString
			kind        sql.NullString
		)
		if err := rows.Scan(&record.Seq, &record.GlobalSeq, &workflowRaw, &scopeRaw, &sessionID, &record.SessionMailboxSeq, &teamID, &record.TeamSeq, &record.MessageID,
			&fromAgent, &toAgent, &taskIDRaw, &kind, &record.Body, &metadataRaw, &createdRaw, &ackedRaw); err != nil {
			return nil, fmt.Errorf("scan unprojected team mailbox record: %w", err)
		}
		record.Workflow = workflowRaw.String
		record.Scope = scopeRaw.String
		record.SessionID = sessionID.String
		record.TeamID = teamID.String
		record.FromAgent = fromAgent.String
		record.ToAgent = toAgent.String
		record.Kind = kind.String
		if taskIDRaw.Valid {
			record.TaskID = taskIDRaw.String
		}
		record.Metadata = decodeMetadata(metadataRaw)
		if record.Metadata == nil {
			record.Metadata = map[string]interface{}{}
		}
		record.CreatedAt = parseTime(createdRaw)
		if ackedRaw.Valid {
			ackedAt := parseTime(ackedRaw.String)
			record.AckedAt = &ackedAt
		}
		records = append(records, record.Normalize())
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

// RepairAgentControlMailboxLocalProjection backfills missing local team mailbox
// projection rows from the durable global registry.
func (s *SQLiteStore) RepairAgentControlMailboxLocalProjection(ctx context.Context, filter agentcontrol.MailboxRecordFilter) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if !s.Opened() && !s.durableFileExists() {
		// Bootstrap reconcile must not create an empty team store on new chats.
		return 0, nil
	}
	if err := s.ensure(); err != nil {
		return 0, err
	}
	s.globalMailboxWriterMu.RLock()
	writer := s.globalMailboxWriter
	s.globalMailboxWriterMu.RUnlock()
	reader, ok := writer.(agentcontrol.MailboxRegistryReader)
	if !ok || reader == nil {
		return 0, nil
	}
	filter = filter.Normalize()
	if filter.Scope != "" && filter.Scope != agentcontrol.MailboxScopeTeam {
		return 0, nil
	}
	filter.Scope = agentcontrol.MailboxScopeTeam
	records, err := reader.ListAgentControlMailboxRecords(ctx, filter)
	if err != nil {
		return 0, err
	}
	var repaired int64
	for _, record := range records {
		record = record.Normalize()
		if record.Scope != agentcontrol.MailboxScopeTeam || record.TeamID == "" {
			continue
		}
		if record.GlobalSeq <= 0 {
			record.GlobalSeq = record.Seq
		}
		ok, err := s.repairTeamMailboxLocalProjectionRecord(ctx, record)
		if err != nil {
			return repaired, err
		}
		if ok {
			repaired++
		}
	}
	return repaired, nil
}

func (s *SQLiteStore) repairTeamMailboxLocalProjectionRecord(ctx context.Context, record agentcontrol.MailboxRecord) (bool, error) {
	if record.GlobalSeq <= 0 {
		return false, nil
	}
	inserted := false
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var existing int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM agent_control_mailbox_records
			WHERE scope = ? AND global_seq = ?
		`, agentcontrol.MailboxScopeTeam, record.GlobalSeq).Scan(&existing); err != nil {
			return fmt.Errorf("check team mailbox projection by global seq: %w", err)
		}
		if existing > 0 {
			return nil
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_mailbox_records
			SET global_seq = ?
			WHERE scope = ? AND team_id = ? AND message_id = ? AND global_seq = 0
		`, record.GlobalSeq, agentcontrol.MailboxScopeTeam, record.TeamID, record.MessageID)
		if err != nil {
			return fmt.Errorf("repair team mailbox projection backlink: %w", err)
		}
		if rows, _ := result.RowsAffected(); rows > 0 {
			inserted = true
			return nil
		}
		teamSeq, err := nextTeamMailboxProjectionSeqTx(ctx, tx, record.TeamID, record.TeamSeq)
		if err != nil {
			return err
		}
		message := teamMessageFromMailboxRecord(record, teamSeq)
		metadataJSON, err := encodeMetadata(message.Metadata)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO agent_control_mailbox_records (
				scope, global_seq, workflow, session_id, session_mailbox_seq, team_id, team_seq, message_id, from_agent, to_agent, task_id,
				kind, body, metadata_json, created_at, acked_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, agentcontrol.MailboxScopeTeam, record.GlobalSeq, agentcontrol.WorkflowSpawnTeam, nil, 0, message.TeamID, message.Seq, message.ID,
			message.FromAgent, message.ToAgent, nullableString(message.TaskID), message.Kind, message.Body, metadataJSON,
			formatTime(message.CreatedAt), nullableTime(message.AckedAt))
		if err != nil {
			return fmt.Errorf("insert team mailbox local projection: %w", err)
		}
		inserted = true
		return nil
	}); err != nil {
		return false, err
	}
	return inserted, nil
}

func nextTeamMailboxProjectionSeqTx(ctx context.Context, tx *sql.Tx, teamID string, preferred int64) (int64, error) {
	if preferred > 0 {
		var used int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM agent_control_mailbox_records
			WHERE scope = ? AND team_id = ? AND team_seq = ?
		`, agentcontrol.MailboxScopeTeam, teamID, preferred).Scan(&used); err != nil {
			return 0, fmt.Errorf("check team mailbox projection sequence: %w", err)
		}
		if used == 0 {
			return preferred, nil
		}
	}
	return nextAgentControlMailboxTeamSeqTx(ctx, tx, teamID)
}

func teamMessageFromMailboxRecord(record agentcontrol.MailboxRecord, teamSeq int64) MailMessage {
	metadata := map[string]interface{}{}
	for key, value := range record.Metadata {
		metadata[key] = value
	}
	var taskID *string
	if strings.TrimSpace(record.TaskID) != "" {
		value := strings.TrimSpace(record.TaskID)
		taskID = &value
	}
	createdAt := record.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return MailMessage{
		ID:        record.MessageID,
		Seq:       teamSeq,
		GlobalSeq: record.GlobalSeq,
		TeamID:    record.TeamID,
		FromAgent: record.FromAgent,
		ToAgent:   record.ToAgent,
		TaskID:    taskID,
		Kind:      record.Kind,
		Body:      record.Body,
		Metadata:  metadata,
		CreatedAt: createdAt,
		AckedAt:   cloneMailboxAckedAt(record.AckedAt),
	}
}

// ListMail returns mailbox messages matching the filter.
func (s *SQLiteStore) ListMail(ctx context.Context, filter MailFilter) ([]MailMessage, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	return s.listAgentControlMail(ctx, filter)
}

func (s *SQLiteStore) listAgentControlMail(ctx context.Context, filter MailFilter) ([]MailMessage, error) {
	query := strings.Builder{}
	query.WriteString(`
		SELECT id, global_seq, team_seq, message_id, team_id, from_agent, to_agent, task_id, kind, body, metadata_json, created_at, acked_at
		FROM agent_control_mailbox_records
	`)
	clauses := make([]string, 0)
	args := make([]interface{}, 0)
	clauses = append(clauses, "scope = ?")
	args = append(args, agentcontrol.MailboxScopeTeam)
	clauses = append(clauses, "workflow = ?")
	args = append(args, agentcontrol.WorkflowSpawnTeam)
	if strings.TrimSpace(filter.TeamID) != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	if strings.TrimSpace(filter.FromAgent) != "" {
		clauses = append(clauses, "from_agent = ?")
		args = append(args, strings.TrimSpace(filter.FromAgent))
	}
	if strings.TrimSpace(filter.ToAgent) != "" {
		toAgent := strings.TrimSpace(filter.ToAgent)
		if filter.IncludeBroadcast {
			clauses = append(clauses, "(to_agent = ? OR to_agent = ?)")
			args = append(args, toAgent, "*")
		} else {
			clauses = append(clauses, "to_agent = ?")
			args = append(args, toAgent)
		}
	}
	if strings.TrimSpace(filter.TaskID) != "" {
		clauses = append(clauses, "task_id = ?")
		args = append(args, strings.TrimSpace(filter.TaskID))
	}
	if strings.TrimSpace(filter.Kind) != "" {
		clauses = append(clauses, "kind = ?")
		args = append(args, strings.TrimSpace(filter.Kind))
	}
	if filter.AfterSeq > 0 {
		clauses = append(clauses, "team_seq > ?")
		args = append(args, filter.AfterSeq)
	}
	if filter.UnreadOnly {
		if toAgent := strings.TrimSpace(filter.ToAgent); toAgent != "" {
			clauses = append(clauses, `
				NOT EXISTS (
					SELECT 1
					FROM team_run_mailbox_receipts receipts
					WHERE receipts.run_id = agent_control_mailbox_records.team_id
					  AND receipts.message_id = agent_control_mailbox_records.message_id
					  AND receipts.agent_id IN (?, ?)
				)
			`)
			args = append(args, toAgent, globalMailReceiptAgent)
		} else {
			clauses = append(clauses, "acked_at IS NULL")
		}
	}
	if filter.Since != nil {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, formatTime(*filter.Since))
	}
	if len(clauses) > 0 {
		query.WriteString(" WHERE ")
		query.WriteString(strings.Join(clauses, " AND "))
	}
	if filter.AfterSeq > 0 {
		query.WriteString(" ORDER BY team_seq ASC")
	} else {
		query.WriteString(" ORDER BY created_at DESC, team_seq DESC")
	}
	if filter.Limit > 0 {
		query.WriteString(" LIMIT ?")
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list mail: %w", err)
	}
	defer rows.Close()

	messages := make([]MailMessage, 0)
	for rows.Next() {
		var (
			msg         MailMessage
			controlSeq  int64
			globalSeq   int64
			teamSeq     int64
			metadataRaw string
			createdRaw  string
			ackedRaw    sql.NullString
			taskIDRaw   sql.NullString
		)
		if err := rows.Scan(&controlSeq, &globalSeq, &teamSeq, &msg.ID, &msg.TeamID, &msg.FromAgent, &msg.ToAgent, &taskIDRaw, &msg.Kind, &msg.Body, &metadataRaw, &createdRaw, &ackedRaw); err != nil {
			return nil, fmt.Errorf("scan mail: %w", err)
		}
		msg.Seq = teamSeq
		msg.ControlSeq = controlSeq
		msg.GlobalSeq = globalSeq
		if taskIDRaw.Valid {
			value := taskIDRaw.String
			msg.TaskID = &value
		}
		msg.Metadata = decodeMetadata(metadataRaw)
		msg.CreatedAt = parseTime(createdRaw)
		if ackedRaw.Valid {
			ackedAt := parseTime(ackedRaw.String)
			msg.AckedAt = &ackedAt
		}
		messages = append(messages, msg)
	}
	return messages, rows.Err()
}

// ListAgentControlMailboxRecords projects team mailbox rows into the shared
// AgentControl mailbox registry read model.
func (s *SQLiteStore) ListAgentControlMailboxRecords(ctx context.Context, filter agentcontrol.MailboxRecordFilter) ([]agentcontrol.MailboxRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	filter = filter.Normalize()
	if filter.Scope != "" && filter.Scope != agentcontrol.MailboxScopeTeam {
		return nil, nil
	}
	workflow := normalizeAgentControlTaskWorkflow(filter.Workflow)
	if workflow != agentcontrol.WorkflowSpawnTeam {
		return nil, nil
	}
	clauses := []string{"scope = ?", "workflow = ?", "id > ?"}
	args := []interface{}{agentcontrol.MailboxScopeTeam, workflow, filter.AfterSeq}
	if filter.TeamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	query := `
		SELECT id, global_seq, workflow, scope, session_id, session_mailbox_seq, team_id, team_seq, message_id,
			from_agent, to_agent, task_id, kind, body, metadata_json, created_at, acked_at
		FROM agent_control_mailbox_records
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY id ASC
	`
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list agent control mailbox records: %w", err)
	}
	defer rows.Close()

	records := make([]agentcontrol.MailboxRecord, 0)
	for rows.Next() {
		var (
			record      agentcontrol.MailboxRecord
			metadataRaw string
			createdRaw  string
			ackedRaw    sql.NullString
			workflowRaw sql.NullString
			scopeRaw    sql.NullString
			sessionID   sql.NullString
			teamID      sql.NullString
			fromAgent   sql.NullString
			toAgent     sql.NullString
			taskIDRaw   sql.NullString
			kind        sql.NullString
		)
		if err := rows.Scan(&record.Seq, &record.GlobalSeq, &workflowRaw, &scopeRaw, &sessionID, &record.SessionMailboxSeq, &teamID, &record.TeamSeq, &record.MessageID,
			&fromAgent, &toAgent, &taskIDRaw, &kind, &record.Body, &metadataRaw, &createdRaw, &ackedRaw); err != nil {
			return nil, fmt.Errorf("scan agent control mailbox record: %w", err)
		}
		record.Workflow = workflowRaw.String
		record.Scope = scopeRaw.String
		record.SessionID = sessionID.String
		record.TeamID = teamID.String
		record.FromAgent = fromAgent.String
		record.ToAgent = toAgent.String
		record.Kind = kind.String
		if taskIDRaw.Valid {
			record.TaskID = taskIDRaw.String
		}
		record.Metadata = decodeMetadata(metadataRaw)
		if record.Metadata == nil {
			record.Metadata = map[string]interface{}{}
		}
		record.CreatedAt = parseTime(createdRaw)
		if ackedRaw.Valid {
			ackedAt := parseTime(ackedRaw.String)
			record.AckedAt = &ackedAt
		}
		records = append(records, record.Normalize())
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

// WatchMail registers an in-process notification channel for mailbox inserts.
// Callers must still use ListMail with AfterSeq for durable catch-up; this
// channel is only a low-latency wake source and intentionally drops duplicate
// wake signals when the receiver is already behind.
func (s *SQLiteStore) WatchMail(ctx context.Context, teamID string) (<-chan MailMessage, func()) {
	ch := make(chan MailMessage, 1)
	if s == nil {
		return ch, func() {}
	}
	teamID = strings.TrimSpace(teamID)
	s.mailboxWatchMu.Lock()
	if s.mailboxWatchers == nil {
		s.mailboxWatchers = make(map[int64]mailboxWatcher)
	}
	s.nextMailboxWatchID++
	watchID := s.nextMailboxWatchID
	s.mailboxWatchers[watchID] = mailboxWatcher{
		teamID: teamID,
		ch:     ch,
	}
	s.mailboxWatchMu.Unlock()

	cancel := func() {
		s.mailboxWatchMu.Lock()
		if s.mailboxWatchers != nil {
			delete(s.mailboxWatchers, watchID)
		}
		s.mailboxWatchMu.Unlock()
	}
	if ctx != nil {
		done := ctx.Done()
		if done == nil {
			return ch, cancel
		}
		go func() {
			<-done
			cancel()
		}()
	}
	return ch, cancel
}

// LastMailSeq returns the current durable mailbox high-water mark for a team.
func (s *SQLiteStore) LastMailSeq(ctx context.Context, teamID string) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return 0, err
	} else if skip {
		return 0, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return 0, err
	}
	var seq int64
	err = db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(team_seq), 0)
		FROM agent_control_mailbox_records
		WHERE scope = ? AND workflow = ? AND team_id = ?
	`, agentcontrol.MailboxScopeTeam, agentcontrol.WorkflowSpawnTeam, strings.TrimSpace(teamID)).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("last mail sequence: %w", err)
	}
	return seq, nil
}

// LastAgentControlMailboxRecordSeq returns the shared AgentControl mailbox
// registry high-water mark for team-scoped mailbox rows.
func (s *SQLiteStore) LastAgentControlMailboxRecordSeq(ctx context.Context, filter agentcontrol.MailboxRecordFilter) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return 0, err
	} else if skip {
		return 0, nil
	}
	filter = filter.Normalize()
	if filter.Scope != "" && filter.Scope != agentcontrol.MailboxScopeTeam {
		return 0, nil
	}
	workflow := normalizeAgentControlTaskWorkflow(filter.Workflow)
	if workflow != agentcontrol.WorkflowSpawnTeam {
		return 0, nil
	}
	clauses := []string{"scope = ?", "workflow = ?"}
	args := []interface{}{agentcontrol.MailboxScopeTeam, workflow}
	if filter.TeamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	db, err := s.dbHandle()
	if err != nil {
		return 0, err
	}
	var seq int64
	err = db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(id), 0)
		FROM agent_control_mailbox_records
		WHERE `+strings.Join(clauses, " AND ")+`
	`, args...).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("last agent control mailbox record sequence: %w", err)
	}
	return seq, nil
}

// WatchAgentControlWake registers an in-process notification channel for the
// unified AgentControl wake registry.
func (s *SQLiteStore) WatchAgentControlWake(ctx context.Context, filter agentcontrol.WakeFilter) (<-chan agentcontrol.WakeEvent, func()) {
	ch := make(chan agentcontrol.WakeEvent, 1)
	if s == nil {
		return ch, func() {}
	}
	filter = filter.Normalize()
	filter.Workflow = normalizeAgentControlTaskWorkflow(filter.Workflow)
	s.agentControlWakeWatchMu.Lock()
	if s.agentControlWakeWatchers == nil {
		s.agentControlWakeWatchers = make(map[int64]agentControlWakeWatcher)
	}
	s.nextAgentControlWakeWatchID++
	watchID := s.nextAgentControlWakeWatchID
	s.agentControlWakeWatchers[watchID] = agentControlWakeWatcher{
		workflow: filter.Workflow,
		kind:     filter.Kind,
		teamID:   filter.TeamID,
		ch:       ch,
	}
	s.agentControlWakeWatchMu.Unlock()

	cancel := func() {
		s.agentControlWakeWatchMu.Lock()
		if s.agentControlWakeWatchers != nil {
			delete(s.agentControlWakeWatchers, watchID)
		}
		s.agentControlWakeWatchMu.Unlock()
	}
	if ctx != nil {
		done := ctx.Done()
		if done == nil {
			return ch, cancel
		}
		go func() {
			<-done
			cancel()
		}()
	}
	return ch, cancel
}

// LastAgentControlWakeSeq returns the unified AgentControl wake high-water mark
// for the workflow/kind/team filter.
func (s *SQLiteStore) LastAgentControlWakeSeq(ctx context.Context, filter agentcontrol.WakeFilter) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return 0, err
	} else if skip {
		return 0, nil
	}
	filter = filter.Normalize()
	filter.Workflow = normalizeAgentControlTaskWorkflow(filter.Workflow)
	clauses := []string{"workflow = ?"}
	args := []interface{}{filter.Workflow}
	if filter.Kind != "" {
		clauses = append(clauses, "kind = ?")
		args = append(args, filter.Kind)
	}
	if filter.TeamID != "" {
		clauses = append(clauses, "team_id = ?")
		args = append(args, filter.TeamID)
	}
	if filter.SessionID != "" {
		clauses = append(clauses, "session_id = ?")
		args = append(args, filter.SessionID)
	}
	db, err := s.dbHandle()
	if err != nil {
		return 0, err
	}
	var seq int64
	err = db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(id), 0)
		FROM agent_control_wake_events
		WHERE `+strings.Join(clauses, " AND ")+`
	`, args...).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("last agent control wake sequence: %w", err)
	}
	return seq, nil
}

func nextAgentControlMailboxTeamSeqTx(ctx context.Context, tx *sql.Tx, teamID string) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(team_seq), 0) + 1
		FROM agent_control_mailbox_records
		WHERE scope = ? AND workflow = ? AND team_id = ?
	`, agentcontrol.MailboxScopeTeam, agentcontrol.WorkflowSpawnTeam, strings.TrimSpace(teamID)).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("next agent control mailbox team sequence: %w", err)
	}
	return seq, nil
}

func (s *SQLiteStore) appendTaskSignalForTask(ctx context.Context, taskID string, kind string, status TaskStatus) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	task, err := s.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return err
	}
	if status == "" {
		status = task.Status
	}
	return s.appendTaskSignal(ctx, TaskSignal{
		TeamID: task.TeamID,
		TaskID: task.ID,
		Kind:   kind,
		Status: status,
	})
}

func (s *SQLiteStore) appendTaskSignal(ctx context.Context, signal TaskSignal) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	workflow := normalizeAgentControlTaskWorkflow(signal.Workflow)
	signal.TeamID = strings.TrimSpace(signal.TeamID)
	if signal.TeamID == "" {
		return nil
	}
	signal.TaskID = strings.TrimSpace(signal.TaskID)
	signal.Kind = strings.TrimSpace(signal.Kind)
	if signal.Kind == "" {
		signal.Kind = TaskSignalTaskUpdated
	}
	if signal.CreatedAt.IsZero() {
		signal.CreatedAt = time.Now().UTC()
	}
	wakeEvent := agentcontrol.WakeEvent{}
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		seq, err := nextTaskSignalSeqTx(ctx, tx, workflow, signal.TeamID)
		if err != nil {
			return err
		}
		signal.Seq = seq
		result, err := tx.ExecContext(ctx, `
			INSERT INTO agent_control_wake_events (
				workflow, kind, team_id, team_seq, task_id, event_kind, status, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, workflow, agentcontrol.WakeKindTask, signal.TeamID, signal.Seq, nullablePlainString(signal.TaskID), signal.Kind, string(signal.Status), formatTime(signal.CreatedAt))
		if err != nil {
			return fmt.Errorf("insert agent control wake event: %w", err)
		}
		wakeSeq, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("agent control wake event id: %w", err)
		}
		wakeEvent = agentcontrol.WakeEvent{
			Seq:       wakeSeq,
			Workflow:  workflow,
			Kind:      agentcontrol.WakeKindTask,
			TeamID:    signal.TeamID,
			TeamSeq:   signal.Seq,
			TaskID:    signal.TaskID,
			EventKind: signal.Kind,
			Status:    string(signal.Status),
			CreatedAt: signal.CreatedAt,
		}.Normalize()
		return nil
	}); err != nil {
		return err
	}
	s.notifyAgentControlWakeWatchers(wakeEvent)
	return nil
}

func normalizeAgentControlTaskWorkflow(workflow string) string {
	workflow = strings.TrimSpace(workflow)
	if workflow == "" {
		return "spawn_team"
	}
	return workflow
}

func nextTaskSignalSeqTx(ctx context.Context, tx *sql.Tx, workflow, teamID string) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(team_seq), 0) + 1
		FROM agent_control_wake_events
		WHERE workflow = ? AND kind = ? AND team_id = ?
	`, normalizeAgentControlTaskWorkflow(workflow), agentcontrol.WakeKindTask, strings.TrimSpace(teamID)).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("next task signal sequence: %w", err)
	}
	return seq, nil
}

func (s *SQLiteStore) notifyMailboxWatchers(message MailMessage) {
	if s == nil {
		return
	}
	teamID := strings.TrimSpace(message.TeamID)
	s.mailboxWatchMu.Lock()
	watchers := make([]mailboxWatcher, 0, len(s.mailboxWatchers))
	for _, watcher := range s.mailboxWatchers {
		if watcher.ch == nil {
			continue
		}
		if watcher.teamID != "" && !strings.EqualFold(watcher.teamID, teamID) {
			continue
		}
		watchers = append(watchers, watcher)
	}
	s.mailboxWatchMu.Unlock()
	for _, watcher := range watchers {
		select {
		case watcher.ch <- message:
		default:
		}
	}
}

func (s *SQLiteStore) notifyAgentControlWakeWatchers(event agentcontrol.WakeEvent) {
	if s == nil {
		return
	}
	event = event.Normalize()
	workflow := normalizeAgentControlTaskWorkflow(event.Workflow)
	s.agentControlWakeWatchMu.Lock()
	watchers := make([]agentControlWakeWatcher, 0, len(s.agentControlWakeWatchers))
	for _, watcher := range s.agentControlWakeWatchers {
		if watcher.ch == nil {
			continue
		}
		if watcher.workflow != "" && !strings.EqualFold(watcher.workflow, workflow) {
			continue
		}
		if watcher.kind != "" && !strings.EqualFold(watcher.kind, event.Kind) {
			continue
		}
		if watcher.teamID != "" && !strings.EqualFold(watcher.teamID, event.TeamID) {
			continue
		}
		watchers = append(watchers, watcher)
	}
	s.agentControlWakeWatchMu.Unlock()
	event.Workflow = workflow
	for _, watcher := range watchers {
		select {
		case watcher.ch <- event:
		default:
		}
	}
}

// AckMail marks a mailbox message as acknowledged.
func (s *SQLiteStore) AckMail(ctx context.Context, teamID, messageID string, ackedAt time.Time) error {
	return s.RecordMailReceipt(ctx, MailReceipt{
		MessageID: strings.TrimSpace(messageID),
		TeamID:    strings.TrimSpace(teamID),
		AgentID:   globalMailReceiptAgent,
		AckedAt:   ackedAt,
	})
}

// RecordMailReceipt marks a mailbox message as acknowledged for a specific agent.
func (s *SQLiteStore) RecordMailReceipt(ctx context.Context, receipt MailReceipt) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	receipt.TeamID = strings.TrimSpace(receipt.TeamID)
	receipt.MessageID = strings.TrimSpace(receipt.MessageID)
	receipt.AgentID = strings.TrimSpace(receipt.AgentID)
	if receipt.TeamID == "" || receipt.MessageID == "" {
		return fmt.Errorf("team id and message id are required")
	}
	if receipt.AgentID == "" {
		receipt.AgentID = globalMailReceiptAgent
	}
	if receipt.AckedAt.IsZero() {
		receipt.AckedAt = time.Now().UTC()
	}
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		ackValue := interface{}(nil)
		if receipt.AgentID == globalMailReceiptAgent {
			ackValue = formatTime(receipt.AckedAt)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_control_mailbox_records
			SET acked_at = COALESCE(?, acked_at)
			WHERE scope = ? AND workflow = ? AND team_id = ? AND message_id = ?
		`, ackValue, agentcontrol.MailboxScopeTeam, agentcontrol.WorkflowSpawnTeam, receipt.TeamID, receipt.MessageID)
		if err != nil {
			return fmt.Errorf("update agent control mailbox record acked_at: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return ErrMailNotFound
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO team_run_mailbox_receipts (message_id, run_id, agent_id, acked_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(run_id, message_id, agent_id) DO UPDATE SET
				acked_at = excluded.acked_at
		`, receipt.MessageID, receipt.TeamID, receipt.AgentID, formatTime(receipt.AckedAt))
		if err != nil {
			return fmt.Errorf("record mail receipt: %w", err)
		}
		return nil
	})
}

// RecordMailReceiptOnce records the first acknowledgement for a message and
// agent. It returns false for an already-recorded receipt without changing its
// timestamp, so callers can safely suppress duplicate acknowledgement events.
func (s *SQLiteStore) RecordMailReceiptOnce(ctx context.Context, receipt MailReceipt) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return false, err
	}
	receipt.TeamID = strings.TrimSpace(receipt.TeamID)
	receipt.MessageID = strings.TrimSpace(receipt.MessageID)
	receipt.AgentID = strings.TrimSpace(receipt.AgentID)
	if receipt.TeamID == "" || receipt.MessageID == "" {
		return false, fmt.Errorf("team id and message id are required")
	}
	if receipt.AgentID == "" {
		receipt.AgentID = globalMailReceiptAgent
	}
	if receipt.AckedAt.IsZero() {
		receipt.AckedAt = time.Now().UTC()
	}

	recorded := false
	err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var exists int
		err := tx.QueryRowContext(ctx, `
			SELECT 1
			FROM agent_control_mailbox_records
			WHERE scope = ? AND workflow = ? AND team_id = ? AND message_id = ?
			LIMIT 1
		`, agentcontrol.MailboxScopeTeam, agentcontrol.WorkflowSpawnTeam, receipt.TeamID, receipt.MessageID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMailNotFound
		}
		if err != nil {
			return fmt.Errorf("find mail for receipt: %w", err)
		}

		result, err := tx.ExecContext(ctx, `
			INSERT INTO team_run_mailbox_receipts (message_id, run_id, agent_id, acked_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(run_id, message_id, agent_id) DO NOTHING
		`, receipt.MessageID, receipt.TeamID, receipt.AgentID, formatTime(receipt.AckedAt))
		if err != nil {
			return fmt.Errorf("record mail receipt: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("read mail receipt result: %w", err)
		}
		if affected == 0 {
			return nil
		}

		if receipt.AgentID == globalMailReceiptAgent {
			_, err = tx.ExecContext(ctx, `
				UPDATE agent_control_mailbox_records
				SET acked_at = COALESCE(acked_at, ?)
				WHERE scope = ? AND workflow = ? AND team_id = ? AND message_id = ?
			`, formatTime(receipt.AckedAt), agentcontrol.MailboxScopeTeam, agentcontrol.WorkflowSpawnTeam, receipt.TeamID, receipt.MessageID)
			if err != nil {
				return fmt.Errorf("update agent control mailbox record acked_at: %w", err)
			}
		}
		recorded = true
		return nil
	})
	return recorded, err
}

// ListMailReceipts returns recorded receipts for a message.
func (s *SQLiteStore) ListMailReceipts(ctx context.Context, teamID, messageID string) ([]MailReceipt, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT message_id, run_id, agent_id, acked_at
		FROM team_run_mailbox_receipts
		WHERE run_id = ? AND message_id = ?
		ORDER BY acked_at ASC, agent_id ASC
	`, strings.TrimSpace(teamID), strings.TrimSpace(messageID))
	if err != nil {
		return nil, fmt.Errorf("list mail receipts: %w", err)
	}
	defer rows.Close()

	receipts := make([]MailReceipt, 0)
	for rows.Next() {
		var (
			receipt  MailReceipt
			ackedRaw string
		)
		if err := rows.Scan(&receipt.MessageID, &receipt.TeamID, &receipt.AgentID, &ackedRaw); err != nil {
			return nil, fmt.Errorf("scan mail receipt: %w", err)
		}
		receipt.AckedAt = parseTime(ackedRaw)
		receipts = append(receipts, receipt)
	}
	return receipts, rows.Err()
}

// ListPathClaims returns path claims for a team.
func (s *SQLiteStore) ListPathClaims(ctx context.Context, teamID string) ([]PathClaim, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, run_id, task_id, owner_agent_id, path, mode, lease_until
		FROM team_run_path_claims WHERE run_id = ?
	`, teamID)
	if err != nil {
		return nil, fmt.Errorf("list path claims: %w", err)
	}
	defer rows.Close()

	claims := make([]PathClaim, 0)
	for rows.Next() {
		var (
			claim    PathClaim
			mode     string
			leaseRaw string
		)
		if err := rows.Scan(&claim.ID, &claim.TeamID, &claim.TaskID, &claim.OwnerAgentID, &claim.Path, &mode, &leaseRaw); err != nil {
			return nil, fmt.Errorf("scan path claim: %w", err)
		}
		claim.Mode = PathClaimMode(mode)
		claim.LeaseUntil = parseTime(leaseRaw)
		claims = append(claims, claim)
	}
	return claims, rows.Err()
}

// CreatePathClaims stores path claims in a single transaction.
func (s *SQLiteStore) CreatePathClaims(ctx context.Context, claims []PathClaim) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	if len(claims) == 0 {
		return nil
	}
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		for i := range claims {
			claim := claims[i]
			if claim.ID == "" {
				claim.ID = "claim_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			}
			if claim.LeaseUntil.IsZero() {
				claim.LeaseUntil = time.Now().UTC().Add(5 * time.Minute)
			}
			_, err := tx.ExecContext(ctx, `
				INSERT INTO team_run_path_claims (
					id, run_id, task_id, owner_agent_id, path, mode, lease_until
				) VALUES (?, ?, ?, ?, ?, ?, ?)
			`, claim.ID, claim.TeamID, claim.TaskID, claim.OwnerAgentID, claim.Path, string(claim.Mode), formatTime(claim.LeaseUntil))
			if err != nil {
				return fmt.Errorf("insert path claim: %w", err)
			}
			claims[i] = claim
		}
		return nil
	})
}

// ReleasePathClaimsByTask deletes claims for a task.
func (s *SQLiteStore) ReleasePathClaimsByTask(ctx context.Context, taskID string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `DELETE FROM team_run_path_claims WHERE task_id = ?`, taskID)
	if err != nil {
		return fmt.Errorf("release path claims: %w", err)
	}
	return nil
}

// RenewPathClaimsByTask extends leases for a task's claims.
func (s *SQLiteStore) RenewPathClaimsByTask(ctx context.Context, taskID string, leaseUntil time.Time) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE team_run_path_claims SET lease_until = ? WHERE task_id = ?
	`, formatTime(leaseUntil), taskID)
	if err != nil {
		return fmt.Errorf("renew path claims: %w", err)
	}
	return nil
}

// DeleteExpiredPathClaims removes claims older than the provided timestamp.
func (s *SQLiteStore) DeleteExpiredPathClaims(ctx context.Context, teamID string, asOf time.Time) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return 0, err
	}
	if strings.TrimSpace(teamID) == "" {
		return 0, fmt.Errorf("team id is required")
	}
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	}
	db, err := s.dbHandle()
	if err != nil {
		return 0, err
	}
	result, err := db.ExecContext(ctx, `
		DELETE FROM team_run_path_claims
		WHERE run_id = ? AND lease_until < ?
		  AND NOT EXISTS (
			SELECT 1
			FROM agent_control_task_records AS active_task
				WHERE active_task.workflow = ?
				  AND active_task.task_id = team_run_path_claims.task_id
				  AND active_task.team_id = team_run_path_claims.run_id
				  AND active_task.status IN (?, ?)
		  )
	`, teamID, formatTime(asOf), agentcontrol.WorkflowSpawnTeam,
		string(TaskStatusRunning), string(TaskStatusReclaimPending))
	if err != nil {
		return 0, fmt.Errorf("delete expired path claims: %w", err)
	}
	affected, _ := result.RowsAffected()
	return affected, nil
}

// AppendTeamEvent stores a team event and returns its sequence number.
func (s *SQLiteStore) AppendTeamEvent(ctx context.Context, event TeamEvent) (int64, error) {
	seq, _, err := s.appendTeamEvent(ctx, event, "")
	return seq, err
}

// AppendTerminalTaskEventOnce atomically appends a terminal task event only if
// the same event type has not already been persisted for this task.
func (s *SQLiteStore) AppendTerminalTaskEventOnce(ctx context.Context, event TeamEvent) (int64, bool, error) {
	taskID := teamEventPayloadString(event.Payload["task_id"])
	if taskID == "" {
		return 0, false, fmt.Errorf("task id is required for terminal task event")
	}
	return s.appendTeamEvent(ctx, event, taskID)
}

func (s *SQLiteStore) appendTeamEvent(ctx context.Context, event TeamEvent, dedupeTaskID string) (int64, bool, error) {
	if s == nil {
		return 0, false, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return 0, false, err
	}
	teamID := strings.TrimSpace(event.TeamID)
	if teamID == "" {
		return 0, false, fmt.Errorf("team id is required")
	}
	eventType := strings.TrimSpace(event.Type)
	if eventType == "" {
		return 0, false, fmt.Errorf("event type is required")
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	payloadJSON, err := encodeMetadata(event.Payload)
	if err != nil {
		return 0, false, err
	}
	createdAt := formatTime(event.Timestamp)

	var seq int64
	appended := true
	var wakeEvent agentcontrol.WakeEvent
	if err := s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		if dedupeTaskID != "" {
			rows, err := tx.QueryContext(ctx, `
				SELECT seq, payload_json
				FROM team_run_events
				WHERE run_id = ? AND type = ?
				ORDER BY seq ASC
			`, teamID, eventType)
			if err != nil {
				return fmt.Errorf("check duplicate terminal task event: %w", err)
			}
			for rows.Next() {
				var (
					existingSeq int64
					rawPayload  string
				)
				if err := rows.Scan(&existingSeq, &rawPayload); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan duplicate terminal task event: %w", err)
				}
				var payload map[string]interface{}
				if json.Unmarshal([]byte(rawPayload), &payload) == nil &&
					teamEventPayloadString(payload["task_id"]) == dedupeTaskID {
					seq = existingSeq
					appended = false
					break
				}
			}
			rowsErr := rows.Err()
			_ = rows.Close()
			if rowsErr != nil {
				return fmt.Errorf("read duplicate terminal task events: %w", rowsErr)
			}
			if !appended {
				return nil
			}
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(seq), 0) + 1 FROM team_run_events WHERE run_id = ?
		`, teamID).Scan(&seq); err != nil {
			return fmt.Errorf("next team event seq: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_run_events (run_id, seq, type, payload_json, created_at)
			VALUES (?, ?, ?, ?, ?)
		`, teamID, seq, eventType, payloadJSON, createdAt); err != nil {
			return fmt.Errorf("insert team event: %w", err)
		}
		if strings.HasPrefix(eventType, "task.") {
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO agent_control_task_graph_events (
					workflow, team_id, team_seq, type, payload_json, created_at
				) VALUES (?, ?, ?, ?, ?, ?)
			`, "spawn_team", teamID, seq, eventType, payloadJSON, createdAt); err != nil {
				return fmt.Errorf("insert agent control task graph event: %w", err)
			}
		}
		// Mirror every durable team lifecycle event into the unified AgentControl
		// wake registry so event-driven consumers (team_wait, diagnostics) can
		// react immediately instead of short-interval polling. The wake row is
		// committed in the same transaction as the team event, so watchers never
		// observe an event that is not durably visible.
		result, err := tx.ExecContext(ctx, `
			INSERT INTO agent_control_wake_events (
				workflow, kind, team_id, team_seq, event_kind, status, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)
		`, agentcontrol.WorkflowSpawnTeam, agentcontrol.WakeKindTeam, teamID, seq, eventType, "", createdAt)
		if err != nil {
			return fmt.Errorf("insert agent control team wake event: %w", err)
		}
		wakeSeq, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("agent control team wake event id: %w", err)
		}
		wakeEvent = agentcontrol.WakeEvent{
			Seq:       wakeSeq,
			Workflow:  agentcontrol.WorkflowSpawnTeam,
			Kind:      agentcontrol.WakeKindTeam,
			TeamID:    teamID,
			TeamSeq:   seq,
			EventKind: eventType,
			Status:    "",
			CreatedAt: event.Timestamp,
		}.Normalize()
		return nil
	}); err != nil {
		return 0, false, err
	}
	if appended {
		s.notifyAgentControlWakeWatchers(wakeEvent)
	}
	return seq, appended, nil
}

// ListTeamEvents returns persisted team events after the given sequence.
func (s *SQLiteStore) ListTeamEvents(ctx context.Context, filter TeamEventFilter) ([]TeamEventRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	teamID := strings.TrimSpace(filter.TeamID)
	if teamID == "" {
		return nil, fmt.Errorf("team id is required")
	}
	afterSeq := filter.AfterSeq
	if afterSeq < 0 {
		afterSeq = 0
	}

	clauses := []string{"run_id = ?", "seq > ?"}
	args := []interface{}{teamID, afterSeq}
	if eventType := strings.TrimSpace(filter.EventType); eventType != "" {
		if strings.Contains(eventType, "*") {
			pattern := strings.ReplaceAll(eventType, "*", "%")
			clauses = append(clauses, "type LIKE ?")
			args = append(args, pattern)
		} else {
			clauses = append(clauses, "type = ?")
			args = append(args, eventType)
		}
	}
	if filter.Since != nil && !filter.Since.IsZero() {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, formatTime(*filter.Since))
	}
	if filter.Until != nil && !filter.Until.IsZero() {
		clauses = append(clauses, "created_at <= ?")
		args = append(args, formatTime(*filter.Until))
	}

	query := `
		SELECT seq, type, payload_json, created_at
		FROM team_run_events
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY seq ASC
	`
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list team events: %w", err)
	}
	defer rows.Close()

	events := make([]TeamEventRecord, 0)
	for rows.Next() {
		var (
			seq        int64
			eventType  string
			payloadRaw string
			createdRaw string
		)
		if err := rows.Scan(&seq, &eventType, &payloadRaw, &createdRaw); err != nil {
			return nil, fmt.Errorf("scan team event: %w", err)
		}
		events = append(events, TeamEventRecord{
			Seq: seq,
			TeamEvent: TeamEvent{
				Type:      eventType,
				TeamID:    teamID,
				Payload:   decodeMetadata(payloadRaw),
				Timestamp: parseTime(createdRaw),
			},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// GetLatestTeamSummary reads only the two durable summary state transitions.
// Notifications like team.summary.generated are not final results.
func (s *SQLiteStore) GetLatestTeamSummary(ctx context.Context, teamID string) (*TeamEventRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return nil, fmt.Errorf("team id is required")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	return latestTeamSummaryEvent(ctx, db, teamID)
}

type teamEventQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func latestTeamSummaryEvent(ctx context.Context, db teamEventQueryer, teamID string) (*TeamEventRecord, error) {
	return scanTeamEventRecord(teamID, db.QueryRowContext(ctx, `
		SELECT seq, type, payload_json, created_at
		FROM team_run_events
		WHERE run_id = ? AND type IN ('team.summary', 'team.summary.failed')
		ORDER BY seq DESC LIMIT 1
	`, teamID))
}

func scanTeamEventRecord(teamID string, row *sql.Row) (*TeamEventRecord, error) {
	var (
		seq        int64
		eventType  string
		payloadRaw string
		createdRaw string
	)
	err := row.Scan(&seq, &eventType, &payloadRaw, &createdRaw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read team event: %w", err)
	}
	return &TeamEventRecord{
		Seq: seq,
		TeamEvent: TeamEvent{
			Type:      eventType,
			TeamID:    teamID,
			Payload:   decodeMetadata(payloadRaw),
			Timestamp: parseTime(createdRaw),
		},
	}, nil
}

// LastTeamEventSeq returns the current durable team event high-water mark.
func (s *SQLiteStore) LastTeamEventSeq(ctx context.Context, teamID string) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return 0, err
	} else if skip {
		return 0, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return 0, err
	}
	var seq int64
	err = db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(seq), 0)
		FROM team_run_events
		WHERE run_id = ?
	`, strings.TrimSpace(teamID)).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("last team event sequence: %w", err)
	}
	return seq, nil
}

func (s *SQLiteStore) init(ctx context.Context) error {
	migrations := []migrate.Migration{
		{
			Version: 1,
			Name:    "team_core",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS teams (
					id TEXT PRIMARY KEY,
					workspace_id TEXT,
					lead_session_id TEXT,
					status TEXT NOT NULL,
					strategy TEXT,
					max_teammates INTEGER NOT NULL DEFAULT 0,
					max_writers INTEGER NOT NULL DEFAULT 0,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL
				);
				CREATE TABLE IF NOT EXISTS teammates (
					id TEXT PRIMARY KEY,
					team_id TEXT NOT NULL,
					name TEXT,
					profile TEXT,
					session_id TEXT,
					state TEXT NOT NULL,
					last_heartbeat TEXT,
					capabilities_json TEXT NOT NULL DEFAULT '[]',
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL
				);
				CREATE TABLE IF NOT EXISTS team_tasks (
					id TEXT PRIMARY KEY,
					team_id TEXT NOT NULL,
					parent_task_id TEXT,
					title TEXT,
					goal TEXT,
					status TEXT NOT NULL,
					priority INTEGER NOT NULL DEFAULT 0,
					assignee TEXT,
					lease_until TEXT,
					retry_count INTEGER NOT NULL DEFAULT 0,
					read_paths_json TEXT NOT NULL DEFAULT '[]',
					write_paths_json TEXT NOT NULL DEFAULT '[]',
					deliverables_json TEXT NOT NULL DEFAULT '[]',
					summary TEXT,
					version INTEGER NOT NULL DEFAULT 1,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL
				);
				CREATE TABLE IF NOT EXISTS team_task_dependencies (
					id TEXT PRIMARY KEY,
					task_id TEXT NOT NULL,
					depends_on_id TEXT NOT NULL,
					created_at TEXT NOT NULL,
					UNIQUE(task_id, depends_on_id)
				);
				CREATE TABLE IF NOT EXISTS team_mailbox_messages (
					id TEXT PRIMARY KEY,
					team_id TEXT NOT NULL,
					from_agent TEXT,
					to_agent TEXT,
					task_id TEXT,
					kind TEXT,
					body TEXT NOT NULL,
					metadata_json TEXT NOT NULL DEFAULT '{}',
					created_at TEXT NOT NULL,
					acked_at TEXT
				);
				CREATE TABLE IF NOT EXISTS team_path_claims (
					id TEXT PRIMARY KEY,
					team_id TEXT NOT NULL,
					task_id TEXT NOT NULL,
					owner_agent_id TEXT NOT NULL,
					path TEXT NOT NULL,
					mode TEXT NOT NULL,
					lease_until TEXT NOT NULL
				);
			`,
		},
		{
			Version: 2,
			Name:    "team_indexes",
			UpSQL: `
				CREATE INDEX IF NOT EXISTS idx_team_tasks_status ON team_tasks(team_id, status, priority DESC);
				CREATE INDEX IF NOT EXISTS idx_teammates_team_state ON teammates(team_id, state);
				CREATE INDEX IF NOT EXISTS idx_mailbox_team_to ON team_mailbox_messages(team_id, to_agent, created_at DESC);
				CREATE INDEX IF NOT EXISTS idx_path_claims_team ON team_path_claims(team_id, lease_until);
				CREATE INDEX IF NOT EXISTS idx_task_dependencies_task ON team_task_dependencies(task_id);
			`,
		},
		{
			Version: 3,
			Name:    "team_events",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_events (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					team_id TEXT NOT NULL,
					seq INTEGER NOT NULL,
					type TEXT NOT NULL,
					payload_json TEXT NOT NULL DEFAULT '{}',
					created_at TEXT NOT NULL,
					UNIQUE(team_id, seq)
				);
				CREATE INDEX IF NOT EXISTS idx_team_events_team_seq
				ON team_events(team_id, seq);
			`,
		},
		{
			Version: 4,
			Name:    "team_task_result_ref",
			UpSQL: `
				ALTER TABLE team_tasks ADD COLUMN result_ref TEXT;
			`,
		},
		{
			Version: 5,
			Name:    "team_task_inputs",
			UpSQL: `
				ALTER TABLE team_tasks ADD COLUMN inputs_json TEXT NOT NULL DEFAULT '[]';
			`,
		},
		{
			Version: 6,
			Name:    "team_mailbox_receipts",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_mailbox_receipts (
					message_id TEXT NOT NULL,
					team_id TEXT NOT NULL,
					agent_id TEXT NOT NULL,
					acked_at TEXT NOT NULL,
					PRIMARY KEY (team_id, message_id, agent_id)
				);
				CREATE INDEX IF NOT EXISTS idx_mailbox_receipts_message
				ON team_mailbox_receipts(team_id, message_id, acked_at);
			`,
		},
		{
			Version: 7,
			Name:    "team_mailbox_sequence",
			UpSQL: `
				ALTER TABLE team_mailbox_messages ADD COLUMN seq INTEGER NOT NULL DEFAULT 0;
				WITH ordered AS (
					SELECT id, ROW_NUMBER() OVER (PARTITION BY team_id ORDER BY created_at ASC, id ASC) AS rn
					FROM team_mailbox_messages
				)
				UPDATE team_mailbox_messages
				SET seq = (
					SELECT rn FROM ordered WHERE ordered.id = team_mailbox_messages.id
				)
				WHERE seq = 0;
				CREATE UNIQUE INDEX IF NOT EXISTS idx_mailbox_team_seq
				ON team_mailbox_messages(team_id, seq);
				CREATE INDEX IF NOT EXISTS idx_mailbox_team_after_seq
				ON team_mailbox_messages(team_id, seq);
			`,
		},
		{
			Version: 8,
			Name:    "team_task_signals",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_task_signals (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					team_id TEXT NOT NULL,
					seq INTEGER NOT NULL,
					task_id TEXT,
					kind TEXT NOT NULL,
					status TEXT,
					created_at TEXT NOT NULL,
					UNIQUE(team_id, seq)
				);
				CREATE INDEX IF NOT EXISTS idx_team_task_signals_team_seq
				ON team_task_signals(team_id, seq);
				CREATE INDEX IF NOT EXISTS idx_team_task_signals_team_created
				ON team_task_signals(team_id, created_at);
			`,
		},
		{
			Version: 9,
			Name:    "agent_control_task_graph_events",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_task_graph_events (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					workflow TEXT NOT NULL,
					team_id TEXT NOT NULL,
					team_seq INTEGER NOT NULL,
					type TEXT NOT NULL,
					payload_json TEXT NOT NULL DEFAULT '{}',
					created_at TEXT NOT NULL,
					UNIQUE(workflow, team_id, team_seq)
				);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_graph_workflow_id
				ON agent_control_task_graph_events(workflow, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_graph_team_id
				ON agent_control_task_graph_events(workflow, team_id, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_graph_type_id
				ON agent_control_task_graph_events(workflow, type, id);
				INSERT OR IGNORE INTO agent_control_task_graph_events (
					workflow, team_id, team_seq, type, payload_json, created_at
				)
				SELECT 'spawn_team', team_id, seq, type, payload_json, created_at
				FROM team_events
				WHERE type LIKE 'task.%'
				ORDER BY id ASC;
			`,
		},
		{
			Version: 10,
			Name:    "agent_control_task_wake_signals",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_task_wake_signals (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					workflow TEXT NOT NULL,
					team_id TEXT NOT NULL,
					team_seq INTEGER NOT NULL,
					task_id TEXT,
					kind TEXT NOT NULL,
					status TEXT,
					created_at TEXT NOT NULL,
					UNIQUE(workflow, team_id, team_seq)
				);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_wake_workflow_id
				ON agent_control_task_wake_signals(workflow, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_wake_team_id
				ON agent_control_task_wake_signals(workflow, team_id, id);
				INSERT OR IGNORE INTO agent_control_task_wake_signals (
					workflow, team_id, team_seq, task_id, kind, status, created_at
				)
				SELECT 'spawn_team', team_id, seq, task_id, kind, status, created_at
				FROM team_task_signals
				ORDER BY id ASC;
			`,
		},
		{
			Version: 11,
			Name:    "agent_control_mailbox_wake_messages",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_mailbox_wake_messages (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					workflow TEXT NOT NULL,
					team_id TEXT NOT NULL,
					team_seq INTEGER NOT NULL,
					message_id TEXT NOT NULL,
					from_agent TEXT,
					to_agent TEXT,
					task_id TEXT,
					kind TEXT,
					created_at TEXT NOT NULL,
					UNIQUE(workflow, team_id, team_seq)
				);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_wake_workflow_id
				ON agent_control_mailbox_wake_messages(workflow, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_wake_team_id
				ON agent_control_mailbox_wake_messages(workflow, team_id, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_wake_message
				ON agent_control_mailbox_wake_messages(message_id);
				INSERT OR IGNORE INTO agent_control_mailbox_wake_messages (
					workflow, team_id, team_seq, message_id, from_agent, to_agent, task_id, kind, created_at
				)
				SELECT 'spawn_team', team_id, seq, id, from_agent, to_agent, task_id, kind, created_at
				FROM team_mailbox_messages
				ORDER BY seq ASC, id ASC;
			`,
		},
		{
			Version: 12,
			Name:    "agent_control_task_records",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_task_records (
					workflow TEXT NOT NULL,
					task_id TEXT NOT NULL,
					team_id TEXT NOT NULL,
					parent_task_id TEXT,
					assignee TEXT,
					session_id TEXT,
					agent_path TEXT,
					title TEXT,
					summary TEXT,
					status TEXT,
					priority INTEGER NOT NULL DEFAULT 0,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					PRIMARY KEY (workflow, task_id)
				);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_records_team
				ON agent_control_task_records(workflow, team_id, status, priority DESC);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_records_assignee
				ON agent_control_task_records(workflow, team_id, assignee);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_records_path
				ON agent_control_task_records(workflow, agent_path);
				INSERT OR IGNORE INTO agent_control_task_records (
					workflow, task_id, team_id, parent_task_id, assignee, session_id, agent_path,
					title, summary, status, priority, created_at, updated_at
				)
				SELECT
					'spawn_team',
					t.id,
					t.team_id,
					t.parent_task_id,
					t.assignee,
					m.session_id,
					CASE
						WHEN t.assignee IS NULL OR TRIM(t.assignee) = '' THEN NULL
						ELSE '/root/teams/' || t.team_id || '/' || t.assignee
					END,
					t.title,
					t.summary,
					t.status,
					t.priority,
					t.created_at,
					t.updated_at
				FROM team_tasks t
				LEFT JOIN teammates m ON m.team_id = t.team_id AND m.id = t.assignee;
			`,
		},
		{
			Version: 13,
			Name:    "agent_control_task_dependencies",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_task_dependencies (
					workflow TEXT NOT NULL,
					dependency_id TEXT NOT NULL,
					team_id TEXT NOT NULL,
					task_id TEXT NOT NULL,
					depends_on_id TEXT NOT NULL,
					created_at TEXT NOT NULL,
					PRIMARY KEY (workflow, task_id, depends_on_id)
				);
				CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_control_task_dependencies_id
				ON agent_control_task_dependencies(workflow, dependency_id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_dependencies_task
				ON agent_control_task_dependencies(workflow, task_id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_dependencies_depends_on
				ON agent_control_task_dependencies(workflow, depends_on_id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_task_dependencies_team
				ON agent_control_task_dependencies(workflow, team_id);
				INSERT OR IGNORE INTO agent_control_task_dependencies (
					workflow, dependency_id, team_id, task_id, depends_on_id, created_at
				)
				SELECT
					'spawn_team',
					d.id,
					t.team_id,
					d.task_id,
					d.depends_on_id,
					d.created_at
				FROM team_task_dependencies d
				JOIN team_tasks t ON t.id = d.task_id;
			`,
		},
		{
			Version: 14,
			Name:    "agent_control_task_records_full_fields",
			UpSQL: `
				ALTER TABLE agent_control_task_records ADD COLUMN goal TEXT;
				ALTER TABLE agent_control_task_records ADD COLUMN inputs_json TEXT NOT NULL DEFAULT '[]';
				ALTER TABLE agent_control_task_records ADD COLUMN read_paths_json TEXT NOT NULL DEFAULT '[]';
				ALTER TABLE agent_control_task_records ADD COLUMN write_paths_json TEXT NOT NULL DEFAULT '[]';
				ALTER TABLE agent_control_task_records ADD COLUMN deliverables_json TEXT NOT NULL DEFAULT '[]';
				ALTER TABLE agent_control_task_records ADD COLUMN lease_until TEXT;
				ALTER TABLE agent_control_task_records ADD COLUMN retry_count INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE agent_control_task_records ADD COLUMN result_ref TEXT;
				ALTER TABLE agent_control_task_records ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
				UPDATE agent_control_task_records
				SET
					goal = (SELECT t.goal FROM team_tasks t WHERE t.id = agent_control_task_records.task_id),
					inputs_json = COALESCE((SELECT t.inputs_json FROM team_tasks t WHERE t.id = agent_control_task_records.task_id), '[]'),
					read_paths_json = COALESCE((SELECT t.read_paths_json FROM team_tasks t WHERE t.id = agent_control_task_records.task_id), '[]'),
					write_paths_json = COALESCE((SELECT t.write_paths_json FROM team_tasks t WHERE t.id = agent_control_task_records.task_id), '[]'),
					deliverables_json = COALESCE((SELECT t.deliverables_json FROM team_tasks t WHERE t.id = agent_control_task_records.task_id), '[]'),
					lease_until = (SELECT t.lease_until FROM team_tasks t WHERE t.id = agent_control_task_records.task_id),
					retry_count = COALESCE((SELECT t.retry_count FROM team_tasks t WHERE t.id = agent_control_task_records.task_id), 0),
					result_ref = (SELECT t.result_ref FROM team_tasks t WHERE t.id = agent_control_task_records.task_id),
					version = COALESCE((SELECT t.version FROM team_tasks t WHERE t.id = agent_control_task_records.task_id), 1);
			`,
		},
		{
			Version: 15,
			Name:    "agent_control_mailbox_messages",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_mailbox_messages (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					workflow TEXT NOT NULL,
					team_id TEXT NOT NULL,
					team_seq INTEGER NOT NULL,
					message_id TEXT NOT NULL,
					from_agent TEXT,
					to_agent TEXT,
					task_id TEXT,
					kind TEXT,
					body TEXT NOT NULL,
					metadata_json TEXT NOT NULL DEFAULT '{}',
					created_at TEXT NOT NULL,
					acked_at TEXT,
					UNIQUE(workflow, team_id, team_seq)
				);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_messages_workflow_id
				ON agent_control_mailbox_messages(workflow, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_messages_team_seq
				ON agent_control_mailbox_messages(workflow, team_id, team_seq);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_messages_message
				ON agent_control_mailbox_messages(message_id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_messages_team_to
				ON agent_control_mailbox_messages(workflow, team_id, to_agent, created_at DESC);
				INSERT OR IGNORE INTO agent_control_mailbox_messages (
					workflow, team_id, team_seq, message_id, from_agent, to_agent, task_id, kind, body, metadata_json, created_at, acked_at
				)
				SELECT
					'spawn_team',
					team_id,
					seq,
					id,
					from_agent,
					to_agent,
					task_id,
					kind,
					body,
					metadata_json,
					created_at,
					acked_at
				FROM team_mailbox_messages
				ORDER BY seq ASC, id ASC;
			`,
		},
		{
			Version: 16,
			Name:    "agent_control_wake_events",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_wake_events (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					workflow TEXT NOT NULL,
					kind TEXT NOT NULL,
					team_id TEXT,
					team_seq INTEGER NOT NULL DEFAULT 0,
					session_id TEXT,
					message_id TEXT,
					task_id TEXT,
					event_kind TEXT,
					status TEXT,
					from_agent TEXT,
					to_agent TEXT,
					created_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_agent_control_wake_events_workflow_kind_id
				ON agent_control_wake_events(workflow, kind, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_wake_events_team_kind_id
				ON agent_control_wake_events(workflow, kind, team_id, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_wake_events_message
				ON agent_control_wake_events(message_id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_wake_events_task
				ON agent_control_wake_events(task_id);
				INSERT INTO agent_control_wake_events (
					workflow, kind, team_id, team_seq, session_id, message_id, task_id, event_kind, status, from_agent, to_agent, created_at
				)
				SELECT workflow, kind, team_id, team_seq, session_id, message_id, task_id, event_kind, status, from_agent, to_agent, created_at
				FROM (
					SELECT
						workflow,
						'task' AS kind,
						team_id,
						team_seq,
						NULL AS session_id,
						NULL AS message_id,
						task_id,
						kind AS event_kind,
						status,
						NULL AS from_agent,
						NULL AS to_agent,
						created_at
					FROM agent_control_task_wake_signals
					UNION ALL
					SELECT
						workflow,
						'mailbox' AS kind,
						team_id,
						team_seq,
						NULL AS session_id,
						message_id,
						task_id,
						kind AS event_kind,
						NULL AS status,
						from_agent,
						to_agent,
						created_at
					FROM agent_control_mailbox_wake_messages
				)
				ORDER BY created_at ASC, kind ASC, team_seq ASC;
			`,
		},
		{
			Version: 17,
			Name:    "agent_control_mailbox_records",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS agent_control_mailbox_records (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					scope TEXT NOT NULL,
					workflow TEXT,
					session_id TEXT,
					session_mailbox_seq INTEGER NOT NULL DEFAULT 0,
					team_id TEXT,
					team_seq INTEGER NOT NULL DEFAULT 0,
					message_id TEXT NOT NULL,
					from_agent TEXT,
					to_agent TEXT,
					task_id TEXT,
					kind TEXT,
					body TEXT NOT NULL,
					metadata_json TEXT NOT NULL DEFAULT '{}',
					created_at TEXT NOT NULL,
					acked_at TEXT
				);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_records_scope_id
				ON agent_control_mailbox_records(scope, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_records_session_id
				ON agent_control_mailbox_records(scope, session_id, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_records_team_id
				ON agent_control_mailbox_records(scope, team_id, id);
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_records_message
				ON agent_control_mailbox_records(message_id);
				INSERT INTO agent_control_mailbox_records (
					scope, workflow, session_id, session_mailbox_seq, team_id, team_seq, message_id,
					from_agent, to_agent, task_id, kind, body, metadata_json, created_at, acked_at
				)
				SELECT
					'team',
					workflow,
					NULL,
					0,
					team_id,
					team_seq,
					message_id,
					from_agent,
					to_agent,
					task_id,
					kind,
					body,
					metadata_json,
					created_at,
					acked_at
				FROM agent_control_mailbox_messages
				ORDER BY workflow ASC, team_id ASC, team_seq ASC, id ASC;
			`,
		},
		{
			Version: 18,
			Name:    "drop_legacy_agent_control_mirrors",
			UpSQL: `
				DROP TABLE IF EXISTS agent_control_mailbox_messages;
				DROP TABLE IF EXISTS team_mailbox_messages;
				DROP TABLE IF EXISTS agent_control_mailbox_wake_messages;
				DROP TABLE IF EXISTS agent_control_task_wake_signals;
			`,
		},
		{
			Version: 19,
			Name:    "drop_legacy_task_mirrors",
			UpSQL: `
				DROP TABLE IF EXISTS team_task_dependencies;
				DROP TABLE IF EXISTS team_tasks;
			`,
		},
		{
			Version: 20,
			Name:    "agent_control_mailbox_global_projection",
			UpSQL: `
				ALTER TABLE agent_control_mailbox_records ADD COLUMN global_seq INTEGER NOT NULL DEFAULT 0;
				CREATE INDEX IF NOT EXISTS idx_agent_control_mailbox_records_global_seq
				ON agent_control_mailbox_records(global_seq);
			`,
		},
		{
			Version: 21,
			Name:    "agent_control_task_difficulty_metadata",
			UpSQL: `
				ALTER TABLE agent_control_task_records ADD COLUMN difficulty TEXT NOT NULL DEFAULT '';
				ALTER TABLE agent_control_task_records ADD COLUMN difficulty_rationale TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			Version: 22,
			Name:    "agent_control_task_route_metadata",
			UpSQL: `
				ALTER TABLE agent_control_task_records ADD COLUMN route_provider TEXT NOT NULL DEFAULT '';
				ALTER TABLE agent_control_task_records ADD COLUMN route_model TEXT NOT NULL DEFAULT '';
				ALTER TABLE agent_control_task_records ADD COLUMN route_reasoning_effort TEXT NOT NULL DEFAULT '';
				ALTER TABLE agent_control_task_records ADD COLUMN route_source TEXT NOT NULL DEFAULT '';
				ALTER TABLE agent_control_task_records ADD COLUMN route_warnings_json TEXT NOT NULL DEFAULT '[]';
				ALTER TABLE agent_control_task_records ADD COLUMN fallback_used INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE agent_control_task_records ADD COLUMN fallback_reason TEXT NOT NULL DEFAULT '';
				ALTER TABLE agent_control_task_records ADD COLUMN route_resolved_at TEXT;
				ALTER TABLE agent_control_task_records ADD COLUMN route_attempt INTEGER NOT NULL DEFAULT 0;
			`,
		},
		{
			Version: 23,
			Name:    "agent_control_task_fencing",
			UpSQL: `
				ALTER TABLE agent_control_task_records ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE agent_control_task_records ADD COLUMN fencing_token TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			Version: 24,
			Name:    "orchestrator_owner_leases",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS orchestrator_owner_leases (
					team_id TEXT PRIMARY KEY,
					owner_id TEXT NOT NULL,
					owner_instance TEXT NOT NULL DEFAULT '',
					lease_until TEXT NOT NULL,
					fencing_token TEXT NOT NULL DEFAULT '',
					heartbeat_at TEXT NOT NULL,
					last_tick_at TEXT NOT NULL DEFAULT '',
					last_successful_tick_at TEXT NOT NULL DEFAULT '',
					restart_count INTEGER NOT NULL DEFAULT 0,
					last_error TEXT NOT NULL DEFAULT '',
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_orchestrator_owner_leases_owner
				ON orchestrator_owner_leases(owner_id, fencing_token);
			`,
		},
		{
			Version: 25,
			Name:    "agent_control_task_type_metadata",
			UpSQL: `
				ALTER TABLE agent_control_task_records ADD COLUMN task_type TEXT NOT NULL DEFAULT '';
				ALTER TABLE agent_control_task_records ADD COLUMN task_subject TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			Version: 26,
			Name:    "team_product_definitions_runs",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_definitions (
					id TEXT PRIMARY KEY,
					owner_id TEXT NOT NULL,
					workspace_id TEXT NOT NULL,
					name TEXT NOT NULL,
					description TEXT NOT NULL DEFAULT '',
					version INTEGER NOT NULL CHECK (version > 0),
					config_json TEXT NOT NULL CHECK (json_valid(config_json)),
					archived_at TEXT,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_team_definitions_owner_workspace_updated
				ON team_definitions(owner_id, workspace_id, archived_at, updated_at DESC);

				CREATE TABLE IF NOT EXISTS team_runs (
					id TEXT PRIMARY KEY,
					owner_id TEXT NOT NULL,
					workspace_id TEXT NOT NULL,
					definition_id TEXT,
					definition_version INTEGER,
					legacy_team_id TEXT,
					goal TEXT NOT NULL,
					status TEXT NOT NULL,
					phase TEXT NOT NULL,
					compatibility_mode TEXT NOT NULL,
					snapshot_schema_version INTEGER NOT NULL CHECK (snapshot_schema_version > 0),
					config_snapshot_json TEXT NOT NULL CHECK (json_valid(config_snapshot_json)),
					snapshot_checksum TEXT NOT NULL,
					version INTEGER NOT NULL CHECK (version > 0),
					event_seq INTEGER NOT NULL DEFAULT 0 CHECK (event_seq >= 0),
					summary_state TEXT NOT NULL,
					idempotency_key_hash TEXT NOT NULL,
					request_digest TEXT NOT NULL,
					request_id TEXT,
					created_at TEXT NOT NULL,
					started_at TEXT,
					terminal_at TEXT,
					UNIQUE(owner_id, idempotency_key_hash)
				);
				CREATE INDEX IF NOT EXISTS idx_team_runs_owner_workspace_created
				ON team_runs(owner_id, workspace_id, created_at DESC);
				CREATE INDEX IF NOT EXISTS idx_team_runs_definition_version
				ON team_runs(owner_id, definition_id, definition_version);
				CREATE INDEX IF NOT EXISTS idx_team_runs_legacy_team
				ON team_runs(legacy_team_id);
			`,
		},
		{
			Version: 27,
			Name:    "team_run_start_idempotency",
			UpSQL: `
				ALTER TABLE team_runs ADD COLUMN start_idempotency_key_hash TEXT;
				ALTER TABLE team_runs ADD COLUMN start_request_digest TEXT;
			`,
		},
		{
			Version: 28,
			Name:    "team_run_start_operation",
			UpSQL: `
				ALTER TABLE team_runs ADD COLUMN start_operation_id TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			Version: 29,
			Name:    "team_run_start_operation_request_id",
			UpSQL: `
				ALTER TABLE team_runs ADD COLUMN start_operation_request_id TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			Version: 30,
			Name:    "team_profile_registry",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_profiles (
					id TEXT PRIMARY KEY,
					owner_id TEXT NOT NULL CHECK (length(trim(owner_id)) > 0),
					workspace_id TEXT NOT NULL CHECK (length(trim(workspace_id)) > 0),
					profile_key TEXT NOT NULL CHECK (length(trim(profile_key)) > 0),
					name TEXT NOT NULL CHECK (length(trim(name)) > 0),
					description TEXT NOT NULL DEFAULT '',
					status TEXT NOT NULL CHECK (status IN ('draft', 'published', 'archived')),
					latest_version INTEGER NOT NULL CHECK (latest_version > 0),
					published_version INTEGER CHECK (
						published_version IS NULL OR (published_version > 0 AND published_version <= latest_version)
					),
					archived_at TEXT,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					UNIQUE(owner_id, workspace_id, profile_key)
				);
				CREATE INDEX IF NOT EXISTS idx_team_profiles_owner_workspace_status_updated
				ON team_profiles(owner_id, workspace_id, status, updated_at DESC);

				CREATE TABLE IF NOT EXISTS team_profile_versions (
					id TEXT PRIMARY KEY,
					profile_id TEXT NOT NULL REFERENCES team_profiles(id) ON DELETE RESTRICT,
					version INTEGER NOT NULL CHECK (version > 0),
					schema_version INTEGER NOT NULL CHECK (schema_version > 0),
					config_json TEXT NOT NULL CHECK (json_valid(config_json)),
					content_hash TEXT NOT NULL,
					created_by TEXT NOT NULL,
					created_at TEXT NOT NULL,
					UNIQUE(profile_id, version)
				);
				CREATE INDEX IF NOT EXISTS idx_team_profile_versions_profile_version
				ON team_profile_versions(profile_id, version DESC);

				CREATE TRIGGER IF NOT EXISTS team_profile_versions_immutable_update
				BEFORE UPDATE ON team_profile_versions
				BEGIN
					SELECT RAISE(ABORT, 'team profile versions are immutable');
				END;
				CREATE TRIGGER IF NOT EXISTS team_profile_versions_immutable_delete
				BEFORE DELETE ON team_profile_versions
				BEGIN
					SELECT RAISE(ABORT, 'team profile versions are immutable');
				END;
			`,
		},
		{
			Version: 31,
			Name:    "team_definition_blueprint_versions",
			UpSQL: `
				ALTER TABLE team_definitions
					ADD COLUMN status TEXT NOT NULL DEFAULT 'draft'
					CHECK (status IN ('draft', 'published', 'archived'));
				ALTER TABLE team_definitions
					ADD COLUMN published_version INTEGER CHECK (
						published_version IS NULL OR published_version > 0
					);
				UPDATE team_definitions
				SET status = 'archived'
				WHERE archived_at IS NOT NULL;

				CREATE TABLE IF NOT EXISTS team_definition_versions (
					id TEXT PRIMARY KEY,
					definition_id TEXT NOT NULL REFERENCES team_definitions(id) ON DELETE RESTRICT,
					owner_id TEXT NOT NULL,
					workspace_id TEXT NOT NULL,
					version INTEGER NOT NULL CHECK (version > 0),
					schema_version INTEGER NOT NULL CHECK (schema_version > 0),
					config_json TEXT NOT NULL CHECK (json_valid(config_json)),
					resolved_profiles_json TEXT NOT NULL CHECK (json_valid(resolved_profiles_json)),
					content_hash TEXT NOT NULL,
					created_by TEXT NOT NULL,
					created_at TEXT NOT NULL,
					UNIQUE(definition_id, version)
				);
				CREATE INDEX IF NOT EXISTS idx_team_definition_versions_scope_version
				ON team_definition_versions(owner_id, workspace_id, definition_id, version DESC);

				CREATE TRIGGER IF NOT EXISTS team_definition_versions_immutable_update
				BEFORE UPDATE ON team_definition_versions
				BEGIN
					SELECT RAISE(ABORT, 'team definition versions are immutable');
				END;
				CREATE TRIGGER IF NOT EXISTS team_definition_versions_immutable_delete
				BEFORE DELETE ON team_definition_versions
				BEGIN
					SELECT RAISE(ABORT, 'team definition versions are immutable');
				END;
			`,
		},
		{
			Version: 32,
			Name:    "team_workflow_registry",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_workflows (
					id TEXT PRIMARY KEY,
					owner_id TEXT NOT NULL CHECK (length(trim(owner_id)) > 0),
					workspace_id TEXT NOT NULL CHECK (length(trim(workspace_id)) > 0),
					workflow_key TEXT NOT NULL CHECK (length(trim(workflow_key)) > 0),
					name TEXT NOT NULL CHECK (length(trim(name)) > 0),
					description TEXT NOT NULL DEFAULT '',
					status TEXT NOT NULL CHECK (status IN ('draft', 'published', 'archived')),
					latest_version INTEGER NOT NULL CHECK (latest_version > 0),
					published_version INTEGER CHECK (
						published_version IS NULL OR (published_version > 0 AND published_version <= latest_version)
					),
					archived_at TEXT,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					UNIQUE(owner_id, workspace_id, workflow_key)
				);
				CREATE INDEX IF NOT EXISTS idx_team_workflows_owner_workspace_status_updated
				ON team_workflows(owner_id, workspace_id, status, updated_at DESC);

				CREATE TABLE IF NOT EXISTS team_workflow_versions (
					id TEXT PRIMARY KEY,
					workflow_id TEXT NOT NULL REFERENCES team_workflows(id) ON DELETE RESTRICT,
					version INTEGER NOT NULL CHECK (version > 0),
					schema_version INTEGER NOT NULL CHECK (schema_version > 0),
					workflow_json TEXT NOT NULL CHECK (json_valid(workflow_json)),
					content_hash TEXT NOT NULL,
					created_by TEXT NOT NULL,
					created_at TEXT NOT NULL,
					UNIQUE(workflow_id, version)
				);
				CREATE INDEX IF NOT EXISTS idx_team_workflow_versions_workflow_version
				ON team_workflow_versions(workflow_id, version DESC);

				CREATE TRIGGER IF NOT EXISTS team_workflow_versions_immutable_update
				BEFORE UPDATE ON team_workflow_versions
				BEGIN
					SELECT RAISE(ABORT, 'team workflow versions are immutable');
				END;
				CREATE TRIGGER IF NOT EXISTS team_workflow_versions_immutable_delete
				BEFORE DELETE ON team_workflow_versions
				BEGIN
					SELECT RAISE(ABORT, 'team workflow versions are immutable');
				END;
			`,
		},
		{
			Version: 33,
			Name:    "team_definition_workflow_snapshots",
			UpSQL: `
				ALTER TABLE team_definition_versions
					ADD COLUMN resolved_workflow_json TEXT NOT NULL DEFAULT 'null'
					CHECK (json_valid(resolved_workflow_json));
			`,
		},
		{
			Version: 34,
			Name:    "team_plan_registry",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_plans (
					id TEXT PRIMARY KEY,
					owner_id TEXT NOT NULL CHECK (length(trim(owner_id)) > 0),
					workspace_id TEXT NOT NULL CHECK (length(trim(workspace_id)) > 0),
					blueprint_definition_id TEXT NOT NULL,
					blueprint_version INTEGER NOT NULL CHECK (blueprint_version > 0),
					goal TEXT NOT NULL CHECK (length(trim(goal)) > 0),
					status TEXT NOT NULL CHECK (status = 'compiled'),
					latest_revision INTEGER NOT NULL CHECK (latest_revision > 0),
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					UNIQUE(owner_id, workspace_id, id)
				);
				CREATE INDEX IF NOT EXISTS idx_team_plans_owner_workspace_updated
				ON team_plans(owner_id, workspace_id, updated_at DESC, id ASC);

				CREATE TABLE IF NOT EXISTS team_plan_revisions (
					id TEXT PRIMARY KEY,
					plan_id TEXT NOT NULL REFERENCES team_plans(id) ON DELETE RESTRICT,
					revision INTEGER NOT NULL CHECK (revision > 0),
					schema_version INTEGER NOT NULL CHECK (schema_version > 0),
					blueprint_definition_id TEXT NOT NULL,
					blueprint_version INTEGER NOT NULL CHECK (blueprint_version > 0),
					blueprint_revision_id TEXT NOT NULL,
					blueprint_content_hash TEXT NOT NULL,
					resolved_profiles_json TEXT NOT NULL CHECK (json_valid(resolved_profiles_json)),
					resolved_workflow_json TEXT NOT NULL CHECK (json_valid(resolved_workflow_json)),
					config_json TEXT NOT NULL CHECK (json_valid(config_json)),
					content_hash TEXT NOT NULL,
					created_by TEXT NOT NULL,
					created_at TEXT NOT NULL,
					UNIQUE(plan_id, revision)
				);
				CREATE INDEX IF NOT EXISTS idx_team_plan_revisions_plan_revision
				ON team_plan_revisions(plan_id, revision DESC);

				CREATE TRIGGER IF NOT EXISTS team_plan_revisions_immutable_update
				BEFORE UPDATE ON team_plan_revisions
				BEGIN
					SELECT RAISE(ABORT, 'team plan revisions are immutable');
				END;
				CREATE TRIGGER IF NOT EXISTS team_plan_revisions_immutable_delete
				BEFORE DELETE ON team_plan_revisions
				BEGIN
					SELECT RAISE(ABORT, 'team plan revisions are immutable');
				END;

				CREATE TABLE IF NOT EXISTS team_plan_idempotency (
					owner_id TEXT NOT NULL,
					workspace_id TEXT NOT NULL,
					idempotency_key TEXT NOT NULL CHECK (length(trim(idempotency_key)) > 0),
					request_hash TEXT NOT NULL,
					plan_id TEXT NOT NULL,
					revision INTEGER NOT NULL CHECK (revision > 0),
					created_at TEXT NOT NULL,
					PRIMARY KEY(owner_id, workspace_id, idempotency_key),
					FOREIGN KEY(owner_id, workspace_id, plan_id)
						REFERENCES team_plans(owner_id, workspace_id, id) ON DELETE RESTRICT,
					FOREIGN KEY(plan_id, revision)
						REFERENCES team_plan_revisions(plan_id, revision) ON DELETE RESTRICT
				);
				CREATE TRIGGER IF NOT EXISTS team_plan_idempotency_immutable_update
				BEFORE UPDATE ON team_plan_idempotency
				BEGIN
					SELECT RAISE(ABORT, 'team plan idempotency records are immutable');
				END;
				CREATE TRIGGER IF NOT EXISTS team_plan_idempotency_immutable_delete
				BEFORE DELETE ON team_plan_idempotency
				BEGIN
					SELECT RAISE(ABORT, 'team plan idempotency records are immutable');
				END;
			`,
		},
		{
			Version: 35,
			Name:    "team_run_plan_edits_and_execution_snapshots",
			UpSQL: `
				ALTER TABLE team_runs ADD COLUMN plan_edit_revision INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE team_runs ADD COLUMN execution_snapshot_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE team_runs ADD COLUMN execution_snapshot_checksum TEXT NOT NULL DEFAULT '';

				CREATE TABLE IF NOT EXISTS team_run_plan_edits (
					id TEXT PRIMARY KEY,
					run_id TEXT NOT NULL REFERENCES team_runs(id) ON DELETE RESTRICT,
					revision INTEGER NOT NULL CHECK (revision > 0),
					source TEXT NOT NULL CHECK (source IN ('bound_revision', 'compiled', 'manual')),
					plan_id TEXT NOT NULL DEFAULT '',
					plan_revision INTEGER NOT NULL DEFAULT 0 CHECK (plan_revision >= 0),
					plan_content_hash TEXT NOT NULL DEFAULT '',
					plan_config_json TEXT NOT NULL CHECK (json_valid(plan_config_json)),
					content_hash TEXT NOT NULL,
					idempotency_key_hash TEXT,
					request_digest TEXT NOT NULL DEFAULT '',
					created_by TEXT NOT NULL,
					created_at TEXT NOT NULL,
					UNIQUE(run_id, revision),
					UNIQUE(run_id, idempotency_key_hash)
				);
				CREATE INDEX IF NOT EXISTS idx_team_run_plan_edits_run_revision
				ON team_run_plan_edits(run_id, revision DESC);
				CREATE TRIGGER IF NOT EXISTS team_run_plan_edits_immutable_update
				BEFORE UPDATE ON team_run_plan_edits
				BEGIN
					SELECT RAISE(ABORT, 'team run plan edits are immutable');
				END;
				CREATE TRIGGER IF NOT EXISTS team_run_plan_edits_immutable_delete
				BEFORE DELETE ON team_run_plan_edits
				BEGIN
					SELECT RAISE(ABORT, 'team run plan edits are immutable');
				END;

				CREATE TABLE IF NOT EXISTS team_run_execution_snapshots (
					run_id TEXT PRIMARY KEY REFERENCES team_runs(id) ON DELETE RESTRICT,
					snapshot_id TEXT NOT NULL UNIQUE,
					schema_version INTEGER NOT NULL CHECK (schema_version > 0),
					snapshot_json TEXT NOT NULL CHECK (json_valid(snapshot_json)),
					checksum TEXT NOT NULL,
					frozen_by TEXT NOT NULL,
					frozen_at TEXT NOT NULL
				);
				CREATE TRIGGER IF NOT EXISTS team_run_execution_snapshots_immutable_update
				BEFORE UPDATE ON team_run_execution_snapshots
				BEGIN
					SELECT RAISE(ABORT, 'team run execution snapshots are immutable');
				END;
				CREATE TRIGGER IF NOT EXISTS team_run_execution_snapshots_immutable_delete
				BEFORE DELETE ON team_run_execution_snapshots
				BEGIN
					SELECT RAISE(ABORT, 'team run execution snapshots are immutable');
				END;
			`,
		},
		{
			Version: 36,
			Name:    "team_run_lifecycle_operations",
			UpSQL: `
				ALTER TABLE team_runs ADD COLUMN retry_of_run_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE team_runs ADD COLUMN attempt_number INTEGER NOT NULL DEFAULT 1;
				ALTER TABLE team_runs ADD COLUMN last_operation_id TEXT NOT NULL DEFAULT '';
				CREATE INDEX IF NOT EXISTS idx_team_runs_retry_of
				ON team_runs(retry_of_run_id);

				CREATE TABLE IF NOT EXISTS team_run_operations (
					id TEXT PRIMARY KEY,
					run_id TEXT NOT NULL REFERENCES team_runs(id) ON DELETE RESTRICT,
					owner_id TEXT NOT NULL,
					workspace_id TEXT NOT NULL,
					kind TEXT NOT NULL CHECK (kind IN ('pause', 'resume', 'cancel', 'retry', 'replan')),
					idempotency_key_hash TEXT NOT NULL,
					request_digest TEXT NOT NULL,
					status TEXT NOT NULL,
					event_seq INTEGER NOT NULL DEFAULT 0,
					result_run_id TEXT NOT NULL DEFAULT '',
					request_id TEXT NOT NULL DEFAULT '',
					created_at TEXT NOT NULL,
					completed_at TEXT,
					UNIQUE(run_id, kind, idempotency_key_hash)
				);
				CREATE INDEX IF NOT EXISTS idx_team_run_operations_run_kind
				ON team_run_operations(run_id, kind, created_at DESC);
			`,
		},
		{
			Version: 37,
			Name:    "team_run_gates",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_run_gates (
					id TEXT PRIMARY KEY,
					run_id TEXT NOT NULL REFERENCES team_runs(id) ON DELETE RESTRICT,
					legacy_team_id TEXT NOT NULL,
					gate_key TEXT NOT NULL,
					phase_key TEXT NOT NULL,
					condition TEXT NOT NULL,
					on_fail TEXT NOT NULL,
					reviewer_member_key TEXT NOT NULL,
					review_task_id TEXT NOT NULL,
					phase_task_ids_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(phase_task_ids_json)),
					status TEXT NOT NULL CHECK (status IN ('pending', 'waiting_review', 'approved', 'fix_required', 'failed')),
					verdict TEXT NOT NULL DEFAULT '',
					fix_cycle INTEGER NOT NULL DEFAULT 0 CHECK (fix_cycle >= 0),
					max_fix_cycles INTEGER NOT NULL CHECK (max_fix_cycles >= 0),
					findings_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(findings_json)),
					version INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					UNIQUE(run_id, gate_key)
				);
				CREATE INDEX IF NOT EXISTS idx_team_run_gates_legacy_status
				ON team_run_gates(legacy_team_id, status);
				CREATE INDEX IF NOT EXISTS idx_team_run_gates_review_task
				ON team_run_gates(review_task_id);
			`,
		},
		{
			Version: 38,
			Name:    "team_run_budget_usage",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_run_budget_state (
					run_id TEXT PRIMARY KEY REFERENCES team_runs(id) ON DELETE RESTRICT,
					legacy_team_id TEXT NOT NULL,
					exhausted_at TEXT,
					exhausted_reason TEXT NOT NULL DEFAULT '',
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_team_run_budget_state_legacy
				ON team_run_budget_state(legacy_team_id);

				CREATE TABLE IF NOT EXISTS team_run_usage (
					run_id TEXT NOT NULL REFERENCES team_runs(id) ON DELETE RESTRICT,
					legacy_team_id TEXT NOT NULL,
					task_id TEXT NOT NULL,
					agent_id TEXT NOT NULL DEFAULT '',
					task_attempt INTEGER NOT NULL DEFAULT 1 CHECK (task_attempt > 0),
					token_total INTEGER NOT NULL DEFAULT 0 CHECK (token_total >= 0),
					tool_calls INTEGER NOT NULL DEFAULT 0 CHECK (tool_calls >= 0),
					elapsed_ms INTEGER NOT NULL DEFAULT 0 CHECK (elapsed_ms >= 0),
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					PRIMARY KEY (run_id, task_id, task_attempt)
				);
				CREATE INDEX IF NOT EXISTS idx_team_run_usage_legacy
				ON team_run_usage(legacy_team_id);
			`,
		},
		{
			Version: 39,
			Name:    "team_run_artifacts",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_run_artifacts (
					id TEXT PRIMARY KEY,
					run_id TEXT NOT NULL REFERENCES team_runs(id) ON DELETE RESTRICT,
					task_id TEXT NOT NULL DEFAULT '',
					name TEXT NOT NULL,
					media_type TEXT NOT NULL,
					bytes INTEGER NOT NULL DEFAULT 0 CHECK (bytes >= 0),
					sha256 TEXT NOT NULL,
					storage_key TEXT NOT NULL,
					retention_class TEXT NOT NULL CHECK (retention_class IN ('ephemeral', 'standard', 'permanent')),
					retention_until TEXT,
					visibility TEXT NOT NULL DEFAULT 'run_owner' CHECK (visibility = 'run_owner'),
					created_by TEXT NOT NULL,
					idempotency_key_hash TEXT NOT NULL,
					request_digest TEXT NOT NULL,
					created_at TEXT NOT NULL,
					deleted_at TEXT,
					UNIQUE(run_id, idempotency_key_hash)
				);
				CREATE INDEX IF NOT EXISTS idx_team_run_artifacts_run_created
				ON team_run_artifacts(run_id, created_at DESC);
				CREATE INDEX IF NOT EXISTS idx_team_run_artifacts_retention
				ON team_run_artifacts(retention_until)
				WHERE deleted_at IS NULL AND retention_until IS NOT NULL;
				CREATE INDEX IF NOT EXISTS idx_team_run_artifacts_task
				ON team_run_artifacts(run_id, task_id);
			`,
		},
		{
			Version: 40,
			Name:    "team_member_bindings",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS team_member_bindings (
					id TEXT PRIMARY KEY,
					workspace_id TEXT NOT NULL CHECK (length(trim(workspace_id)) > 0),
					user_id TEXT NOT NULL CHECK (length(trim(user_id)) > 0),
					profile_key TEXT NOT NULL CHECK (length(trim(profile_key)) > 0),
					display_name TEXT NOT NULL,
					capacity INTEGER NOT NULL CHECK (capacity > 0 AND capacity <= 128),
					enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
					version INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					UNIQUE(workspace_id, user_id, profile_key)
				);
				CREATE INDEX IF NOT EXISTS idx_team_member_bindings_workspace_profile
				ON team_member_bindings(workspace_id, profile_key, enabled, display_name);
			`,
		},
		{
			Version: 41,
			Name:    "team_run_source_attribution",
			UpSQL: `
				ALTER TABLE team_runs ADD COLUMN source_session_id TEXT;
				ALTER TABLE team_runs ADD COLUMN requested_by TEXT NOT NULL DEFAULT '';
				CREATE INDEX IF NOT EXISTS idx_team_runs_workspace_source_session_created
				ON team_runs(owner_id, workspace_id, source_session_id, created_at DESC);
			`,
		},
		{
			Version: 42,
			Name:    "team_max_concurrency",
			UpSQL: `
				ALTER TABLE teams ADD COLUMN max_concurrency INTEGER NOT NULL DEFAULT 0;
			`,
		},
		{
			Version: 43,
			Name:    "team_task_best_effort",
			UpSQL: `
				ALTER TABLE agent_control_task_records ADD COLUMN best_effort INTEGER NOT NULL DEFAULT 0 CHECK (best_effort IN (0,1));
			`,
		},
		{
			Version: 44,
			Name:    "drop_team_plan_registry",
			UpSQL: `
				DROP TRIGGER IF EXISTS team_plan_idempotency_immutable_update;
				DROP TRIGGER IF EXISTS team_plan_idempotency_immutable_delete;
				DROP TRIGGER IF EXISTS team_plan_revisions_immutable_update;
				DROP TRIGGER IF EXISTS team_plan_revisions_immutable_delete;
				DROP TABLE IF EXISTS team_plan_idempotency;
				DROP TABLE IF EXISTS team_plan_revisions;
				DROP TABLE IF EXISTS team_plans;
			`,
		},
		{
			Version: 45,
			Name:    "drop_team_run_plan_edit_and_execution_snapshot_layers",
			UpSQL: `
				DROP TRIGGER IF EXISTS team_run_plan_edits_immutable_update;
				DROP TRIGGER IF EXISTS team_run_plan_edits_immutable_delete;
				DROP TRIGGER IF EXISTS team_run_execution_snapshots_immutable_update;
				DROP TRIGGER IF EXISTS team_run_execution_snapshots_immutable_delete;
				DROP TABLE IF EXISTS team_run_plan_edits;
				DROP TABLE IF EXISTS team_run_execution_snapshots;
				ALTER TABLE team_runs DROP COLUMN plan_edit_revision;
				ALTER TABLE team_runs DROP COLUMN execution_snapshot_id;
				ALTER TABLE team_runs DROP COLUMN execution_snapshot_checksum;
			`,
		},
		{
			Version: 46,
			Name:    "drop_team_workflow_registry",
			UpSQL: `
				DROP TRIGGER IF EXISTS team_workflow_versions_immutable_update;
				DROP TRIGGER IF EXISTS team_workflow_versions_immutable_delete;
				DROP TABLE IF EXISTS team_workflow_versions;
				DROP TABLE IF EXISTS team_workflows;
				ALTER TABLE team_definition_versions DROP COLUMN resolved_workflow_json;
			`,
		},
		{
			Version: 47,
			Name:    "embed_team_roles_and_drop_profile_registry",
			Apply:   migrateTeamEmbeddedRoles,
		},
		{
			Version: 48,
			Name:    "rename_team_definitions_to_templates",
			Apply:   migrateTeamTemplateNaming,
		},
		{
			Version: 49,
			Name:    "unify_team_run_execution_identity",
			Apply:   migrateTeamRunExecutionIdentity,
		},
		{
			Version: 50,
			Name:    "team_run_owned_workers",
			Apply:   migrateTeamRunOwnedWorkers,
		},
		{
			Version: 51,
			Name:    "drop_team_task_signal_mirror",
			UpSQL: `
				DROP TABLE IF EXISTS team_task_signals;
			`,
		},
		{
			Version: 52,
			Name:    "team_run_owns_runtime_state",
			Apply:   migrateTeamRunOwnsRuntimeState,
		},
		{
			Version: 53,
			Name:    "run_owned_runtime_tables",
			Apply:   migrateTeamRunOwnedRuntimeTables,
		},
		{
			Version: 54,
			Name:    "drop_team_run_compatibility_mode",
			UpSQL: `
				ALTER TABLE team_runs DROP COLUMN compatibility_mode;
			`,
		},
	}
	return migrate.Apply(ctx, s.db, migrations)
}

// migrateTeamRunOwnedRuntimeTables is migration 53. Events, path claims,
// mailbox receipts, and orchestrator owner leases are owned by the Team Run;
// their tables and ownership columns use run_id instead of legacy team_id.
func migrateTeamRunOwnedRuntimeTables(ctx context.Context, tx *sql.Tx) error {
	type rename struct {
		oldTable    string
		newTable    string
		oldIndexes  []string
		newIndexSQL string
	}
	renames := []rename{
		{
			oldTable:   "team_path_claims",
			newTable:   "team_run_path_claims",
			oldIndexes: []string{"idx_path_claims_team"},
			newIndexSQL: `
				CREATE INDEX IF NOT EXISTS idx_team_run_path_claims_run
				ON team_run_path_claims(run_id, lease_until)
			`,
		},
		{
			oldTable:   "team_events",
			newTable:   "team_run_events",
			oldIndexes: []string{"idx_team_events_team_seq"},
			newIndexSQL: `
				CREATE INDEX IF NOT EXISTS idx_team_run_events_run_seq
				ON team_run_events(run_id, seq)
			`,
		},
		{
			oldTable:   "team_mailbox_receipts",
			newTable:   "team_run_mailbox_receipts",
			oldIndexes: []string{"idx_mailbox_receipts_message"},
			newIndexSQL: `
				CREATE INDEX IF NOT EXISTS idx_team_run_mailbox_receipts_message
				ON team_run_mailbox_receipts(run_id, message_id, acked_at)
			`,
		},
		{
			oldTable:   "orchestrator_owner_leases",
			newTable:   "team_run_owner_leases",
			oldIndexes: []string{"idx_orchestrator_owner_leases_owner"},
			newIndexSQL: `
				CREATE INDEX IF NOT EXISTS idx_team_run_owner_leases_owner
				ON team_run_owner_leases(owner_id, fencing_token)
			`,
		},
	}
	for _, item := range renames {
		exists, err := migrationTableExistsTx(ctx, tx, item.oldTable)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		for _, index := range item.oldIndexes {
			if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+quoteMigrationIdentifier(index)); err != nil {
				return fmt.Errorf("drop legacy index %s: %w", index, err)
			}
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE `+quoteMigrationIdentifier(item.oldTable)+` RENAME TO `+quoteMigrationIdentifier(item.newTable),
		); err != nil {
			return fmt.Errorf("rename %s to %s: %w", item.oldTable, item.newTable, err)
		}
		hasLegacyColumn, err := migrationColumnExistsTx(ctx, tx, item.newTable, "team_id")
		if err != nil {
			return err
		}
		if hasLegacyColumn {
			if _, err := tx.ExecContext(ctx,
				`ALTER TABLE `+quoteMigrationIdentifier(item.newTable)+` RENAME COLUMN team_id TO run_id`,
			); err != nil {
				return fmt.Errorf("rename %s.team_id to run_id: %w", item.newTable, err)
			}
		}
		if _, err := tx.ExecContext(ctx, item.newIndexSQL); err != nil {
			return fmt.Errorf("index %s: %w", item.newTable, err)
		}
	}
	return nil
}

// migrateTeamRunOwnsRuntimeState is migration 52. A Team Run is the runtime
// execution record: its lifecycle state and timestamp live on team_runs, and
// the legacy teams table is removed.
func migrateTeamRunOwnsRuntimeState(ctx context.Context, tx *sql.Tx) error {
	hasUpdatedAt, err := migrationColumnExistsTx(ctx, tx, "team_runs", "updated_at")
	if err != nil {
		return err
	}
	if !hasUpdatedAt {
		if _, err := tx.ExecContext(ctx, `
			ALTER TABLE team_runs ADD COLUMN updated_at TEXT NOT NULL DEFAULT ''
		`); err != nil {
			return fmt.Errorf("add Team Run updated_at: %w", err)
		}
	}
	legacyTeamsExist, err := migrationTableExistsTx(ctx, tx, "teams")
	if err != nil {
		return err
	}
	if legacyTeamsExist {
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET updated_at = COALESCE(
				NULLIF((
					SELECT teams.updated_at
					FROM teams
					WHERE teams.id = team_runs.id
				), ''),
				NULLIF(terminal_at, ''),
				NULLIF(started_at, ''),
				created_at
			)
		`); err != nil {
			return fmt.Errorf("backfill Team Run updated_at from runtime state: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS teams`); err != nil {
			return fmt.Errorf("drop legacy teams table: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET updated_at = COALESCE(NULLIF(terminal_at, ''), NULLIF(started_at, ''), created_at)
			WHERE updated_at = ''
		`); err != nil {
			return fmt.Errorf("initialize Team Run updated_at: %w", err)
		}
	}
	return nil
}

// migrateTeamRunOwnedWorkers is migration 50. Runtime worker rows are now
// owned by the Team Run itself, so the worker table is keyed by run_id rather
// than the legacy team_id and the old teammates table is removed.
func migrateTeamRunOwnedWorkers(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS team_run_workers (
			id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL,
			name TEXT,
			member_key TEXT,
			session_id TEXT,
			state TEXT NOT NULL,
			last_heartbeat TEXT,
			capabilities_json TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create Team Run workers table: %w", err)
	}
	legacyExists, err := migrationTableExistsTx(ctx, tx, "teammates")
	if err != nil {
		return err
	}
	if legacyExists {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO team_run_workers (
				id, run_id, name, member_key, session_id, state,
				last_heartbeat, capabilities_json, created_at, updated_at
			)
			SELECT
				id, team_id, name, member_key, session_id, state,
				last_heartbeat, capabilities_json, created_at, updated_at
			FROM teammates
		`); err != nil {
			return fmt.Errorf("copy legacy teammates to Team Run workers: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS teammates`); err != nil {
			return fmt.Errorf("drop legacy teammates table: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_team_run_workers_run_state
		ON team_run_workers(run_id, state);
		CREATE INDEX IF NOT EXISTS idx_team_run_workers_session
		ON team_run_workers(session_id);
	`); err != nil {
		return fmt.Errorf("index Team Run workers table: %w", err)
	}
	return nil
}

func resolveLazyDSN(cfg *StoreConfig) (string, string, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	if path := strings.TrimSpace(cfg.Path); path != "" {
		return ensureSQLiteDSNOptions(path), path, nil
	}
	if dsn := strings.TrimSpace(cfg.DSN); dsn != "" {
		return ensureSQLiteDSNOptions(dsn), "", nil
	}
	return ensureSQLiteDSNOptions(fmt.Sprintf("file:team-store-%s?mode=memory&cache=shared", uuid.NewString())), "", nil
}

func ensureTeamStoreDirectory(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if dir == "." || dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create team store directory: %w", err)
	}
	return nil
}

func ensureSQLiteDSNOptions(dsn string) string {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return dsn
	}
	dsn = normalizeSQLiteDSN(dsn)
	dsn = ensureSQLiteDSNOption(dsn, "_txlock", "immediate")
	dsn = ensureSQLiteDSNOption(dsn, "_busy_timeout", "5000")
	return dsn
}

func normalizeSQLiteDSN(dsn string) string {
	lower := strings.ToLower(strings.TrimSpace(dsn))
	if lower == "" || lower == ":memory:" || strings.HasPrefix(lower, "file:") {
		return dsn
	}
	pathPart, queryPart, hasQuery := strings.Cut(dsn, "?")
	uri := "file:" + filepath.ToSlash(filepath.Clean(pathPart))
	if hasQuery {
		return uri + "?" + queryPart
	}
	return uri
}

func ensureSQLiteDSNOption(dsn, key, value string) string {
	lower := strings.ToLower(dsn)
	token := strings.ToLower(key) + "="
	if strings.Contains(lower, token) {
		return dsn
	}
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	return dsn + separator + key + "=" + value
}

func isSQLiteMemoryDSN(dsn string) bool {
	lower := strings.ToLower(strings.TrimSpace(dsn))
	if lower == ":memory:" {
		return true
	}
	return strings.Contains(lower, "mode=memory")
}

func listPathClaimsTx(ctx context.Context, tx *sql.Tx, teamID string, asOf time.Time) ([]PathClaim, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, run_id, task_id, owner_agent_id, path, mode, lease_until
		FROM team_run_path_claims
		WHERE run_id = ?
		  AND (
			lease_until >= ?
			OR EXISTS (
				SELECT 1
				FROM agent_control_task_records AS active_task
				WHERE active_task.workflow = ?
				  AND active_task.task_id = team_run_path_claims.task_id
				  AND active_task.team_id = team_run_path_claims.run_id
				  AND active_task.status IN (?, ?)
			)
		  )
	`, teamID, formatTime(asOf), agentcontrol.WorkflowSpawnTeam,
		string(TaskStatusRunning), string(TaskStatusReclaimPending))
	if err != nil {
		return nil, fmt.Errorf("list path claims: %w", err)
	}
	defer rows.Close()

	claims := make([]PathClaim, 0)
	for rows.Next() {
		var (
			claim    PathClaim
			mode     string
			leaseRaw string
		)
		if err := rows.Scan(&claim.ID, &claim.TeamID, &claim.TaskID, &claim.OwnerAgentID, &claim.Path, &mode, &leaseRaw); err != nil {
			return nil, fmt.Errorf("scan path claim: %w", err)
		}
		claim.Mode = PathClaimMode(mode)
		claim.LeaseUntil = parseTime(leaseRaw)
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return claims, nil
}

func hasPathClaimConflict(existingClaims []PathClaim, workspaceRoot string, requestedReads, requestedWrites []string) bool {
	if len(existingClaims) == 0 || (len(requestedReads) == 0 && len(requestedWrites) == 0) {
		return false
	}
	for _, claim := range existingClaims {
		existingPath := normalizePath(workspaceRoot, claim.Path)
		if existingPath == "" {
			continue
		}
		for _, path := range requestedReads {
			if path == "" || !pathsOverlap(path, existingPath) {
				continue
			}
			if claim.Mode == PathClaimWrite {
				return true
			}
		}
		for _, path := range requestedWrites {
			if path == "" || !pathsOverlap(path, existingPath) {
				continue
			}
			return true
		}
	}
	return false
}

func buildPathClaims(teamID, taskID, ownerAgentID string, readPaths, writePaths []string, leaseUntil time.Time) []PathClaim {
	claims := make([]PathClaim, 0, len(readPaths)+len(writePaths))
	for _, path := range readPaths {
		if path == "" {
			continue
		}
		claims = append(claims, PathClaim{
			ID:           "claim_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			TeamID:       teamID,
			TaskID:       taskID,
			OwnerAgentID: ownerAgentID,
			Path:         path,
			Mode:         PathClaimRead,
			LeaseUntil:   leaseUntil,
		})
	}
	for _, path := range writePaths {
		if path == "" {
			continue
		}
		claims = append(claims, PathClaim{
			ID:           "claim_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			TeamID:       teamID,
			TaskID:       taskID,
			OwnerAgentID: ownerAgentID,
			Path:         path,
			Mode:         PathClaimWrite,
			LeaseUntil:   leaseUntil,
		})
	}
	return claims
}

func encodeStringSlice(values []string) (string, error) {
	if len(values) == 0 {
		return "[]", nil
	}
	payload, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("marshal string slice: %w", err)
	}
	return string(payload), nil
}

func decodeStringSlice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

func encodeMetadata(metadata map[string]interface{}) (string, error) {
	if len(metadata) == 0 {
		return "{}", nil
	}
	payload, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("marshal metadata: %w", err)
	}
	return string(payload), nil
}

func decodeMetadata(raw string) map[string]interface{} {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var metadata map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
		return nil
	}
	return metadata
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(raw string) time.Time {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func nullableString(value *string) interface{} {
	if value == nil {
		return nil
	}
	if strings.TrimSpace(*value) == "" {
		return nil
	}
	return *value
}

func nullablePlainString(value string) interface{} {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func nullableTime(value *time.Time) interface{} {
	if value == nil {
		return nil
	}
	if value.IsZero() {
		return nil
	}
	return formatTime(*value)
}

func nullableTimeValue(value time.Time) interface{} {
	if value.IsZero() {
		return nil
	}
	return formatTime(value)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
