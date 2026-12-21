package agentmailbox

import (
	"context"
	"fmt"
	"strings"
	"time"
)

var _ DurableDirectCloseStore = (*SQLiteStore)(nil)

func (s *SQLiteStore) BeginDirectClose(ctx context.Context, key DirectExecutionKey, reason string) (DirectCloseIntent, error) {
	key, err := key.normalize()
	if err != nil {
		return DirectCloseIntent{}, err
	}
	intent := DirectCloseIntent{Key: key, RequestID: "close-" + key.messageID(), Reason: strings.TrimSpace(reason), Phase: DirectClosePhaseRequested}
	if s == nil || s.db == nil || intent.Reason == "" {
		return DirectCloseIntent{}, fmt.Errorf("agentmailbox: initialized durable store and close reason required")
	}
	// A rollback before acceptance must not be turned into a close obligation.
	// The required check and intent insertion share one SQLite statement.
	_, err = s.db.ExecContext(ctx, `INSERT INTO agent_mailbox_direct_close_intents
 (parent_session_id, origin_turn_id, task_id, execution_generation, request_id, reason, phase, updated_at)
 SELECT ?, ?, ?, ?, ?, ?, ?, ?
  WHERE EXISTS (SELECT 1 FROM agent_mailbox_required_tasks WHERE parent_session_id = ? AND turn_id = ? AND task_id = ?)
    AND (
      EXISTS (
       SELECT 1 FROM agent_mailbox_direct_execution_bindings
       WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?
      ) OR NOT EXISTS (
       SELECT 1 FROM agent_mailbox_direct_execution_bindings
       WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ?
      )
     )
     AND NOT EXISTS (
       SELECT 1 FROM agent_mailbox_purge_fences
       WHERE parent_session_id = ?
     )
  ON CONFLICT(parent_session_id, origin_turn_id, task_id, execution_generation) DO NOTHING`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration,
		intent.RequestID, intent.Reason, intent.Phase, formatMailboxTime(time.Now().UTC()),
		key.ParentSessionID, key.OriginTurnID, key.TaskID,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration,
		key.ParentSessionID, key.OriginTurnID, key.TaskID,
		key.ParentSessionID)
	if err != nil {
		return DirectCloseIntent{}, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT request_id, reason, phase FROM agent_mailbox_direct_close_intents
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration).
		Scan(&intent.RequestID, &intent.Reason, &intent.Phase)
	return intent, err
}

func (s *SQLiteStore) HasDirectClose(ctx context.Context, key DirectExecutionKey) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("agentmailbox: durable store unavailable")
	}
	key, err := key.normalize()
	if err != nil {
		return false, err
	}
	var found bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM agent_mailbox_direct_close_intents
		WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ?
		  AND execution_generation = ?
		  AND phase <> ?
	)`, key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration, DirectClosePhaseClosed).Scan(&found)
	return found, err
}

func (s *SQLiteStore) CompleteDirectClose(ctx context.Context, key DirectExecutionKey) error {
	key, err := key.normalize()
	if err != nil {
		return err
	}
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: durable store unavailable")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE agent_mailbox_direct_close_intents SET phase = 'closed', updated_at = ?
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?
AND EXISTS (SELECT 1 FROM agent_mailbox_direct_terminals t
 WHERE t.parent_session_id = ? AND t.origin_turn_id = ? AND t.task_id = ? AND t.execution_generation = ?)`,
		formatMailboxTime(time.Now().UTC()),
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return fmt.Errorf("agentmailbox: close has no durable intent/terminal (updated=%d, err=%v)", count, err)
	}
	return nil
}
