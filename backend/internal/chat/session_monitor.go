package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// MonitorReader binds the view and its visibility metadata in one read. A
// listing must not hydrate prompts, walk transcripts or issue per-row queries.
type MonitorReader interface {
	ReadSessionMonitors(context.Context, []string, bool, func(*Session) bool) (map[string]*historyguard.SessionMonitor, error)
}

// ReadLocalMonitor reads a committed, non-expired ledger for an internal
// collector. API callers must use MonitorReader with their own scope predicate.
func ReadLocalMonitor(ctx context.Context, store SessionStorage, id string) (*historyguard.SessionMonitor, error) {
	reader, ok := store.(MonitorReader)
	if !ok || id == "" {
		return nil, nil
	}
	snapshots, err := reader.ReadSessionMonitors(ctx, []string{id}, true, func(s *Session) bool { return s.ID == id })
	return snapshots[id], err
}

func (s *lazySessionStorage) ReadSessionMonitors(ctx context.Context, ids []string, detail bool, visible func(*Session) bool) (map[string]*historyguard.SessionMonitor, error) {
	s.mu.Lock()
	store, closed := s.inner, s.closed
	s.mu.Unlock()
	if closed || len(ids) == 0 {
		return nil, nil
	}
	if reader, ok := store.(MonitorReader); ok {
		return reader.ReadSessionMonitors(ctx, ids, detail, visible)
	}
	if !s.durableFileExists() {
		return nil, nil
	}
	db, err := sqliteutil.OpenReadOnly(ctx, s.Path())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return ReadSQLiteMonitors(ctx, db, ids, detail, visible)
}

func decodeMonitor(raw []byte, detail bool) *historyguard.SessionMonitor {
	var m historyguard.SessionMonitor
	if detail {
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		m.SummarizeRecentTurns()
	} else {
		var summary struct {
			Revision  int64
			UpdatedAt int64 `json:"updated_at"`
			Scope     string
			Current   historyguard.UpstreamSessionProgress
		}
		if json.Unmarshal(raw, &summary) != nil {
			return nil
		}
		m.Revision, m.UpdatedAt, m.Scope, m.Current = summary.Revision, summary.UpdatedAt, summary.Scope, summary.Current
	}
	if m.Revision < 1 || m.Current.Generation < 1 {
		return nil
	}
	return &m
}

func (s *InMemoryStorage) ReadSessionMonitors(ctx context.Context, ids []string, detail bool, visible func(*Session) bool) (map[string]*historyguard.SessionMonitor, error) {
	out := map[string]*historyguard.SessionMonitor{}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		session := s.sessions[id]
		if session == nil || len(s.budgets[id]) == 0 || !visible(session) || session.ExpiresAt != nil && !session.ExpiresAt.After(time.Now()) {
			continue
		}
		if m := decodeMonitor(s.budgets[id], detail); m != nil {
			out[id] = m
		}
	}
	return out, nil
}

func (s *SQLiteSessionStorage) ReadSessionMonitors(ctx context.Context, ids []string, detail bool, visible func(*Session) bool) (map[string]*historyguard.SessionMonitor, error) {
	return ReadSQLiteMonitors(ctx, s.readPoolHandle(), ids, detail, visible)
}

// ReadSQLiteMonitors can also use an existing mode=ro connection (stats).
// Old installations without the optional ledger do not run migrations here.
func ReadSQLiteMonitors(ctx context.Context, db *sql.DB, ids []string, detail bool, visible func(*Session) bool) (map[string]*historyguard.SessionMonitor, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='session_upstream_budget'`).Scan(&exists); err != nil || exists == 0 {
		return nil, err
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	projection := "b.data"
	if !detail {
		projection = `CASE WHEN json_valid(CAST(b.data AS TEXT)) THEN json_object(
			'revision',json_extract(CAST(b.data AS TEXT),'$.revision'),
			'updated_at',json_extract(CAST(b.data AS TEXT),'$.updated_at'),
			'scope',json_extract(CAST(b.data AS TEXT),'$.scope'),
			'current',json_extract(CAST(b.data AS TEXT),'$.current')) END`
	}
	rows, err := db.QueryContext(ctx, `SELECT s.id,s.user_id,s.metadata_json,`+projection+` FROM sessions s JOIN session_upstream_budget b ON b.session_id=s.id WHERE s.purge_state='active' AND (s.expires_at IS NULL OR s.expires_at='' OR julianday(s.expires_at)>julianday('now')) AND s.id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*historyguard.SessionMonitor{}
	for rows.Next() {
		var s Session
		var metadata, raw []byte
		if err := rows.Scan(&s.ID, &s.UserID, &metadata, &raw); err != nil {
			return nil, err
		}
		if json.Unmarshal(metadata, &s.Metadata) != nil || !visible(&s) {
			continue
		}
		if m := decodeMonitor(raw, detail); m != nil {
			out[s.ID] = m
		}
	}
	return out, rows.Err()
}

// File storage has no secondary index. Read only the named sidecars and
// project the owning file without deserializing its message history.
func (s *FileStorage) ReadSessionMonitors(ctx context.Context, ids []string, detail bool, visible func(*Session) bool) (map[string]*historyguard.SessionMonitor, error) {
	out := map[string]*historyguard.SessionMonitor{}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if id == "" || id != sanitizeSessionID(id) || out[id] != nil {
			continue
		}
		raw, err := os.ReadFile(s.budgetPath(id))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		path, err := s.resolveSessionPathLocked(id)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var header struct {
			ID, UserID string
			Metadata   SessionMetadata
			ExpiresAt  *time.Time
		}
		if json.Unmarshal(data, &header) != nil || header.ID != id || header.ExpiresAt != nil && !header.ExpiresAt.After(time.Now()) {
			continue
		}
		owner := &Session{ID: id, UserID: header.UserID, Metadata: header.Metadata}
		if !visible(owner) {
			continue
		}
		var index struct {
			WindowID int `json:"window_id"`
		}
		if json.Unmarshal(raw, &index) != nil {
			continue
		}
		// A crash or a read between checkpoint and next send may leave the
		// sidecar behind. Only then recover the handoff from the commit record.
		if index.WindowID != owner.RequestProgress().WindowID {
			if json.Unmarshal(data, owner) != nil {
				continue
			}
			raw, err = checkpointBudget(raw, owner)
			if err != nil {
				return nil, err
			}
		}
		if m := decodeMonitor(raw, detail); m != nil {
			out[id] = m
		}
	}
	return out, nil
}
