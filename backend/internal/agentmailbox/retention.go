package agentmailbox

import (
	"context"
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
	return nil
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
	for _, statement := range []string{
		`DELETE FROM agent_mailbox_messages WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_cursors WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_required_tasks WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_high_water WHERE parent_session_id = ?`,
		`DELETE FROM agent_mailbox_outbox WHERE parent_session_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, parentSessionID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
