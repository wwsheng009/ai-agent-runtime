package agentmailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

const (
	// DefaultTerminalRetention keeps consumed terminal reports long enough for
	// late result inspection while bounding long-lived parent sessions.
	DefaultTerminalRetention = 7 * 24 * time.Hour
	// DefaultProgressRetention removes consumed progress quickly: progress is
	// reconstructible/optional and must not grow without bound.
	DefaultProgressRetention = 24 * time.Hour
)

// RetentionPolicy controls one bounded compaction pass. A zero duration
// disables deletion for that message kind.
type RetentionPolicy struct {
	Now         time.Time
	TerminalAge time.Duration
	ProgressAge time.Duration
}

// RetentionResult reports the rows removed by one compaction pass.
type RetentionResult struct {
	ProgressDeleted int
	TerminalDeleted int
}

// MaintenanceStore is the optional retention/cleanup surface implemented by
// durable and in-memory mailbox stores. It is intentionally separate from
// Store so narrow readers/writers do not depend on maintenance.
type MaintenanceStore interface {
	Compact(ctx context.Context, policy RetentionPolicy) (RetentionResult, error)
	PurgeSession(ctx context.Context, parentSessionID string) error
}

var (
	_ MaintenanceStore = (*MemoryStore)(nil)
	_ MaintenanceStore = (*SQLiteStore)(nil)
)

// ErrPurgeBlocked means the mailbox still owns an obligation or an
// unpublished delivery snapshot for the session. Callers must keep the
// session and its mailbox rows and retry after the evidence converges.
var ErrPurgeBlocked = errors.New("agentmailbox: session purge blocked by unfinished obligations")

// DefaultRetentionPolicy returns the host default. Required terminal messages
// remain protected by the required-task table until the session is purged.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{
		Now:         time.Now().UTC(),
		TerminalAge: DefaultTerminalRetention,
		ProgressAge: DefaultProgressRetention,
	}
}

func normalizeRetentionPolicy(policy RetentionPolicy) RetentionPolicy {
	if policy.Now.IsZero() {
		policy.Now = time.Now().UTC()
	} else {
		policy.Now = policy.Now.UTC()
	}
	return policy
}

func requiredTaskSetMemory(store *MemoryStore, parentSessionID string) map[string]bool {
	out := make(map[string]bool)
	if store == nil {
		return out
	}
	prefix := parentSessionID + "\x00"
	for key, tasks := range store.required {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		for taskID := range tasks {
			out[taskID] = true
		}
	}
	return out
}

