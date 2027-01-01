package chat

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

func TestSessionMonitorBatch(t *testing.T) {
	for _, backend := range []string{"sqlite", "file", "memory"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			var store SessionStorage = NewInMemoryStorage()
			switch backend {
			case "sqlite":
				db, err := NewSQLiteSessionStorage(PersistentSessionStorageConfig{Path: filepath.Join(t.TempDir(), "s.db")})
				require.NoError(t, err)
				defer db.CloseStorage()
				store = db
			case "file":
				f, err := NewFileStorage(t.TempDir())
				require.NoError(t, err)
				store = f
			}
			var ids []string
			for i, user := range []string{"u", "other", "u", "u", "u"} {
				s := NewSession(user)
				s.SetContext("private", "private-prompt")
				if i == 3 {
					s.ExpiresAt = new(time.Now().Add(-time.Hour))
				}
				require.NoError(t, store.Save(ctx, s))
				ids = append(ids, s.ID)
				r := historyguard.BudgetRequest{Provider: "p", Thread: s.ID, TurnID: "private-turn", Policy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(95)}}
				a, err := r.Reserve(WithBudgetOwner(ctx, store, s.ID), historyguard.Send{Bytes: 42})
				require.NoError(t, err)
				require.NoError(t, a.Finish(ctx, historyguard.Outcome{Success: true}))
			}
			require.NoError(t, store.Delete(ctx, ids[4]))
			reader := store.(MonitorReader)
			visible := func(s *Session) bool { return s.UserID == "u" }
			list, err := reader.ReadSessionMonitors(ctx, ids, false, visible)
			require.NoError(t, err)
			detail, err := reader.ReadSessionMonitors(ctx, ids, true, visible)
			require.NoError(t, err)
			require.Len(t, list, 2)
			require.Len(t, detail, 2)
			for _, id := range []string{ids[0], ids[2]} {
				require.NotNil(t, list[id])
				require.NotNil(t, detail[id])
				require.Equal(t, detail[id].Revision, list[id].Revision)
				require.Equal(t, detail[id].Current, list[id].Current)
				require.Empty(t, list[id].Requests)
				require.Empty(t, list[id].RecentTurns)
				require.Len(t, detail[id].Requests, 1)
				require.Equal(t, &historyguard.MonitorTurn{Sends: 1}, detail[id].RecentTurns[1])
				require.Equal(t, 94, list[id].Current.Calls.Remaining)
				data, err := json.Marshal(detail[id])
				require.NoError(t, err)
				require.NotContains(t, string(data), id)
				require.NotContains(t, string(data), "private-turn")
				require.NotContains(t, string(data), "private-prompt")
			}
		})
	}
}

func TestSessionMonitorLegacyReadOnly(t *testing.T) {
	ctx := context.Background()
	cfg := PersistentSessionStorageConfig{Backend: SessionStorageBackendSQLite, Path: filepath.Join(t.TempDir(), "old.db")}
	db, err := NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	require.NoError(t, db.CloseStorage())
	s, err := OpenPersistentSessionStorage(cfg)
	require.NoError(t, err)
	lazy := s.(*lazySessionStorage)
	defer lazy.CloseStorage()
	got, err := lazy.ReadSessionMonitors(ctx, []string{"old"}, true, func(*Session) bool { return true })
	require.NoError(t, err)
	require.Empty(t, got)
	require.Nil(t, lazy.inner, "read-only diagnostics must not open a writer")
	ro, err := sqliteutil.OpenReadOnly(ctx, cfg.Path)
	require.NoError(t, err)
	defer ro.Close()
	var n int
	require.NoError(t, ro.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='session_upstream_budget'`).Scan(&n))
	require.Zero(t, n)
}
