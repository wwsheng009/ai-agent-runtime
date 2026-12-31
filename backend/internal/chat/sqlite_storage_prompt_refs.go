package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Only used to create a new database or a session snapshot, never to convert
// an existing history. A reference owns its position, not another copy of the
// payload. byte_count is always the logical size, including for export limits.
const promptRefSchemaDDL = `
ALTER TABLE %[1]s.session_prompt_messages ADD COLUMN ref_seq INTEGER;
ALTER TABLE %[1]s.session_prompt_messages ADD COLUMN ref_generation INTEGER;
ALTER TABLE %[1]s.session_prompt_messages ADD COLUMN ref_sha256 TEXT CHECK (
  (ref_seq IS NULL AND ref_generation IS NULL AND ref_sha256 IS NULL) OR
  (ref_seq IS NOT NULL AND ref_seq > 0 AND ref_generation IS NOT NULL AND ref_generation > 0
   AND ref_sha256 IS NOT NULL AND length(ref_sha256)=64 AND length(payload_json)=0)
);
CREATE INDEX %[1]s.idx_prompt_ref_seq ON session_prompt_messages(session_id, ref_seq)
  WHERE ref_seq IS NOT NULL;
-- session-dedupe can remove a single canonical row without rewriting the
-- projection. Materialize before removing or rewriting a source payload.
CREATE TRIGGER %[1]s.restore_prompt_before_delete BEFORE DELETE ON session_messages
WHEN EXISTS (SELECT 1 FROM sessions WHERE id=OLD.session_id)
` + restorePromptBytes + `
CREATE TRIGGER %[1]s.restore_prompt_before_rewrite
BEFORE UPDATE OF seq, session_id, payload_json, artifact_path, sha256, byte_count ON session_messages
` + restorePromptBytes

const restorePromptBytes = `BEGIN
  UPDATE session_prompt_messages
     SET payload_json=CASE WHEN ref_sha256=OLD.sha256 AND byte_count=length(OLD.payload_json)
                            AND ref_generation=(SELECT session_generation FROM sessions WHERE id=OLD.session_id)
                           THEN OLD.payload_json ELSE RAISE(ABORT,'invalid prompt reference') END,
         ref_seq=NULL, ref_generation=NULL, ref_sha256=NULL
   WHERE session_id=OLD.session_id AND ref_seq=OLD.seq;
END;`

