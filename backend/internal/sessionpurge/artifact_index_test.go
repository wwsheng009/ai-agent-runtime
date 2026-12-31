package sessionpurge

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
)

func TestPurgeArtifactIndexes(t *testing.T) {
	for _, layout := range []string{"legacy", "external"} {
		t.Run(layout, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "artifacts.sqlite")
			if layout == "legacy" {
				createSQL(t, path, []string{
					`CREATE TABLE artifacts(id TEXT PRIMARY KEY, session_id TEXT, tool_name TEXT, tool_call_id TEXT,
						summary TEXT, content TEXT, metadata_json TEXT, created_at TEXT)`,
					`CREATE VIRTUAL TABLE artifacts_fts USING fts5(id UNINDEXED, session_id UNINDEXED, tool_name, content)`,
					`INSERT INTO artifacts_fts VALUES('keep','old','view','mismatch')`,
				})
			}
			s, err := artifact.NewStore(&artifact.StoreConfig{Path: path})
			require.NoError(t, err)
			defer s.Close()
			for _, id := range []string{"old", "keep"} {
				_, err = s.Put(ctx, artifact.Record{SessionID: id, ID: id, Content: id + " marker"})
				require.NoError(t, err)
			}
			require.NoError(t, s.Close())
			const matches = `SELECT count(*) FROM artifacts_fts WHERE artifacts_fts MATCH ?`
			for _, dry := range []bool{true, false} {
				report, err := purgeArtifactsStore(ctx, path, []string{"old"}, Options{DryRun: dry})
				require.NoError(t, err)
				require.Contains(t, report.Tables, TableResult{Table: "artifacts", Rows: 1})
				if layout == "legacy" {
					require.Contains(t, report.Tables, TableResult{Table: "artifacts_fts", Rows: 1})
					require.Equal(t, int64(1), queryInt(t, path, matches, "mismatch"))
				} else {
					execSQL(t, path, `INSERT INTO artifacts_fts(artifacts_fts, rank) VALUES('integrity-check', 1)`)
				}
				var want int64
				if dry {
					want = 1
				}
				require.Equal(t, want, queryInt(t, path, matches, "old"))
				require.Equal(t, int64(1), queryInt(t, path, matches, "keep"))
			}
		})
	}
}
