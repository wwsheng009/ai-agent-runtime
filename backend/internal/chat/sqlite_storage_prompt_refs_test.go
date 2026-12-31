package chat

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func newPromptRefStore(t *testing.T) *SQLiteSessionStorage {
	t.Helper()
	return newTestSQLiteSessionStorage(t, func(cfg *PersistentSessionStorageConfig) {
		cfg.WritePromptReferences = true
		cfg.MaxInlineMessageBytes = 32 << 10
	})
}

func TestPromptReferencesMixedProjection(t *testing.T) {
	ctx := context.Background()
	store := newPromptRefStore(t)
	session := NewSession("refs")
	repeated := *types.NewUserMessage(strings.Repeat("repeat", 1000))
	session.AddMessage(repeated)
	session.AddMessage(*types.NewAssistantMessage("small"))
	session.AddMessage(repeated)
	require.NoError(t, store.Save(ctx, session))
	require.NoError(t, store.AddMessage(ctx, session.ID, *types.NewAssistantMessage(strings.Repeat("external", 5000))))
	loaded, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, loaded.History, 4)
	require.Equal(t, repeated.Content, loaded.History[0].Content)
	require.Equal(t, repeated.Content, loaded.History[2].Content)
	require.Len(t, loaded.History[3].Content, 40000)
	loaded.AddMessage(*types.NewUserMessage(strings.Repeat("append", 1000)))
	require.NoError(t, store.Update(ctx, loaded))

	var seqs string
	var logical, inline int
	require.NoError(t, store.db.QueryRow(`
		SELECT group_concat(COALESCE(ref_seq,0)), SUM(byte_count), SUM(length(payload_json))
		FROM (SELECT * FROM session_prompt_messages WHERE session_id=? ORDER BY position)
	`, session.ID).Scan(&seqs, &logical, &inline))
	require.Equal(t, "1,0,3,0,5", seqs)
	require.GreaterOrEqual(t, logical-inline, 18000)
	t.Logf("prompt logical=%d inline=%d", logical, inline)

	// The projection survives an out-of-band canonical dedupe (which leaves a seq hole).
	_, err = store.db.Exec(`DELETE FROM session_messages WHERE session_id=? AND seq=1`, session.ID)
	require.NoError(t, err)
	resumed, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, loaded.History, resumed.History)
	require.NoError(t, store.ClearMessages(ctx, session.ID))
	resumed, err = store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Empty(t, resumed.History)
}