func (s *SQLiteSessionStorage) finalizeSessionSchema(ctx context.Context, fresh bool) error {
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A concurrent opener may have completed initialization first. Never
	// downgrade its version or enable references on an already opened v9.
	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > sqlitePromptRefVersion {
		return fmt.Errorf("unsupported sqlite session schema version %d", version)
	}
	if version < sqliteSessionSchemaVersion {
		if fresh && version == 0 {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(promptRefSchemaDDL, "main")); err != nil {
				return fmt.Errorf("create prompt reference schema: %w", err)
			}
			version = sqlitePromptRefVersion
		} else {
			version = sqliteSessionSchemaVersion
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
			return fmt.Errorf("set sqlite session schema version: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.promptRefSchema = version == sqlitePromptRefVersion
	return nil
}

// LEFT JOIN is intentional: a broken reference must cause a hard error, not
// disappear from the model's input. The session PK and (session_id, seq)
// lookups are in the same SQLite snapshot as the projection.
const resolvedPromptSource = `
	FROM main.session_prompt_messages p
	LEFT JOIN main.session_messages m ON m.session_id=p.session_id AND m.seq=p.ref_seq
	  AND m.sha256=p.ref_sha256 AND m.byte_count=p.byte_count AND m.artifact_path IS NULL
	  AND p.ref_generation=(SELECT session_generation FROM main.sessions WHERE id=?1)
	WHERE p.session_id=?1`

const resolvedPromptPayload = `CASE WHEN p.ref_seq IS NULL THEN p.payload_json ELSE m.payload_json END`

type promptQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type promptCursor struct {
	*sql.Rows
	refs           bool
	position, size int
	payload        sql.RawBytes
	digest         sql.NullString
}

func (s *SQLiteSessionStorage) queryPromptRows(ctx context.Context, db promptQueryer, sessionID string) (*promptCursor, error) {
	query := `SELECT position, payload_json, byte_count FROM session_prompt_messages
		WHERE session_id=? ORDER BY position`
	if s.promptRefSchema {
		query = `SELECT p.position, ` + resolvedPromptPayload + `, p.byte_count, p.ref_sha256` +
			resolvedPromptSource + ` ORDER BY p.position`
	}
	rows, err := db.QueryContext(ctx, query, sessionID)
	if err != nil {
		return nil, err
	}
	return &promptCursor{Rows: rows, refs: s.promptRefSchema}, nil
}

// payload is valid only until the next Next or Close. Hash the actual bytes,
// not just the two stored digests (which could agree after a torn repair).
func (r *promptCursor) scan() error {
	if !r.refs {
		return r.Scan(&r.position, &r.payload, &r.size)
	}
	if err := r.Scan(&r.position, &r.payload, &r.size, &r.digest); err != nil {
		return err
	}
	if r.digest.Valid {
		sum := sha256.Sum256(r.payload)
		if r.payload == nil || len(r.payload) != r.size || hex.EncodeToString(sum[:]) != r.digest.String {
			return fmt.Errorf("invalid prompt reference at position %d", r.position)
		}
	}
	return nil
}

// SnapshotSession exports ordinary inline rows. Validate all references in
// the pinned read transaction before copying via INSERT ... SELECT.
func (s *SQLiteSessionStorage) preparePromptSnapshot(ctx context.Context, conn *sql.Conn, sessionID string) error {
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(promptRefSchemaDDL, "snapshot")); err != nil {
		return fmt.Errorf("create snapshot prompt reference schema: %w", err)
	}
	rows, err := s.queryPromptRows(ctx, conn, sessionID)
	if err != nil {
		return err
	}
	defer rows.Close()
	return rows.verifyRemainingRefs()
}

// Do not let an early prefix mismatch hide a broken tail before a rebuild.
func (r *promptCursor) verifyRemainingRefs() error {
	if !r.refs {
		return nil
	}
	for r.Next() {
		if err := r.scan(); err != nil {
			return err
		}
	}
	return r.Err()
}

const inlinePromptInsert = `INSERT INTO session_prompt_messages(session_id, position, payload_json, byte_count)
	VALUES (?, ?, ?, ?)`

// Sequence alignment is only a hint. The PK lookup must prove exact bytes,
// digest and size, not just message identity. Holes, transformed messages and
// external artifacts fall back to inline in the very same INSERT.
const refPromptInsert = `
	INSERT INTO session_prompt_messages(session_id, position, payload_json, byte_count,
	                                    ref_seq, ref_generation, ref_sha256)
	SELECT ?1, ?2, CASE WHEN m.seq IS NULL THEN ?3 ELSE x'' END, ?4,
	       m.seq, CASE WHEN m.seq IS NOT NULL THEN s.session_generation END, m.sha256
	FROM sessions s
	LEFT JOIN session_messages m ON m.session_id=s.id AND m.seq=?5 AND s.session_generation>0
	  AND m.sha256=?6 AND m.byte_count=?4 AND m.artifact_path IS NULL AND m.payload_json=?3
	WHERE s.id=?1`

func (s *SQLiteSessionStorage) promptInsertSQL() string {
	if s.promptRefSchema && s.cfg.WritePromptReferences {
		return refPromptInsert
	}
	return inlinePromptInsert
}

func checkPromptInsert(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("expected one prompt projection row, inserted %d", n)
	}
	return nil
}

func (s *SQLiteSessionStorage) promptInsertArgs(sessionID string, position, seq int, message types.Message, payload []byte) []any {
	if !s.promptRefSchema || !s.cfg.WritePromptReferences {
		return []any{sessionID, position, payload, len(payload)}
	}
	var hint, digest any
	if seq > 0 && len(payload) >= 1024 && len(payload) <= s.cfg.MaxInlineMessageBytes && !types.IsCompactionMessage(message) {
		sum := sha256.Sum256(payload)
		hint, digest = seq, hex.EncodeToString(sum[:])
	}
	return []any{sessionID, position, payload, len(payload), hint, digest}
}
