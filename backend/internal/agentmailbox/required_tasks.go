package agentmailbox

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// Team runs use a reserved namespace in the generic required-task table.
// Batch and background obligations live in their own ledgers. Only other
// unbound rows in this table can be legacy first-generation direct children.
const TeamTaskIDPrefix = "team:"

func IsTeamTaskID(taskID string) bool {
	return strings.HasPrefix(strings.TrimSpace(taskID), TeamTaskIDPrefix)
}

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
	_ RequiredTaskStore           = (*MemoryStore)(nil)
	_ RequiredTaskStore           = (*SQLiteStore)(nil)
	_ DirectExecutionBindingStore = (*MemoryStore)(nil)
	_ DirectExecutionBindingStore = (*SQLiteStore)(nil)
)

func (s *MemoryStore) RegisterDirectRequiredTask(ctx context.Context, requested DirectExecutionKey) (DirectExecutionKey, error) {
	if err := contextErr(ctx); err != nil {
		return DirectExecutionKey{}, err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(
		requested.ParentSessionID, requested.OriginTurnID, requested.TaskID,
	)
	if err != nil {
		return DirectExecutionKey{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, purged := s.purgedSessions[parentSessionID]; purged {
		return DirectExecutionKey{}, fmt.Errorf("%w: parent session %s is already purged", ErrPurgeBlocked, parentSessionID)
	}
	generation := requested.ExecutionGeneration
	maxGeneration := int64(0)
	for _, binding := range s.directBindings {
		if binding.ParentSessionID == parentSessionID &&
			binding.OriginTurnID == turnID &&
			binding.TaskID == taskID &&
			binding.ExecutionGeneration > maxGeneration {
			maxGeneration = binding.ExecutionGeneration
		}
	}
	if generation <= 0 {
		generation = maxGeneration + 1
		if generation <= 0 {
			generation = 1
		}
	} else if maxGeneration >= generation {
		if _, exists := s.directBindings[directBindingMapKey(DirectExecutionKey{
			ParentSessionID: parentSessionID, OriginTurnID: turnID,
			TaskID: taskID, ExecutionGeneration: generation,
		})]; exists {
			return DirectExecutionKey{}, ErrRequiredTaskConflict
		}
		return DirectExecutionKey{}, ErrDirectExecutionMismatch
	}
	key := DirectExecutionKey{
		ParentSessionID: parentSessionID, OriginTurnID: turnID,
		TaskID: taskID, ExecutionGeneration: generation,
	}
	requiredKey := key.ParentSessionID + "\x00" + key.OriginTurnID
	if _, exists := s.directBindings[directBindingMapKey(key)]; exists {
		return DirectExecutionKey{}, ErrRequiredTaskConflict
	}
	if s.required == nil {
		s.required = make(map[string]map[string]struct{})
	}
	tasks := s.required[requiredKey]
	if tasks == nil {
		tasks = make(map[string]struct{})
		s.required[requiredKey] = tasks
	}
	tasks[key.TaskID] = struct{}{}
	// A new execution generation starts a fresh watchdog lifecycle.
	delete(s.requiredWatch, requiredTaskWatchMapKey(key.ParentSessionID, key.OriginTurnID, key.TaskID))
	if s.directBindings == nil {
		s.directBindings = make(map[string]DirectExecutionKey)
	}
	s.directBindings[directBindingMapKey(key)] = key
	return key, nil
}

func (s *MemoryStore) ResolveDirectRequiredTask(ctx context.Context, requested DirectExecutionKey) (DirectExecutionKey, bool, error) {
	if err := contextErr(ctx); err != nil {
		return DirectExecutionKey{}, false, err
	}
	key, err := requested.normalize()
	if err != nil {
		return DirectExecutionKey{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	binding, ok := s.directBindings[directBindingMapKey(key)]
	if ok {
		return binding, true, nil
	}
	if key.ExecutionGeneration == 1 && !IsTeamTaskID(key.TaskID) {
		if tasks := s.required[key.ParentSessionID+"\x00"+key.OriginTurnID]; tasks != nil {
			_, ok = tasks[key.TaskID]
			if ok {
				for _, other := range s.directBindings {
					if other.ParentSessionID == key.ParentSessionID &&
						other.OriginTurnID == key.OriginTurnID &&
						other.TaskID == key.TaskID {
						return key, false, nil
					}
				}
			}
		}
	}
	return key, ok, nil
}

func (s *MemoryStore) ListDirectRequiredExecutions(ctx context.Context, parentSessionID, turnID string) ([]DirectExecutionKey, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	parentSessionID, turnID, err := normalizeRequiredScope(parentSessionID, turnID)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	requiredKey := parentSessionID + "\x00" + turnID
	byTask := make(map[string][]DirectExecutionKey)
	for _, binding := range s.directBindings {
		if binding.ParentSessionID == parentSessionID && binding.OriginTurnID == turnID {
			byTask[binding.TaskID] = append(byTask[binding.TaskID], binding)
		}
	}
	for taskID := range s.required[requiredKey] {
		if len(byTask[taskID]) == 0 && !IsTeamTaskID(taskID) {
			byTask[taskID] = []DirectExecutionKey{{
				ParentSessionID:     parentSessionID,
				OriginTurnID:        turnID,
				TaskID:              taskID,
				ExecutionGeneration: 1,
			}}
		}
	}
	out := make([]DirectExecutionKey, 0)
	for _, bindings := range byTask {
		out = append(out, bindings...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TaskID != out[j].TaskID {
			return out[i].TaskID < out[j].TaskID
		}
		return out[i].ExecutionGeneration < out[j].ExecutionGeneration
	})
	return out, nil
}

func (s *MemoryStore) UnregisterDirectRequiredTask(ctx context.Context, requested DirectExecutionKey) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	key, err := requested.normalize()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.directBindings, directBindingMapKey(key))
	for _, binding := range s.directBindings {
		if binding.ParentSessionID == key.ParentSessionID &&
			binding.OriginTurnID == key.OriginTurnID &&
			binding.TaskID == key.TaskID {
			return nil
		}
	}
	requiredKey := key.ParentSessionID + "\x00" + key.OriginTurnID
	if tasks := s.required[requiredKey]; tasks != nil {
		delete(tasks, key.TaskID)
		if len(tasks) == 0 {
			delete(s.required, requiredKey)
		}
	}
	delete(s.requiredWatch, requiredTaskWatchMapKey(key.ParentSessionID, key.OriginTurnID, key.TaskID))
	return nil
}

func directBindingMapKey(key DirectExecutionKey) string {
	return key.ParentSessionID + "\x00" + key.OriginTurnID + "\x00" + key.TaskID + "\x00" + fmt.Sprint(key.ExecutionGeneration)
}

func (s *MemoryStore) RegisterRequiredTask(ctx context.Context, parentSessionID, turnID, taskID string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(parentSessionID, turnID, taskID)
	if err != nil {
		return err
	}
	key := parentSessionID + "\x00" + turnID
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, purged := s.purgedSessions[parentSessionID]; purged {
		return fmt.Errorf("%w: parent session %s is already purged", ErrPurgeBlocked, parentSessionID)
	}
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
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(parentSessionID, turnID, taskID)
	if err != nil {
		return err
	}
	key := parentSessionID + "\x00" + turnID
	s.mu.Lock()
	defer s.mu.Unlock()
	tasks := s.required[key]
	if len(tasks) == 0 {
		for bindingKey, binding := range s.directBindings {
			if binding.ParentSessionID == parentSessionID && binding.OriginTurnID == turnID && binding.TaskID == taskID {
				delete(s.directBindings, bindingKey)
			}
		}
		delete(s.requiredWatch, requiredTaskWatchMapKey(parentSessionID, turnID, taskID))
		return nil
	}
	delete(tasks, taskID)
	if len(tasks) == 0 {
		delete(s.required, key)
	}
	for bindingKey, binding := range s.directBindings {
		if binding.ParentSessionID == parentSessionID && binding.OriginTurnID == turnID && binding.TaskID == taskID {
			delete(s.directBindings, bindingKey)
		}
	}
	delete(s.requiredWatch, requiredTaskWatchMapKey(parentSessionID, turnID, taskID))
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
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureMailboxSessionWritableTx(ctx, tx, parentSessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO agent_mailbox_required_tasks
	(parent_session_id, turn_id, task_id, registered_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(parent_session_id, turn_id, task_id) DO NOTHING`,
		parentSessionID, turnID, taskID, formatMailboxTime(time.Now().UTC())); err != nil {
		return fmt.Errorf("agentmailbox: register required task: %w", err)
	}
	return tx.Commit()
}

func (s *SQLiteStore) RegisterDirectRequiredTask(ctx context.Context, requested DirectExecutionKey) (DirectExecutionKey, error) {
	if s == nil || s.db == nil {
		return DirectExecutionKey{}, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return DirectExecutionKey{}, err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(
		requested.ParentSessionID, requested.OriginTurnID, requested.TaskID,
	)
	if err != nil {
		return DirectExecutionKey{}, err
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return DirectExecutionKey{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureMailboxSessionWritableTx(ctx, tx, parentSessionID); err != nil {
		return DirectExecutionKey{}, err
	}
	generation := requested.ExecutionGeneration
	var maxGeneration int64
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(execution_generation), 0)
FROM agent_mailbox_direct_execution_bindings
WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ?`,
		parentSessionID, turnID, taskID).Scan(&maxGeneration); err != nil {
		return DirectExecutionKey{}, err
	}
	if generation <= 0 {
		generation = maxGeneration + 1
		if generation <= 0 {
			generation = 1
		}
	} else if maxGeneration >= generation {
		var exact bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM agent_mailbox_direct_execution_bindings
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?)`,
			parentSessionID, turnID, taskID, generation).Scan(&exact); err != nil {
			return DirectExecutionKey{}, err
		}
		if exact {
			return DirectExecutionKey{}, ErrRequiredTaskConflict
		}
		return DirectExecutionKey{}, ErrDirectExecutionMismatch
	}
	key := DirectExecutionKey{
		ParentSessionID: parentSessionID, OriginTurnID: turnID,
		TaskID: taskID, ExecutionGeneration: generation,
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO agent_mailbox_required_tasks (parent_session_id, turn_id, task_id, registered_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(parent_session_id, turn_id, task_id) DO NOTHING`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, formatMailboxTime(time.Now().UTC()))
	if err != nil {
		return DirectExecutionKey{}, fmt.Errorf("agentmailbox: register direct required task: %w", err)
	}
	bindingResult, err := tx.ExecContext(ctx, `
INSERT INTO agent_mailbox_direct_execution_bindings
	(parent_session_id, origin_turn_id, task_id, execution_generation, registered_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(parent_session_id, origin_turn_id, task_id, execution_generation) DO NOTHING`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration, formatMailboxTime(time.Now().UTC()))
	if err != nil {
		return DirectExecutionKey{}, fmt.Errorf("agentmailbox: bind direct execution: %w", err)
	}
	if rows, rowsErr := bindingResult.RowsAffected(); rowsErr != nil {
		return DirectExecutionKey{}, rowsErr
	} else if rows != 1 {
		return DirectExecutionKey{}, ErrRequiredTaskConflict
	}
	// A new execution generation starts a fresh watchdog lifecycle.
	if _, err := tx.ExecContext(ctx, `
UPDATE agent_mailbox_required_tasks
SET watch_phase = ?, watch_attempts = 0, watch_next_attempt_at = NULL,
    watch_last_error = '', watch_liveness = '', watch_observed_at = NULL
WHERE parent_session_id = ? AND turn_id = ? AND task_id = ?`,
		RequiredTaskWatchPhasePending, key.ParentSessionID, key.OriginTurnID, key.TaskID); err != nil {
		return DirectExecutionKey{}, fmt.Errorf("agentmailbox: reset required task watch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return DirectExecutionKey{}, err
	}
	return key, nil
}

func (s *SQLiteStore) ResolveDirectRequiredTask(ctx context.Context, requested DirectExecutionKey) (DirectExecutionKey, bool, error) {
	if s == nil || s.db == nil {
		return DirectExecutionKey{}, false, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	key, err := requested.normalize()
	if err != nil {
		return DirectExecutionKey{}, false, err
	}
	var generation int64
	err = s.db.QueryRowContext(ctx, `
 SELECT execution_generation FROM agent_mailbox_direct_execution_bindings
	WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration).Scan(&generation)
	if err == sql.ErrNoRows {
		if IsTeamTaskID(key.TaskID) {
			return key, false, nil
		}
		var exists bool
		err = s.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM agent_mailbox_required_tasks
 WHERE parent_session_id = ? AND turn_id = ? AND task_id = ?)`,
			key.ParentSessionID, key.OriginTurnID, key.TaskID).Scan(&exists)
		if err != nil || !exists {
			return key, exists, err
		}
		var anyBinding bool
		err = s.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM agent_mailbox_direct_execution_bindings
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ?)`,
			key.ParentSessionID, key.OriginTurnID, key.TaskID).Scan(&anyBinding)
		if err != nil {
			return key, false, err
		}
		return key, !anyBinding && key.ExecutionGeneration == 1, nil
	}
	if err != nil {
		return DirectExecutionKey{}, false, err
	}
	key.ExecutionGeneration = generation
	return key, true, nil
}

func (s *SQLiteStore) ListDirectRequiredExecutions(ctx context.Context, parentSessionID, turnID string) ([]DirectExecutionKey, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	parentSessionID, turnID, err := normalizeRequiredScope(parentSessionID, turnID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT parent_session_id, origin_turn_id, task_id, execution_generation
FROM agent_mailbox_direct_execution_bindings
WHERE parent_session_id = ? AND origin_turn_id = ?
ORDER BY task_id ASC, execution_generation ASC`, parentSessionID, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DirectExecutionKey, 0)
	boundTasks := make(map[string]struct{})
	for rows.Next() {
		var key DirectExecutionKey
		if err := rows.Scan(&key.ParentSessionID, &key.OriginTurnID, &key.TaskID, &key.ExecutionGeneration); err != nil {
			return nil, err
		}
		out = append(out, key)
		boundTasks[key.TaskID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	requiredRows, err := s.db.QueryContext(ctx, `
SELECT task_id FROM agent_mailbox_required_tasks
WHERE parent_session_id = ? AND turn_id = ?
ORDER BY task_id ASC`, parentSessionID, turnID)
	if err != nil {
		return nil, err
	}
	defer requiredRows.Close()
	for requiredRows.Next() {
		var taskID string
		if err := requiredRows.Scan(&taskID); err != nil {
			return nil, err
		}
		if _, ok := boundTasks[taskID]; ok || IsTeamTaskID(taskID) {
			continue
		}
		out = append(out, DirectExecutionKey{
			ParentSessionID: parentSessionID, OriginTurnID: turnID,
			TaskID: strings.TrimSpace(taskID), ExecutionGeneration: 1,
		})
	}
	if err := requiredRows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TaskID != out[j].TaskID {
			return out[i].TaskID < out[j].TaskID
		}
		return out[i].ExecutionGeneration < out[j].ExecutionGeneration
	})
	return out, nil
}

func (s *SQLiteStore) UnregisterDirectRequiredTask(ctx context.Context, requested DirectExecutionKey) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	key, err := requested.normalize()
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
 DELETE FROM agent_mailbox_direct_execution_bindings
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration); err != nil {
		return fmt.Errorf("agentmailbox: unregister direct execution binding: %w", err)
	}
	var otherBinding bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM agent_mailbox_direct_execution_bindings
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ?)`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID).Scan(&otherBinding); err != nil {
		return err
	}
	if !otherBinding {
		if _, err := tx.ExecContext(ctx, `
 DELETE FROM agent_mailbox_required_tasks
 WHERE parent_session_id = ? AND turn_id = ? AND task_id = ?`,
			key.ParentSessionID, key.OriginTurnID, key.TaskID); err != nil {
			return fmt.Errorf("agentmailbox: unregister direct required task: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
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
	if _, err := s.db.ExecContext(ctx, `
 DELETE FROM agent_mailbox_direct_execution_bindings
 WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ?`,
		parentSessionID, turnID, taskID); err != nil {
		return fmt.Errorf("agentmailbox: unregister direct execution bindings: %w", err)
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

func normalizeRequiredScope(parentSessionID, turnID string) (string, string, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	turnID = strings.TrimSpace(turnID)
	if parentSessionID == "" || turnID == "" {
		return "", "", fmt.Errorf("agentmailbox: parent session and turn ids are required")
	}
	return parentSessionID, turnID, nil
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
