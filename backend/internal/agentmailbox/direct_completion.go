package agentmailbox

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// DirectChildExecutionReader is a bounded, read-only compatibility port. A
// legacy terminal without routing fields may adopt a binding only if this child
// has exactly one execution across all parent turns, not merely the latest turn.
type DirectChildExecutionReader interface {
	ListDirectChildExecutions(context.Context, string, string, int) ([]DirectExecutionKey, error)
}

// EventExecutionGeneration accepts both actor-native numbers and JSON replay
// numbers, rejecting malformed, non-integral or non-positive generations.
func EventExecutionGeneration(raw any) (int64, error) {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return 0, ErrDirectExecutionMismatch
	}
	generation, err := strconv.ParseInt(string(encoded), 10, 64)
	if err != nil || generation <= 0 {
		return 0, ErrDirectExecutionMismatch
	}
	return generation, nil
}

// ResolveDirectCompletionKey gives actor-owned event identity priority over a
// possibly stale (or newer) session snapshot. Never combine an event's turn with
// the snapshot's generation. An ambiguous legacy terminal stays uncommitted so
// it cannot settle a different required execution.
func ResolveDirectCompletionKey(ctx context.Context, store Store, fallback DirectExecutionKey, payload map[string]interface{}) (DirectExecutionKey, error) {
	fallback.ParentSessionID = strings.TrimSpace(fallback.ParentSessionID)
	fallback.OriginTurnID = strings.TrimSpace(fallback.OriginTurnID)
	fallback.TaskID = strings.TrimSpace(fallback.TaskID)
	if fallback.ParentSessionID == "" || fallback.TaskID == "" {
		return DirectExecutionKey{}, fmt.Errorf("agentmailbox: direct completion requires parent and child ids")
	}
	rawTurn, hasTurn := payload["origin_turn_id"]
	rawGeneration, hasGeneration := payload["execution_generation"]
	if hasTurn {
		turn, ok := rawTurn.(string)
		if !ok || strings.TrimSpace(turn) == "" {
			return DirectExecutionKey{}, ErrDirectExecutionMismatch
		}
		eventKey := DirectExecutionKey{
			ParentSessionID: fallback.ParentSessionID,
			OriginTurnID:    strings.TrimSpace(turn),
			TaskID:          fallback.TaskID,
		}
		if !hasGeneration {
			// A partial event is not a legacy untagged event. Recover its
			// missing generation only from one durable execution, never from
			// the resolver's unbound-transport default of generation one.
			bindings, ok := store.(DirectExecutionBindingStore)
			if !ok {
				return DirectExecutionKey{}, ErrDirectExecutionMismatch
			}
			executions, err := bindings.ListDirectRequiredExecutions(ctx, eventKey.ParentSessionID, eventKey.OriginTurnID)
			if err != nil {
				return DirectExecutionKey{}, err
			}
			var match DirectExecutionKey
			for _, execution := range executions {
				if execution.TaskID != eventKey.TaskID {
					continue
				}
				if match.ExecutionGeneration > 0 {
					return DirectExecutionKey{}, ErrDirectExecutionMismatch
				}
				match = execution
			}
			if match.ExecutionGeneration <= 0 {
				return DirectExecutionKey{}, ErrDirectExecutionMismatch
			}
			return match, nil
		}
		generation, err := EventExecutionGeneration(rawGeneration)
		if err != nil {
			return DirectExecutionKey{}, err
		}
		eventKey.ExecutionGeneration = generation
		return resolveDirectExecutionKey(ctx, store, eventKey)
	}
	if hasGeneration {
		return DirectExecutionKey{}, ErrDirectExecutionMismatch
	}
	if reader, ok := store.(DirectChildExecutionReader); ok {
		keys, err := reader.ListDirectChildExecutions(ctx, fallback.ParentSessionID, fallback.TaskID, 2)
		if err != nil {
			return DirectExecutionKey{}, err
		}
		switch len(keys) {
		case 0:
			// Unbound legacy events retain their old transport behavior.
		case 1:
			key := keys[0]
			if (fallback.OriginTurnID != "" && fallback.OriginTurnID != key.OriginTurnID) ||
				(fallback.ExecutionGeneration > 0 && fallback.ExecutionGeneration != key.ExecutionGeneration) {
				return DirectExecutionKey{}, ErrDirectExecutionMismatch
			}
			return key, nil
		default:
			return DirectExecutionKey{}, ErrDirectExecutionMismatch
		}
	} else if _, bound := store.(DirectExecutionBindingStore); bound {
		// A per-turn lookup alone cannot establish unique legacy ownership.
		return DirectExecutionKey{}, ErrDirectExecutionMismatch
	}
	if fallback.ExecutionGeneration > 1 {
		return DirectExecutionKey{}, ErrDirectExecutionMismatch
	}
	if fallback.OriginTurnID == "" {
		return fallback, nil
	}
	return resolveDirectExecutionKey(ctx, store, fallback)
}

func (s *MemoryStore) ListDirectChildExecutions(ctx context.Context, parentSessionID, taskID string, limit int) ([]DirectExecutionKey, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	parentSessionID, taskID = strings.TrimSpace(parentSessionID), strings.TrimSpace(taskID)
	limit = NormalizeReadLimit(limit)
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]DirectExecutionKey, 0)
	boundTurns := make(map[string]bool)
	for _, key := range s.directBindings {
		if key.ParentSessionID == parentSessionID && key.TaskID == taskID {
			keys = append(keys, key)
			boundTurns[key.OriginTurnID] = true
		}
	}
	prefix := parentSessionID + "\x00"
	for scope, tasks := range s.required {
		if !strings.HasPrefix(scope, prefix) {
			continue
		}
		turn := strings.TrimPrefix(scope, prefix)
		if _, found := tasks[taskID]; found && !boundTurns[turn] && !IsTeamTaskID(taskID) {
			keys = append(keys, DirectExecutionKey{
				ParentSessionID: parentSessionID, OriginTurnID: turn,
				TaskID: taskID, ExecutionGeneration: 1,
			})
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].OriginTurnID != keys[j].OriginTurnID {
			return keys[i].OriginTurnID < keys[j].OriginTurnID
		}
		return keys[i].ExecutionGeneration < keys[j].ExecutionGeneration
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys, nil
}

func (s *SQLiteStore) ListDirectChildExecutions(ctx context.Context, parentSessionID, taskID string, limit int) ([]DirectExecutionKey, error) {
	parentSessionID, taskID = strings.TrimSpace(parentSessionID), strings.TrimSpace(taskID)
	rows, err := s.db.QueryContext(ctx, `
SELECT origin_turn_id, execution_generation
FROM agent_mailbox_direct_execution_bindings
WHERE parent_session_id = ? AND task_id = ?
UNION ALL
SELECT turn_id, 1 FROM agent_mailbox_required_tasks r
WHERE parent_session_id = ? AND task_id = ? AND ?
  AND NOT EXISTS (
    SELECT 1 FROM agent_mailbox_direct_execution_bindings b
    WHERE b.parent_session_id = r.parent_session_id AND b.origin_turn_id = r.turn_id AND b.task_id = r.task_id
  )
ORDER BY 1, 2 LIMIT ?`,
		parentSessionID, taskID, parentSessionID, taskID, !IsTeamTaskID(taskID), NormalizeReadLimit(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := make([]DirectExecutionKey, 0)
	for rows.Next() {
		key := DirectExecutionKey{ParentSessionID: parentSessionID, TaskID: taskID}
		if err := rows.Scan(&key.OriginTurnID, &key.ExecutionGeneration); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}
