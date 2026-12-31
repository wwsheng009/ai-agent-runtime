package artifact

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
)

type artifactIndex int

const (
	indexNone artifactIndex = iota
	indexLegacy
	indexExternal
)

// v6 assigns an explicit, stable integer key. External FTS only owns the
// postings; artifact IDs and ownership always come from the content table.
// Rebuild from that table, never from the possibly incomplete v5 index.
func externalIndexMigration() migrate.Migration {
	return migrate.Migration{
		Version: 6, Name: "artifacts_external_fts",
		UpSQL: `
			CREATE TABLE artifacts_v6 (
				docid INTEGER PRIMARY KEY,
				id TEXT NOT NULL UNIQUE,
				session_id TEXT NOT NULL,
				tool_name TEXT NOT NULL,
				tool_call_id TEXT,
				summary TEXT,
				content TEXT NOT NULL,
				metadata_json TEXT NOT NULL DEFAULT '{}',
				created_at TEXT NOT NULL
			);
			INSERT INTO artifacts_v6(id, session_id, tool_name, tool_call_id, summary, content, metadata_json, created_at)
			SELECT id, session_id, tool_name, tool_call_id, summary, content, metadata_json, created_at FROM artifacts;
			DROP TABLE IF EXISTS artifacts_fts;
			DROP TABLE artifacts;
			ALTER TABLE artifacts_v6 RENAME TO artifacts;
			CREATE INDEX idx_artifacts_session_created ON artifacts(session_id, created_at DESC);
			CREATE VIRTUAL TABLE artifacts_fts USING fts5(
				tool_name, content, content='artifacts', content_rowid='docid'
			);
			CREATE TRIGGER artifacts_fts_ai AFTER INSERT ON artifacts BEGIN
				INSERT INTO artifacts_fts(rowid, tool_name, content) VALUES(new.docid, new.tool_name, new.content);
			END;
			CREATE TRIGGER artifacts_fts_ad AFTER DELETE ON artifacts BEGIN
				INSERT INTO artifacts_fts(artifacts_fts, rowid, tool_name, content)
				VALUES('delete', old.docid, old.tool_name, old.content);
			END;
			CREATE TRIGGER artifacts_fts_au AFTER UPDATE ON artifacts BEGIN
				INSERT INTO artifacts_fts(artifacts_fts, rowid, tool_name, content)
				VALUES('delete', old.docid, old.tool_name, old.content);
				INSERT INTO artifacts_fts(rowid, tool_name, content) VALUES(new.docid, new.tool_name, new.content);
			END;
			INSERT INTO artifacts_fts(artifacts_fts) VALUES('rebuild');
			INSERT INTO artifacts_fts(artifacts_fts, rank) VALUES('integrity-check', 1);
		`,
	}
}

func (s *Store) initArtifactSchema(ctx context.Context, base []migrate.Migration) error {
	var exists, available bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name='artifacts'),
		       EXISTS(SELECT 1 FROM pragma_module_list WHERE name='fts5')`).Scan(&exists, &available)
	if err != nil {
		return fmt.Errorf("inspect artifact database: %w", err)
	}
	// An empty migration advertises the maximum supported version without
	// scheduling a table rewrite on an existing database (even for a read).
	upgrade := externalIndexMigration()
	next := migrate.Migration{Version: upgrade.Version, Name: upgrade.Name}
	if !exists && available {
		next.Apply = func(ctx context.Context, tx *sql.Tx) error {
			// Recheck under the migration's write lock. A concurrent legacy
			// opener could have finished its own initialization after our probe.
			var legacy bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(SELECT 1 FROM artifacts)
				    OR EXISTS(SELECT 1 FROM sqlite_master WHERE name='artifacts_fts')`).Scan(&legacy); err != nil {
				return err
			}
			if legacy {
				return fmt.Errorf("artifact database initialized concurrently; reopen without upgrading")
			}
			_, err := tx.ExecContext(ctx, upgrade.UpSQL)
			return err
		}
	}
	if err := migrate.Apply(ctx, s.db, append(base, next)); err != nil {
		return err
	}
	var external, indexed bool
	var triggers int
	err = s.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=?),
		       EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='artifacts_fts'),
		       (SELECT count(*) FROM sqlite_master WHERE type='trigger' AND tbl_name='artifacts'
		        AND name IN ('artifacts_fts_ai','artifacts_fts_ad','artifacts_fts_au'))`, next.Version).
		Scan(&external, &indexed, &triggers)
	if err != nil {
		return fmt.Errorf("inspect artifact index: %w", err)
	}
	switch {
	case external && (!indexed || triggers != 3):
		return fmt.Errorf("artifact external index or sync triggers missing")
	case external && available:
		s.index = indexExternal
	case indexed && available:
		s.index = indexLegacy
	}
	return nil
}