func TestPromptReferencesRetainCompactionAndSnapshot(t *testing.T) {
	ctx := context.Background()
	store := newPromptRefStore(t)
	session := NewSession("refs")
	session.AddMessage(*types.NewUserMessage("old"))
	session.AddMessage(*types.NewAssistantMessage(strings.Repeat("retained", 1000)))
	require.NoError(t, store.Save(ctx, session))
	summary := *types.NewSystemMessage(strings.Repeat("summary", 1000))
	summary.Metadata["context_stage"] = "compaction"
	session.ReplaceHistory([]types.Message{summary, session.History[1]})
	session.MarkHistoryReplaced()
	require.NoError(t, store.Update(ctx, session))
	var refs int
	require.NoError(t, store.db.QueryRow(`SELECT COUNT(*) FROM session_prompt_messages WHERE ref_seq=2`).Scan(&refs))
	require.Equal(t, 1, refs)

	path := filepath.Join(t.TempDir(), "snapshot.sqlite")
	require.NoError(t, store.SnapshotSession(ctx, session.ID, path))
	require.NoError(t, store.ClearMessages(ctx, session.ID))
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM session_prompt_messages WHERE length(payload_json)=byte_count`).Scan(&refs))
	require.Equal(t, 2, refs)
	require.Equal(t, sqliteTableColumns(t, store.db, "session_prompt_messages"), sqliteTableColumns(t, db, "session_prompt_messages"))
	reopened, err := NewSQLiteSessionStorage(PersistentSessionStorageConfig{Path: path})
	require.NoError(t, err)
	defer reopened.CloseStorage()
	resumed, err := reopened.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, session.History, resumed.History)
}

func TestPromptReferencesFailClosed(t *testing.T) {
	ctx := context.Background()
	for name, corrupt := range map[string]string{
		"generation": `UPDATE sessions SET session_generation=session_generation+1`,
		"missing":    `UPDATE session_prompt_messages SET ref_seq=999 WHERE position=1`,
		"digest":     `UPDATE session_prompt_messages SET ref_sha256=hex(zeroblob(32)) WHERE position=1`,
		"bytes":      `DROP TRIGGER restore_prompt_before_rewrite; UPDATE session_messages SET payload_json=zeroblob(byte_count) WHERE seq=2`,
	} {
		t.Run(name, func(t *testing.T) {
			store := newPromptRefStore(t)
			session := NewSession("refs")
			session.AddMessage(*types.NewUserMessage("start"))
			session.AddMessage(*types.NewAssistantMessage(strings.Repeat("large", 1000)))
			require.NoError(t, store.Save(ctx, session))
			_, err := store.db.Exec(corrupt)
			require.NoError(t, err)
			_, err = store.Load(ctx, session.ID)
			require.ErrorContains(t, err, "invalid prompt reference")
			err = store.AddMessage(ctx, session.ID, *types.NewUserMessage("later"))
			require.ErrorContains(t, err, "invalid prompt reference")
			session.History[0].Content = "different"
			require.Error(t, store.Update(ctx, session))
			path := filepath.Join(t.TempDir(), "broken.sqlite")
			require.ErrorContains(t, store.SnapshotSession(ctx, session.ID, path), "invalid prompt reference")
			require.NoFileExists(t, path)
			var n int
			require.NoError(t, store.db.QueryRow(`SELECT count(*) FROM session_messages`).Scan(&n))
			require.Equal(t, 2, n)
		})
	}
}

func TestPromptReferencesVersionAndRollback(t *testing.T) {
	ctx := context.Background()
	legacy := newTestSQLiteSessionStorage(t, nil)
	cfg := legacy.cfg
	cfg.WritePromptReferences = true
	other, err := NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	defer other.CloseStorage()
	require.False(t, other.promptRefSchema, "the flag must not migrate a v9 database")
	version, err := other.userVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 9, version)

	store := newPromptRefStore(t)
	session := NewSession("refs")
	session.AddMessage(*types.NewUserMessage(strings.Repeat("kept", 1000)))
	require.NoError(t, store.Save(ctx, session))
	_, err = store.db.Exec(`CREATE TRIGGER fail_ref BEFORE INSERT ON session_prompt_messages
		WHEN NEW.ref_seq=2 BEGIN SELECT RAISE(ABORT,'ref rejected'); END`)
	require.NoError(t, err)
	next := *types.NewAssistantMessage(strings.Repeat("next", 1000))
	require.ErrorContains(t, store.AddMessage(ctx, session.ID, next), "ref rejected")
	n, err := store.MessageCount(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	cfg = store.cfg
	cfg.WritePromptReferences = false
	disabled, err := NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	defer disabled.CloseStorage()
	require.NoError(t, disabled.AddMessage(ctx, session.ID, next))
	mixed, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, []types.Message{session.History[0], next}, mixed.History)
	require.NoError(t, store.db.QueryRow(`SELECT count(*) FROM session_prompt_messages WHERE ref_seq IS NOT NULL`).Scan(&n))
	require.Equal(t, 1, n)
}

func TestPromptReferencesStorageParity(t *testing.T) {
	ctx := context.Background()
	source := NewSession("refs")
	for i := 0; i < 32; i++ {
		call := fmt.Sprintf("call-%d", i)
		assistant := *types.NewAssistantMessage("using tool")
		assistant.ToolCalls = []types.ToolCall{{ID: call, Name: "read"}}
		source.AddMessage(assistant)
		source.AddMessage(*types.NewToolMessage(call, strings.Repeat("tool data ", 2000)))
	}
	var pages [2]int
	var history []types.Message
	for i, store := range []*SQLiteSessionStorage{newTestSQLiteSessionStorage(t, nil), newPromptRefStore(t)} {
		session := *source
		require.NoError(t, store.Save(ctx, &session))
		loaded, err := store.Load(ctx, session.ID)
		require.NoError(t, err)
		if i == 0 {
			history = loaded.History
		} else {
			require.Equal(t, history, loaded.History)
		}
		var check string
		require.NoError(t, store.db.QueryRow(`PRAGMA quick_check`).Scan(&check))
		require.Equal(t, "ok", check)
		require.NoError(t, store.db.QueryRow(`SELECT (page_count-freelist_count)*page_size
			FROM pragma_page_count, pragma_freelist_count, pragma_page_size`).Scan(&pages[i]))
		loaded.ReplaceHistory(loaded.History[:8])
		loaded.MarkHistoryTruncated()
		require.NoError(t, store.Update(ctx, loaded))
		resumed, err := store.Load(ctx, session.ID)
		require.NoError(t, err)
		require.Equal(t, history[:8], resumed.History)
	}
	t.Logf("64 messages: used bytes inline=%d refs=%d", pages[0], pages[1])
	require.Less(t, pages[1], pages[0])
}
