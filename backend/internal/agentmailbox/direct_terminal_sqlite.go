package agentmailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

var _ DirectTerminalStore = (*SQLiteStore)(nil)

const messageColumns = `parent_session_id, seq, message_id, origin_turn_id, execution_generation, task_id, child_id, display_name,
 kind, status, summary, result_ref, result_body, partial, error_class, retryable, created_at`

func (s *SQLiteStore) ReadDirectTerminal(ctx context.Context, key DirectExecutionKey) (Message, bool, error) {
	if s == nil || s.db == nil {
		return Message{}, false, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	key, err := key.normalize()
	if err != nil {
		return Message{}, false, err
	}
	message, found, err := readDirectTerminal(ctx, s.db, key)
	if err != nil || found {
		return message, found, err
	}
	return findLegacyDirectTerminal(ctx, s.db, key)
}

type directTerminalReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readDirectTerminal(ctx context.Context, reader directTerminalReader, key DirectExecutionKey) (Message, bool, error) {
	var payload string
	err := reader.QueryRowContext(ctx, `SELECT payload_json FROM agent_mailbox_direct_terminals
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, err
	}
	message, err := decodeDirectTerminal(payload)
	return message, err == nil, err
}

func findLegacyDirectTerminal(ctx context.Context, db *sql.DB, key DirectExecutionKey) (Message, bool, error) {
	var winner Message
	rows, err := db.QueryContext(ctx, `SELECT `+messageColumns+` FROM agent_mailbox_messages
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND kind = ?`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, string(KindTerminal))
	if err != nil {
		return Message{}, false, err
	}
	for rows.Next() {
		message, scanErr := scanMessage(rows)
		if scanErr != nil {
			_ = rows.Close()
			return Message{}, false, scanErr
		}
		if err := selectDirectTerminal(key, &winner, message); err != nil {
			_ = rows.Close()
			return Message{}, false, err
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil || winner.MessageID != "" {
		return winner, winner.MessageID != "", err
	}
	rows, err = db.QueryContext(ctx, `SELECT payload_json FROM agent_mailbox_outbox WHERE parent_session_id = ?`, key.ParentSessionID)
	if err != nil {
		return Message{}, false, err
	}
	for rows.Next() {
		var payload string
		if err = rows.Scan(&payload); err != nil {
			_ = rows.Close()
			return Message{}, false, err
		}
		message, decodeErr := decodeDirectTerminal(payload)
		if decodeErr != nil {
			_ = rows.Close()
			return Message{}, false, decodeErr
		}
		if err := selectDirectTerminal(key, &winner, message); err != nil {
			_ = rows.Close()
			return Message{}, false, err
		}
	}
	err = rows.Err()
	_ = rows.Close()
	return winner, winner.MessageID != "", err
}

func (s *SQLiteStore) CommitDirectTerminal(ctx context.Context, candidate Message) (Message, bool, error) {
	if s == nil || s.db == nil {
		return Message{}, false, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	candidate, key, err := normalizeDirectTerminal(candidate)
	if err != nil {
		return Message{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return Message{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureMailboxSessionWritableTx(ctx, tx, key.ParentSessionID); err != nil {
		return Message{}, false, err
	}
	winner, found, err := readDirectTerminal(ctx, tx, key)
	if err != nil {
		return Message{}, false, err
	}
	// Upgrade compatibility must be checked INSIDE the arbitration transaction,
	// including outbox rows already marked published (possibly only attention).
	rows, err := tx.QueryContext(ctx, `SELECT `+messageColumns+` FROM agent_mailbox_messages
WHERE parent_session_id = ? AND task_id = ? AND kind = ?`, key.ParentSessionID, key.TaskID, string(KindTerminal))
	if err != nil {
		return Message{}, false, err
	}
	for rows.Next() {
		message, scanErr := scanMessage(rows)
		if scanErr != nil {
			_ = rows.Close()
			return Message{}, false, scanErr
		}
		if err = selectDirectTerminal(key, &winner, message); err != nil {
			_ = rows.Close()
			return Message{}, false, err
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return Message{}, false, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT payload_json FROM agent_mailbox_outbox WHERE parent_session_id = ?`, key.ParentSessionID)
	if err != nil {
		return Message{}, false, err
	}
	for rows.Next() {
		var payload string
		if err = rows.Scan(&payload); err == nil {
			var message Message
			message, err = decodeDirectTerminal(payload)
			if err == nil {
				err = selectDirectTerminal(key, &winner, message)
			}
		}
		if err != nil {
			_ = rows.Close()
			return Message{}, false, err
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return Message{}, false, err
	}
	inserted := winner.MessageID == ""
	if inserted {
		winner = candidate
	}
	winner.Seq = 0
	payload, err := marshalStoredMessage(winner)
	if err != nil {
		return Message{}, false, err
	}
	if !found {
		if _, err = tx.ExecContext(ctx, `INSERT INTO agent_mailbox_direct_terminals
 (parent_session_id, origin_turn_id, task_id, execution_generation, message_id, payload_json)
 VALUES (?, ?, ?, ?, ?, ?)`, key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration, winner.MessageID, string(payload)); err != nil {
			return Message{}, false, err
		}
	}
	storedMessage, storedErr := scanMessage(tx.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM agent_mailbox_messages
WHERE parent_session_id = ? AND message_id = ?`, winner.ParentSessionID, winner.MessageID))
	if storedErr != nil && !errors.Is(storedErr, sql.ErrNoRows) {
		return Message{}, false, storedErr
	}
	if storedErr == nil && !SameMessagePayload(storedMessage, winner) {
		return Message{}, false, ErrMessageConflict
	}
	if storedErr == nil {
		if err = tx.Commit(); err != nil {
			return Message{}, false, err
		}
		return storedMessage, false, nil
	}
	// Even an adopted published row is safe to replay with its original id.
	// Append validates the payload and preserves the original seq on duplicates.
	var existingOutboxPayload string
	outboxErr := tx.QueryRowContext(ctx, `
SELECT payload_json FROM agent_mailbox_outbox WHERE message_id = ?`, winner.MessageID).
		Scan(&existingOutboxPayload)
	if outboxErr == nil {
		if err = validateOutboxPayloadMatch(winner.MessageID, existingOutboxPayload, winner); err != nil {
			return Message{}, false, err
		}
	} else if !errors.Is(outboxErr, sql.ErrNoRows) {
		return Message{}, false, outboxErr
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO agent_mailbox_outbox
(message_id, parent_session_id, payload_json, created_at) VALUES (?, ?, ?, ?)
ON CONFLICT(message_id) DO NOTHING`,
		winner.MessageID, winner.ParentSessionID, string(payload), formatMailboxTime(winner.CreatedAt)); err != nil {
		return Message{}, false, err
	}
	if err = tx.Commit(); err != nil {
		// The caller can resolve an ambiguous commit with ReadDirectTerminal(K).
		return Message{}, false, err
	}
	return winner, inserted, nil
}