func (s *MemoryStore) Compact(ctx context.Context, policy RetentionPolicy) (RetentionResult, error) {
	var result RetentionResult
	if s == nil {
		return result, nil
	}
	if err := contextErr(ctx); err != nil {
		return result, err
	}
	policy = normalizeRetentionPolicy(policy)
	progressCutoff := time.Time{}
	if policy.ProgressAge > 0 {
		progressCutoff = policy.Now.Add(-policy.ProgressAge)
	}
	terminalCutoff := time.Time{}
	if policy.TerminalAge > 0 {
		terminalCutoff = policy.Now.Add(-policy.TerminalAge)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for parentSessionID, session := range s.sessions {
		if session == nil {
			continue
		}
		cursor := session.cursors[ConsumerParent]
		required := requiredTaskSetMemory(s, parentSessionID)
		filtered := session.messages[:0]
		for _, message := range session.messages {
			if message.Seq <= cursor {
				if message.Kind == KindProgress && !progressCutoff.IsZero() &&
					!message.CreatedAt.After(progressCutoff) {
					delete(s.byID, mailboxMessageKey(message.ParentSessionID, message.MessageID))
					result.ProgressDeleted++
					continue
				}
				if message.Kind == KindTerminal && !terminalCutoff.IsZero() &&
					!message.CreatedAt.After(terminalCutoff) && !required[message.TaskID] {
					delete(s.byID, mailboxMessageKey(message.ParentSessionID, message.MessageID))
					result.TerminalDeleted++
					continue
				}
			}
			filtered = append(filtered, message)
		}
		session.messages = filtered
	}
	return result, nil
}

func (s *MemoryStore) PurgeSession(ctx context.Context, parentSessionID string) error {
	if s == nil {
		return nil
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, purged := s.purgedSessions[parentSessionID]; purged {
		return nil
	}
	if err := s.validatePurgeLocked(parentSessionID); err != nil {
		return err
	}
	if session := s.sessions[parentSessionID]; session != nil {
		for _, message := range session.messages {
			delete(s.byID, mailboxMessageKey(parentSessionID, message.MessageID))
		}
	}
	delete(s.sessions, parentSessionID)
	delete(s.highWater, parentSessionID)
	prefix := parentSessionID + "\x00"
	for key := range s.required {
		if strings.HasPrefix(key, prefix) {
			delete(s.required, key)
		}
	}
	for mapKey, key := range s.directBindings {
		if key.ParentSessionID == parentSessionID {
			delete(s.directBindings, mapKey)
		}
	}
	for key := range s.directTerminals {
		if key.ParentSessionID == parentSessionID {
			delete(s.directTerminals, key)
		}
	}
	for key := range s.directCloses {
		if key.ParentSessionID == parentSessionID {
			delete(s.directCloses, key)
		}
	}
	if s.purgedSessions == nil {
		s.purgedSessions = make(map[string]struct{})
	}
	// Keep the tombstone.  A late relay/worker must not recreate mailbox
	// evidence for a session whose destructive lifecycle action already
	// committed.
	s.purgedSessions[parentSessionID] = struct{}{}
	return nil
}

func (s *MemoryStore) validatePurgeLocked(parentSessionID string) error {
	bound := make(map[string]bool)
	for _, key := range s.directBindings {
		if key.ParentSessionID != parentSessionID {
			continue
		}
		bound[key.OriginTurnID+"\x00"+key.TaskID] = true
		message, found := s.directTerminals[key]
		if !found {
			if session := s.sessions[parentSessionID]; session != nil {
				for _, candidate := range session.messages {
					if candidate.OriginTurnID == key.OriginTurnID && candidate.TaskID == key.TaskID &&
						candidate.Kind == KindTerminal && effectiveExecutionGeneration(candidate) == key.ExecutionGeneration {
						message, found = candidate, true
						break
					}
				}
			}
		}
		if !found || message.Kind != KindTerminal {
			return fmt.Errorf("%w: required execution %+v has no durable terminal", ErrPurgeBlocked, key)
		}
	}
	prefix := parentSessionID + "\x00"
	for key, tasks := range s.required {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		for taskID := range tasks {
			if bound[strings.TrimPrefix(key, prefix)+"\x00"+taskID] {
				continue // Every generation was checked above, not just this task ID.
			}
			if !s.hasTerminalLocked(parentSessionID, taskID) {
				return fmt.Errorf("%w: required task %s has no durable terminal", ErrPurgeBlocked, taskID)
			}
		}
	}
	for key, intent := range s.directCloses {
		if key.ParentSessionID == parentSessionID && intent.Phase != DirectClosePhaseClosed {
			return fmt.Errorf("%w: close intent %s is still %s", ErrPurgeBlocked, intent.RequestID, intent.Phase)
		}
	}
	return nil
}

func (s *MemoryStore) hasTerminalLocked(parentSessionID, taskID string) bool {
	for key, message := range s.directTerminals {
		if key.ParentSessionID == parentSessionID && key.TaskID == taskID &&
			message.Kind == KindTerminal {
			return true
		}
	}
	if session := s.sessions[parentSessionID]; session != nil {
		for _, message := range session.messages {
			if message.TaskID == taskID && message.Kind == KindTerminal {
				return true
			}
		}
	}
	return false
}

func (s *SQLiteStore) Compact(ctx context.Context, policy RetentionPolicy) (RetentionResult, error) {
	var result RetentionResult
	if s == nil || s.db == nil {
		return result, nil
	}
	if err := contextErr(ctx); err != nil {
		return result, err
	}
	policy = normalizeRetentionPolicy(policy)
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()

	if policy.ProgressAge > 0 {
		cutoff := policy.Now.Add(-policy.ProgressAge)
		res, err := tx.ExecContext(ctx, `
DELETE FROM agent_mailbox_messages
WHERE kind = ?
  AND created_at <= ?
  AND seq <= COALESCE((
    SELECT acked_seq FROM agent_mailbox_cursors c
    WHERE c.parent_session_id = agent_mailbox_messages.parent_session_id
      AND c.consumer = ?
  ), 0)`,
			string(KindProgress), formatMailboxTime(cutoff), ConsumerParent)
		if err != nil {
			return result, err
		}
		deleted, _ := res.RowsAffected()
		result.ProgressDeleted = int(deleted)
	}
	if policy.TerminalAge > 0 {
		cutoff := policy.Now.Add(-policy.TerminalAge)
		res, err := tx.ExecContext(ctx, `
DELETE FROM agent_mailbox_messages
WHERE kind = ?
  AND created_at <= ?
  AND seq <= COALESCE((
    SELECT acked_seq FROM agent_mailbox_cursors c
    WHERE c.parent_session_id = agent_mailbox_messages.parent_session_id
      AND c.consumer = ?
  ), 0)
  AND NOT EXISTS (
    SELECT 1 FROM agent_mailbox_required_tasks r
    WHERE r.parent_session_id = agent_mailbox_messages.parent_session_id
      AND r.task_id = agent_mailbox_messages.task_id
  )`,
			string(KindTerminal), formatMailboxTime(cutoff), ConsumerParent)
		if err != nil {
			return result, err
		}
		deleted, _ := res.RowsAffected()
		result.TerminalDeleted = int(deleted)
		if _, err := tx.ExecContext(ctx, `
DELETE FROM agent_mailbox_outbox
WHERE published_at IS NOT NULL AND published_at <= ?`,
			formatMailboxTime(cutoff)); err != nil {
			return result, err
		}
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}

func (s *SQLiteStore) PurgeSession(ctx context.Context, parentSessionID string) error {
	if s == nil || s.db == nil {
		return nil
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var purgeState string
	switch err := tx.QueryRowContext(ctx, `
SELECT state FROM agent_mailbox_purge_fences
WHERE parent_session_id = ?`, parentSessionID).Scan(&purgeState); {
	case err == nil && purgeState == "purged":
		// The destructive operation already committed. Keep this idempotent,
		// but do not reopen a tombstoned session.
		return nil
	case err == nil:
		return fmt.Errorf("%w: parent session %s already has purge fence %s",
			ErrPurgeBlocked, parentSessionID, purgeState)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_mailbox_purge_fences(parent_session_id, state, updated_at)
VALUES (?, 'active', ?)`,
		parentSessionID, formatMailboxTime(time.Now().UTC())); err != nil {
		return err
	}
	var pendingClose int
	if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM agent_mailbox_direct_close_intents
WHERE parent_session_id = ? AND phase <> ?`,
		parentSessionID, DirectClosePhaseClosed).Scan(&pendingClose); err != nil {
		return err
	}
	if pendingClose > 0 {
		return fmt.Errorf("%w: %d close intent(s) are not closed", ErrPurgeBlocked, pendingClose)
	}
	var pendingOutbox int
	if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM agent_mailbox_outbox
WHERE parent_session_id = ? AND published_at IS NULL`,
		parentSessionID).Scan(&pendingOutbox); err != nil {
		return err
	}
	if pendingOutbox > 0 {
		return fmt.Errorf("%w: %d outbox message(s) are not published", ErrPurgeBlocked, pendingOutbox)
	}
	// Bound direct executions use the same identity as Gate. A terminal from
	// another turn or generation must never discharge an unfinished obligation.
	var missingExecutions int
	if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM agent_mailbox_direct_execution_bindings b
WHERE b.parent_session_id = ?
AND NOT EXISTS (
 SELECT 1 FROM agent_mailbox_direct_terminals t
 WHERE t.parent_session_id = b.parent_session_id AND t.origin_turn_id = b.origin_turn_id
 AND t.task_id = b.task_id AND t.execution_generation = b.execution_generation
)
AND NOT EXISTS (
 SELECT 1 FROM agent_mailbox_messages m
 WHERE m.parent_session_id = b.parent_session_id AND m.origin_turn_id = b.origin_turn_id
 AND m.task_id = b.task_id AND m.kind = ?
 AND CASE WHEN m.execution_generation > 0 THEN m.execution_generation ELSE 1 END = b.execution_generation
)`, parentSessionID, string(KindTerminal)).Scan(&missingExecutions); err != nil {
		return err
	}
	if missingExecutions > 0 {
		return fmt.Errorf("%w: %d required execution(s) have no durable terminal", ErrPurgeBlocked, missingExecutions)
	}
	rows, err := tx.QueryContext(ctx, `
SELECT task_id FROM agent_mailbox_required_tasks r
WHERE parent_session_id = ? AND NOT EXISTS (
 SELECT 1 FROM agent_mailbox_direct_execution_bindings b
 WHERE b.parent_session_id = r.parent_session_id AND b.origin_turn_id = r.turn_id AND b.task_id = r.task_id
)`,
		parentSessionID)
	if err != nil {
		return err
	}
	var requiredTaskIDs []string
	for rows.Next() {
		var taskID string
		if err := rows.Scan(&taskID); err != nil {
			_ = rows.Close()
			return err
		}
		requiredTaskIDs = append(requiredTaskIDs, taskID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, taskID := range requiredTaskIDs {
		var terminal int
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM agent_mailbox_messages
  WHERE parent_session_id = ? AND task_id = ? AND kind = ?
  UNION ALL
  SELECT 1 FROM agent_mailbox_direct_terminals
  WHERE parent_session_id = ? AND task_id = ?
)`,
			parentSessionID, taskID, string(KindTerminal), parentSessionID, taskID).Scan(&terminal); err != nil {
			return err
		}
		if terminal == 0 {
			return fmt.Errorf("%w: required task %s has no durable terminal", ErrPurgeBlocked, taskID)
		}
	}
	for _, statement := range []string{
		`DELETE FROM agent_mailbox_messages WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_cursors WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_required_tasks WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_direct_execution_bindings WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_direct_terminals WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_direct_close_intents WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_high_water WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_outbox WHERE parent_session_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, parentSessionID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE agent_mailbox_purge_fences
SET state = 'purged', updated_at = ?
WHERE parent_session_id = ? AND state = 'active'`,
		formatMailboxTime(time.Now().UTC()), parentSessionID); err != nil {
		return err
	}
	return tx.Commit()
}
