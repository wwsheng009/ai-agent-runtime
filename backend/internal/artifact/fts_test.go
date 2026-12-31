package artifact

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
)

func TestArtifactExternalFTS(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "artifacts.sqlite")
	s, err := NewStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	defer s.Close()
	for i, id := range []string{"first", "newest", "another"} {
		session := "mine"
		if id == "another" {
			session = "theirs"
		}
		_, err := s.Put(ctx, Record{
			ID: id, SessionID: session, ToolName: "inspect", Content: "原始内容 apple banana",
			CreatedAt: time.Unix(int64(i), 0),
		})
		require.NoError(t, err)
	}
	var copies int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='artifacts_fts_content'`).Scan(&copies))
	require.Zero(t, copies)
	// The LIKE fallback cannot satisfy this query.
	hits, err := s.Search(ctx, "mine", "banana AND apple", 2)
	require.NoError(t, err)
	require.Len(t, hits, 2)
	require.Equal(t, "newest", hits[0].ID)
	require.Equal(t, "first", hits[1].ID)
	verifyTerms := func(term string, expected int) {
		t.Helper()
		var n int
		require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM artifacts_fts WHERE artifacts_fts MATCH ?`, term).Scan(&n))
		require.Equal(t, expected, n)
	}
	verifyTerms("原始内容", 3)
	_, err = s.db.Exec(`UPDATE artifacts SET tool_name='rewrite',content='新的内容' WHERE id='first'`)
	require.NoError(t, err)
	verifyTerms("原始内容", 2)
	verifyTerms("新的内容", 1)
	verifyTerms("rewrite", 1)
	verifyTerms("inspect", 2)
	require.NoError(t, s.Close())

	s, err = NewStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	defer s.Close()
	hits, err = s.Search(ctx, "mine", "新的内容 AND rewrite", 1)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "first", hits[0].ID)
	_, err = s.db.Exec(`DELETE FROM artifacts WHERE id='first'`)
	require.NoError(t, err)
	verifyTerms("新的内容", 0)
	verifyTerms("rewrite", 0)
	checkArtifactIndex(t, s.db)
}

func checkArtifactIndex(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO artifacts_fts(artifacts_fts,rank) VALUES('integrity-check',1)`)
	require.NoError(t, err)
	var result string
	require.NoError(t, db.QueryRow(`PRAGMA quick_check`).Scan(&result))
	require.Equal(t, "ok", result)
}

func TestArtifactIndexFailureRollsBackPut(t *testing.T) {
	s, err := NewStore(nil)
	require.NoError(t, err)
	defer s.Close()
	_, err = s.db.Exec(`DROP TABLE artifacts_fts`)
	require.NoError(t, err)
	ctx := context.Background()
	_, err = s.Put(ctx, Record{ID: "rejected", SessionID: "mine", Content: "test"})
	require.Error(t, err)
	got, err := s.Get(ctx, "rejected")
	require.NoError(t, err)
	require.Nil(t, got)
}

func legacyArtifactStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "artifacts.sqlite")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE artifacts (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, tool_name TEXT NOT NULL,
			tool_call_id TEXT, summary TEXT, content TEXT NOT NULL,
			metadata_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL);
		CREATE VIRTUAL TABLE artifacts_fts USING fts5(id UNINDEXED, session_id UNINDEXED, tool_name, content);
		INSERT INTO artifacts VALUES('old','a','view','call','summary',CAST(x'61626320ff' AS TEXT),'{}','2026-01-01T00:00:00Z');
		INSERT INTO artifacts_fts VALUES('stale','a','view','ghost');`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, err := NewStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.ensure())
	require.Equal(t, indexLegacy, s.index)
	return s
}

func TestArtifactLegacyIndexAtomicWrite(t *testing.T) {
	ctx := context.Background()
	s := legacyArtifactStore(t)
	_, err := s.Put(ctx, Record{ID: "new", SessionID: "a", Content: "apple banana"})
	require.NoError(t, err)
	hits, err := s.Search(ctx, "a", "apple AND banana", 5)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	_, err = s.db.Exec(`DROP TABLE artifacts_fts`)
	require.NoError(t, err)
	_, err = s.Put(ctx, Record{ID: "rejected", SessionID: "a", Content: "broken"})
	require.ErrorContains(t, err, "index artifact")
	got, err := s.Get(ctx, "rejected")
	require.NoError(t, err)
	require.Nil(t, got)
	hits, err = s.Search(ctx, "a", "banana", 1)
	require.NoError(t, err)
	require.Len(t, hits, 1)
}

func TestArtifactExternalIndexMigrationRollbackAndRebuild(t *testing.T) {
	ctx := context.Background()
	s := legacyArtifactStore(t)
	verify := func(version, stale, missing int) {
		t.Helper()
		var v, a, b int
		var raw string
		require.NoError(t, s.db.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&v))
		require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM artifacts_fts WHERE artifacts_fts MATCH 'ghost'`).Scan(&a))
		require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM artifacts_fts WHERE artifacts_fts MATCH 'abc'`).Scan(&b))
		require.NoError(t, s.db.QueryRow(`SELECT hex(content) FROM artifacts WHERE id='old' AND session_id='a'`).Scan(&raw))
		require.Equal(t, "61626320FF", raw)
		require.Equal(t, []int{version, stale, missing}, []int{v, a, b})
	}
	verify(5, 1, 0)
	fail := externalIndexMigration()
	fail.UpSQL += `INSERT INTO missing_table VALUES(1);`
	require.ErrorContains(t, migrate.Apply(ctx, s.db, []migrate.Migration{fail}), "missing_table")
	verify(5, 1, 0)
	require.NoError(t, migrate.Apply(ctx, s.db, []migrate.Migration{externalIndexMigration()}))
	verify(6, 0, 1)
	checkArtifactIndex(t, s.db)
	require.ErrorIs(t, migrate.Apply(ctx, s.db, []migrate.Migration{{Version: 5}}), migrate.ErrSchemaNewer)
}
