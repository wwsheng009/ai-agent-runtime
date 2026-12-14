package agentmailbox

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// RequiredTaskStore persists the parent-turn task set independently from
// mailbox messages. A lightweight child is registered here before its actor
// starts, so TurnGate cannot finalize before that child produces a terminal
// mailbox report.
type RequiredTaskStore interface {
	RegisterRequiredTask(ctx context.Context, parentSessionID, turnID, taskID string) error
	UnregisterRequiredTask(ctx context.Context, parentSessionID, turnID, taskID string) error
	ListRequiredTasks(ctx context.Context, parentSessionID, turnID string) ([]string, error)
}

var (
	_ RequiredTaskStore = (*MemoryStore)(nil)
	_ RequiredTaskStore = (*SQLiteStore)(nil)
)

func (s *MemoryStore) RegisterRequiredTask(ctx context.Context, parentSessionID, turnID, taskID string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	key, taskID, err := normalizeRequiredTask(parentSessionID, turnID, taskID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.required == nil {
		s.required = make(map[string]map[string]struct{})
	}
	tasks := s.required[key]
	if tasks == nil {
		tasks = make(map[string]struct{})
		s.required[key] = tasks
	}
	tasks[taskID] = struct{}{}
	return nil
}

func (s *MemoryStore) ListRequiredTasks(ctx context.Context, parentSessionID, turnID string) ([]string, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	key, _, err := normalizeRequiredTask(parentSessionID, turnID, "placeholder")
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	tasks := s.required[key]
	if len(tasks) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(tasks))
	for taskID := range tasks {
		out = append(out, taskID)
	}
	sort.Strings(out)
	return out, nil
}

func (s *MemoryStore) UnregisterRequiredTask(ctx context.Context, parentSessionID, turnID, taskID string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	key, taskID, err := normalizeRequiredTask(parentSessionID, turnID, taskID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tasks := s.required[key]
	if len(tasks) == 0 {
		return nil
	}
	delete(tasks, taskID)
	if len(tasks) == 0 {
		delete(s.required, key)
	}
	return nil
}

func (s *SQLiteStore) RegisterRequiredTask(ctx context.Context, parentSessionID, turnID, taskID string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(parentSessionID, turnID, taskID)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO agent_mailbox_required_tasks
	(parent_session_id, turn_id, task_id, registered_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(parent_session_id, turn_id, task_id) DO NOTHING`,
		parentSessionID, turnID, taskID, formatMailboxTime(time.Now().UTC())); err != nil {
		return fmt.Errorf("agentmailbox: register required task: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListRequiredTasks(ctx context.Context, parentSessionID, turnID string) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	parentSessionID, turnID, _, err := normalizeRequiredTaskValues(parentSessionID, turnID, "placeholder")
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT task_id FROM agent_mailbox_required_tasks
WHERE parent_session_id = ? AND turn_id = ?
ORDER BY task_id ASC`, parentSessionID, turnID)
	if err != nil {
		return nil, fmt.Errorf("agentmailbox: list required tasks: %w", err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var taskID string
		if err := rows.Scan(&taskID); err != nil {
			return nil, fmt.Errorf("agentmailbox: scan required task: %w", err)
		}
		out = append(out, strings.TrimSpace(taskID))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agentmailbox: read required tasks: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) UnregisterRequiredTask(ctx context.Context, parentSessionID, turnID, taskID string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(parentSessionID, turnID, taskID)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `
DELETE FROM agent_mailbox_required_tasks
WHERE parent_session_id = ? AND turn_id = ? AND task_id = ?`,
		parentSessionID, turnID, taskID); err != nil {
		return fmt.Errorf("agentmailbox: unregister required task: %w", err)
	}
	return nil
}

func normalizeRequiredTask(parentSessionID, turnID, taskID string) (string, string, error) {
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(parentSessionID, turnID, taskID)
	if err != nil {
		return "", "", err
	}
	return parentSessionID + "\x00" + turnID, taskID, nil
}

func normalizeRequiredTaskValues(parentSessionID, turnID, taskID string) (string, string, string, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	turnID = strings.TrimSpace(turnID)
	taskID = strings.TrimSpace(taskID)
	if parentSessionID == "" || turnID == "" || taskID == "" {
		return "", "", "", fmt.Errorf("agentmailbox: parent session, turn and task ids are required")
	}
	return parentSessionID, turnID, taskID, nil
}
