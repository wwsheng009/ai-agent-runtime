package chat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

func insertCompactLedgerTx(ctx context.Context, tx *sql.Tx, s *Session) error {
	intent := s.writeSource.ledger
	if intent == nil || intent.Destination == "" {
		return nil // No durable artifact store.
	}
	if intent.SessionID != s.ID || strings.TrimSpace(intent.OperationID) == "" {
		return errors.New("chat: invalid compact ledger identity")
	}
	payload, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `
INSERT INTO session_compact_ledger_outbox
    (session_id, session_generation, user_id, operation_id, destination, payload)
SELECT id, session_generation, user_id, ?, ?, ? FROM sessions
WHERE id = ? AND user_id = ? AND purge_state = 'active'
RETURNING session_generation`, intent.OperationID, intent.Destination, payload, s.ID, s.UserID).Scan(&s.SessionGeneration)
}

func (s *SQLiteSessionStorage) bindCommittedIntents(session *Session) {
	source := session.writeSource
	if !session.HistoryReplaced || source == nil {
		return
	}
	if source.refresh != nil {
		source.refresh.SessionGeneration = session.SessionGeneration
	}
	if intent := source.ledger; intent != nil && intent.Destination != "" {
		id, user, generation := session.ID, session.UserID, session.SessionGeneration
		intent.Dispatch = func(ctx context.Context, manager *contextmgr.Manager) error {
			return s.recoverCompactLedger(ctx, id, user, generation, manager)
		}
	}
}

func discardCompactIntentsTx(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_compact_ledger_outbox WHERE session_id = ?`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM session_compact_refresh_outbox WHERE session_id = ?`, id)
	return err
}

// RecoverCompactLedger retries only on the next use of the owning session
// with the same artifact destination. Never open a path supplied by a row.
func RecoverCompactLedger(ctx context.Context, store SessionStorage, session *Session, manager *contextmgr.Manager) {
	if session == nil || session.SessionGeneration <= 0 || manager.CompactionDestination() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if lazy, ok := store.(*lazySessionStorage); ok {
		var err error
		store, err = lazy.ensure(ctx)
		if err != nil {
			logpkg.Warnf("compact ledger storage unavailable: %v", err)
			return
		}
	}
	if db, ok := store.(*SQLiteSessionStorage); ok {
		if err := db.recoverCompactLedger(ctx, session.ID, session.UserID, session.SessionGeneration, manager); err != nil {
			logpkg.Warnf("compact ledger recovery deferred: session=%s error=%v", session.ID, err)
		}
	}
}

func (s *SQLiteSessionStorage) recoverCompactLedger(ctx context.Context, id, user string, generation int64, manager *contextmgr.Manager) error {
	dest := manager.CompactionDestination()
	// Release the session connection before writing artifacts. Replaying
	// after a lost ack is safe: checkpoints compare payloads and facts have
	// a unique (session, kind, source_hash) identity.
	for i := 0; i < 16; i++ {
		var operation string
		var payload []byte
		err := s.db.QueryRowContext(ctx, `
SELECT o.operation_id, o.payload FROM session_compact_ledger_outbox o
JOIN sessions s ON s.id = o.session_id AND s.user_id = o.user_id AND s.session_generation = o.session_generation
WHERE o.session_id = ? AND o.user_id = ? AND o.session_generation = ? AND o.destination = ?
  AND s.purge_state = 'active' ORDER BY o.rowid LIMIT 1`, id, user, generation, dest).Scan(&operation, &payload)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var intent contextmgr.CompactionLedgerIntent
		decoder := json.NewDecoder(bytes.NewReader(payload))
		decoder.UseNumber()
		if err := decoder.Decode(&intent); err != nil {
			return err
		}
		if intent.OperationID != operation || intent.SessionID != id || intent.Destination != dest {
			return errors.New("chat: compact ledger identity mismatch")
		}
		if err := manager.PublishCompactionLedger(ctx, &intent); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `
DELETE FROM session_compact_ledger_outbox
WHERE session_id = ? AND user_id = ? AND session_generation = ? AND destination = ? AND operation_id = ?`,
			id, user, generation, dest, operation); err != nil {
			return err
		}
	}
	return nil
}
