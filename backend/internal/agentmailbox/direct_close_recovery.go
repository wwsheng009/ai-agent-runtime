package agentmailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	DefaultDirectCloseRecoveryLimit       = 64
	DefaultDirectCloseRecoveryMaxAttempts = 3
	DefaultDirectCloseRecoveryBackoff     = time.Second
	DefaultDirectCloseRecoveryMaxBackoff  = time.Minute
)

// DirectCloseReconcileOptions bounds one recovery pass. A pass never turns a
// requested intent into cancellation: only the durable
// cancellation_confirmed phase can authorize the existing cancellation
// arbitration path.
type DirectCloseReconcileOptions struct {
	Now         time.Time
	Limit       int
	MaxAttempts int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
}

type DirectCloseReconcileResult struct {
	Scanned   int
	Completed int
	Canceled  int
	Retried   int
	Attention int
}

func normalizeDirectCloseReconcileOptions(options DirectCloseReconcileOptions) DirectCloseReconcileOptions {
	if options.Now.IsZero() {
		options.Now = time.Now().UTC()
	} else {
		options.Now = options.Now.UTC()
	}
	if options.Limit <= 0 {
		options.Limit = DefaultDirectCloseRecoveryLimit
	}
	if options.Limit > MaxReadLimit {
		options.Limit = MaxReadLimit
	}
	if options.MaxAttempts <= 0 {
		options.MaxAttempts = DefaultDirectCloseRecoveryMaxAttempts
	}
	if options.BaseBackoff <= 0 {
		options.BaseBackoff = DefaultDirectCloseRecoveryBackoff
	}
	if options.MaxBackoff <= 0 {
		options.MaxBackoff = DefaultDirectCloseRecoveryMaxBackoff
	}
	return options
}

// ReconcilePendingDirectCloseIntents is the host-restart recovery entry point.
// Missing actors, stopped sessions, missing event tails and read timeouts are
// deliberately treated as insufficient evidence. They only advance durable
// retry bookkeeping and, after a bounded budget, produce a durable attention
// message while retaining the close intent and required task.
func ReconcilePendingDirectCloseIntents(ctx context.Context, store Store, options DirectCloseReconcileOptions) (DirectCloseReconcileResult, error) {
	var result DirectCloseReconcileResult
	if store == nil {
		return result, nil
	}
	recovery, ok := store.(DirectCloseRecoveryStore)
	if !ok || recovery == nil {
		return result, nil
	}
	if err := contextErr(ctx); err != nil {
		return result, err
	}
	options = normalizeDirectCloseReconcileOptions(options)
	intents, err := recovery.ListPendingDirectCloseIntents(ctx, options.Now, options.Limit)
	if err != nil {
		return result, err
	}
	var errs []error
	for _, intent := range intents {
		if err := contextErr(ctx); err != nil {
			errs = append(errs, err)
			break
		}
		result.Scanned++
		key := intent.Key
		message, required, verifyErr := VerifyRequiredDirectTerminal(ctx, store, key)
		if verifyErr == nil && required {
			if err := CompleteRequiredDirectClose(ctx, store, key); err != nil {
				errs = append(errs, fmt.Errorf("complete recovered direct close %s: %w", key.TaskID, err))
				continue
			}
			result.Completed++
			if message.Status == StatusCanceled {
				result.Canceled++
			}
			continue
		}

		// A cancellation-confirmed intent is the only state from which a
		// restart may synthesize the explicit canceled terminal. The phase is
		// written only after the live close coordinator has proved that the old
		// owner stopped writing.
		if required && intent.Phase == DirectClosePhaseCancellationConfirmed &&
			errors.Is(verifyErr, ErrDirectTerminalMissing) {
			recovered, _, reconcileErr := ReconcileDirectClose(ctx, store, key, true, intent.Reason)
			if reconcileErr == nil {
				if completeErr := CompleteRequiredDirectClose(ctx, store, key); completeErr == nil {
					result.Completed++
					if recovered.Status == StatusCanceled {
						result.Canceled++
					}
					continue
				} else {
					reconcileErr = completeErr
				}
			}
			verifyErr = reconcileErr
		}

		if verifyErr == nil && !required {
			verifyErr = fmt.Errorf("required task is missing while close intent remains")
		}
		if verifyErr == nil {
			verifyErr = ErrDirectTerminalMissing
		}
		updated, retryErr := recovery.RecordDirectCloseRetry(
			ctx,
			key,
			options.Now.Add(directCloseRecoveryBackoff(intent.Attempts+1, options.BaseBackoff, options.MaxBackoff)),
			truncateDirectCloseError(verifyErr),
		)
		if retryErr != nil {
			errs = append(errs, fmt.Errorf("record direct close recovery %s: %w", key.TaskID, retryErr))
			continue
		}
		result.Retried++
		if updated.Attempts < options.MaxAttempts {
			continue
		}

		attention := newDirectCloseAttention(intent, verifyErr, options.Now)
		if err := EnqueueOrAppend(ctx, store, attention); err != nil {
			errs = append(errs, fmt.Errorf("persist direct close attention %s: %w", key.TaskID, err))
			continue
		}
		if err := recovery.MarkDirectCloseAttention(ctx, key, truncateDirectCloseError(verifyErr)); err != nil {
			errs = append(errs, fmt.Errorf("mark direct close attention %s: %w", key.TaskID, err))
			continue
		}
		result.Attention++
	}
	return result, errors.Join(errs...)
}

func directCloseRecoveryBackoff(attempts int, base, max time.Duration) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	delay := base
	for i := 1; i < attempts; i++ {
		if delay >= max/2 {
			return max
		}
		delay *= 2
	}
	if delay > max {
		return max
	}
	return delay
}

func truncateDirectCloseError(err error) string {
	if err == nil {
		return ""
	}
	text := strings.Join(strings.Fields(err.Error()), " ")
	const limit = 512
	if len(text) <= limit {
		return text
	}
	return text[:limit-3] + "..."
}

func newDirectCloseAttention(intent DirectCloseIntent, cause error, now time.Time) Message {
	key, err := intent.Key.normalize()
	if err != nil {
		key = intent.Key
	}
	requestID := strings.TrimSpace(intent.RequestID)
	if requestID == "" {
		requestID = key.messageID()
	}
	summary := "direct child close requires reconciliation"
	if detail := truncateDirectCloseError(cause); detail != "" {
		summary += ": " + detail
	}
	message, normalizeErr := (Message{
		MessageID:           StableMessageID(key.TaskID, key.ParentSessionID, key.ExecutionGeneration, KindAttention, StatusNeedsAttention, "direct-close:"+requestID),
		ParentSessionID:     key.ParentSessionID,
		OriginTurnID:        key.OriginTurnID,
		ExecutionGeneration: key.ExecutionGeneration,
		TaskID:              key.TaskID,
		ChildID:             key.TaskID,
		Kind:                KindAttention,
		Status:              StatusNeedsAttention,
		Summary:             summary,
		ResultRef:           "direct_close_attention:" + requestID,
		ErrorClass:          "close_reconciliation",
		Retryable:           true,
		CreatedAt:           now.UTC(),
	}).Normalize()
	if normalizeErr != nil {
		// The intent was already normalized when it was persisted. Keep the
		// fallback useful for an older/corrupt row; EnqueueOrAppend will still
		// validate it and surface the precise error.
		return Message{
			MessageID:           StableMessageID(key.TaskID, key.ParentSessionID, key.ExecutionGeneration, KindAttention, StatusNeedsAttention, "direct-close:"+requestID),
			ParentSessionID:     key.ParentSessionID,
			OriginTurnID:        key.OriginTurnID,
			ExecutionGeneration: key.ExecutionGeneration,
			TaskID:              key.TaskID,
			ChildID:             key.TaskID,
			Kind:                KindAttention,
			Status:              StatusNeedsAttention,
			Summary:             summary,
			ResultRef:           "direct_close_attention:" + requestID,
			ErrorClass:          "close_reconciliation",
			Retryable:           true,
			CreatedAt:           now.UTC(),
		}
	}
	return message
}

func (s *MemoryStore) ListPendingDirectCloseIntents(ctx context.Context, now time.Time, limit int) ([]DirectCloseIntent, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	limit = NormalizeReadLimit(limit)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DirectCloseIntent, 0, limit)
	for _, intent := range s.directCloses {
		if intent.Phase != DirectClosePhaseRequested && intent.Phase != DirectClosePhaseCancellationConfirmed {
			continue
		}
		if !intent.NextAttemptAt.IsZero() && intent.NextAttemptAt.After(now) {
			continue
		}
		out = append(out, intent)
	}
	sortDirectCloseIntents(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) ReadDirectCloseIntent(ctx context.Context, key DirectExecutionKey) (DirectCloseIntent, bool, error) {
	if err := contextErr(ctx); err != nil {
		return DirectCloseIntent{}, false, err
	}
	key, err := key.normalize()
	if err != nil {
		return DirectCloseIntent{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	intent, ok := s.directCloses[key]
	return intent, ok, nil
}

func (s *MemoryStore) ConfirmDirectCloseCancellation(ctx context.Context, key DirectExecutionKey) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	key, err := key.normalize()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	intent, ok := s.directCloses[key]
	if !ok {
		return fmt.Errorf("agentmailbox: close intent is missing")
	}
	if intent.Phase == DirectClosePhaseClosed {
		return nil
	}
	intent.Phase = DirectClosePhaseCancellationConfirmed
	intent.NextAttemptAt = time.Time{}
	intent.LastError = ""
	s.directCloses[key] = intent
	return nil
}

func (s *MemoryStore) RecordDirectCloseRetry(ctx context.Context, key DirectExecutionKey, next time.Time, reason string) (DirectCloseIntent, error) {
	if err := contextErr(ctx); err != nil {
		return DirectCloseIntent{}, err
	}
	key, err := key.normalize()
	if err != nil {
		return DirectCloseIntent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	intent, ok := s.directCloses[key]
	if !ok {
		return DirectCloseIntent{}, fmt.Errorf("agentmailbox: close intent is missing")
	}
	if intent.Phase == DirectClosePhaseClosed || intent.Phase == DirectClosePhaseAttention {
		return intent, fmt.Errorf("agentmailbox: close intent is not retryable (phase=%s)", intent.Phase)
	}
	intent.Attempts++
	intent.NextAttemptAt = next.UTC()
	intent.LastError = truncateDirectCloseError(errors.New(reason))
	s.directCloses[key] = intent
	return intent, nil
}

func (s *MemoryStore) MarkDirectCloseAttention(ctx context.Context, key DirectExecutionKey, reason string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	key, err := key.normalize()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	intent, ok := s.directCloses[key]
	if !ok {
		return fmt.Errorf("agentmailbox: close intent is missing")
	}
	if intent.Phase == DirectClosePhaseClosed {
		return nil
	}
	intent.Phase = DirectClosePhaseAttention
	intent.NextAttemptAt = time.Time{}
	intent.LastError = truncateDirectCloseError(errors.New(reason))
	s.directCloses[key] = intent
	return nil
}

func sortDirectCloseIntents(intents []DirectCloseIntent) {
	sort.Slice(intents, func(i, j int) bool {
		if intents[i].NextAttemptAt.Equal(intents[j].NextAttemptAt) {
			return intents[i].RequestID < intents[j].RequestID
		}
		if intents[i].NextAttemptAt.IsZero() {
			return true
		}
		if intents[j].NextAttemptAt.IsZero() {
			return false
		}
		return intents[i].NextAttemptAt.Before(intents[j].NextAttemptAt)
	})
}

func ensureDirectCloseRecoveryColumns(ctx context.Context, db *sql.DB) error {
	for _, column := range []struct {
		name, definition string
	}{
		{"attempts", "INTEGER NOT NULL DEFAULT 0"},
		{"next_attempt_at", "TEXT NULL"},
		{"last_error", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureSQLiteColumn(ctx, db, "agent_mailbox_direct_close_intents", column.name, column.definition); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLiteStore) ListPendingDirectCloseIntents(ctx context.Context, now time.Time, limit int) ([]DirectCloseIntent, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("agentmailbox: durable store unavailable")
	}
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	limit = NormalizeReadLimit(limit)
	rows, err := s.db.QueryContext(ctx, `
SELECT parent_session_id, origin_turn_id, task_id, execution_generation,
       request_id, reason, phase, attempts, next_attempt_at, last_error
FROM agent_mailbox_direct_close_intents
WHERE phase IN (?, ?)
  AND (next_attempt_at IS NULL OR julianday(next_attempt_at) <= julianday(?))
ORDER BY updated_at ASC, request_id ASC
LIMIT ?`, DirectClosePhaseRequested, DirectClosePhaseCancellationConfirmed, formatMailboxTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DirectCloseIntent, 0, limit)
	for rows.Next() {
		var intent DirectCloseIntent
		var next sql.NullString
		if err := rows.Scan(
			&intent.Key.ParentSessionID,
			&intent.Key.OriginTurnID,
			&intent.Key.TaskID,
			&intent.Key.ExecutionGeneration,
			&intent.RequestID,
			&intent.Reason,
			&intent.Phase,
			&intent.Attempts,
			&next,
			&intent.LastError,
		); err != nil {
			return nil, err
		}
		if next.Valid && strings.TrimSpace(next.String) != "" {
			parsed, parseErr := time.Parse(time.RFC3339Nano, next.String)
			if parseErr != nil {
				return nil, fmt.Errorf("agentmailbox: parse direct close retry time: %w", parseErr)
			}
			intent.NextAttemptAt = parsed.UTC()
		}
		out = append(out, intent)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SQLiteStore) ReadDirectCloseIntent(ctx context.Context, key DirectExecutionKey) (DirectCloseIntent, bool, error) {
	if s == nil || s.db == nil {
		return DirectCloseIntent{}, false, fmt.Errorf("agentmailbox: durable store unavailable")
	}
	key, err := key.normalize()
	if err != nil {
		return DirectCloseIntent{}, false, err
	}
	var intent DirectCloseIntent
	var next sql.NullString
	err = s.db.QueryRowContext(ctx, `
SELECT request_id, reason, phase, attempts, next_attempt_at, last_error
FROM agent_mailbox_direct_close_intents
WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?`,
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration).
		Scan(&intent.RequestID, &intent.Reason, &intent.Phase, &intent.Attempts, &next, &intent.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return DirectCloseIntent{}, false, nil
	}
	if err != nil {
		return DirectCloseIntent{}, false, err
	}
	intent.Key = key
	if next.Valid && strings.TrimSpace(next.String) != "" {
		intent.NextAttemptAt, err = time.Parse(time.RFC3339Nano, next.String)
		if err != nil {
			return DirectCloseIntent{}, false, err
		}
		intent.NextAttemptAt = intent.NextAttemptAt.UTC()
	}
	return intent, true, nil
}

func (s *SQLiteStore) ConfirmDirectCloseCancellation(ctx context.Context, key DirectExecutionKey) error {
	key, err := key.normalize()
	if err != nil {
		return err
	}
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: durable store unavailable")
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_direct_close_intents
SET phase = ?, next_attempt_at = NULL, last_error = '', updated_at = ?
WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?
  AND phase <> ?`,
		DirectClosePhaseCancellationConfirmed, formatMailboxTime(time.Now().UTC()),
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration, DirectClosePhaseClosed)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		intent, found, readErr := s.ReadDirectCloseIntent(ctx, key)
		if readErr != nil {
			return readErr
		}
		if found && intent.Phase == DirectClosePhaseClosed {
			return nil
		}
		return fmt.Errorf("agentmailbox: close intent is missing")
	}
	return nil
}

func (s *SQLiteStore) RecordDirectCloseRetry(ctx context.Context, key DirectExecutionKey, next time.Time, reason string) (DirectCloseIntent, error) {
	key, err := key.normalize()
	if err != nil {
		return DirectCloseIntent{}, err
	}
	if s == nil || s.db == nil {
		return DirectCloseIntent{}, fmt.Errorf("agentmailbox: durable store unavailable")
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_direct_close_intents
SET attempts = attempts + 1, next_attempt_at = ?, last_error = ?, updated_at = ?
WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?
  AND phase IN (?, ?)`,
		formatMailboxTime(next), truncateDirectCloseError(errors.New(reason)), formatMailboxTime(time.Now().UTC()),
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration,
		DirectClosePhaseRequested, DirectClosePhaseCancellationConfirmed)
	if err != nil {
		return DirectCloseIntent{}, err
	}
	if count, err := result.RowsAffected(); err != nil {
		return DirectCloseIntent{}, err
	} else if count == 0 {
		return DirectCloseIntent{}, fmt.Errorf("agentmailbox: close intent is not retryable")
	}
	intent, found, err := s.ReadDirectCloseIntent(ctx, key)
	if err != nil {
		return DirectCloseIntent{}, err
	}
	if !found {
		return DirectCloseIntent{}, fmt.Errorf("agentmailbox: close intent disappeared after retry")
	}
	return intent, nil
}

func (s *SQLiteStore) MarkDirectCloseAttention(ctx context.Context, key DirectExecutionKey, reason string) error {
	key, err := key.normalize()
	if err != nil {
		return err
	}
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: durable store unavailable")
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_direct_close_intents
SET phase = ?, next_attempt_at = NULL, last_error = ?, updated_at = ?
WHERE parent_session_id = ? AND origin_turn_id = ? AND task_id = ? AND execution_generation = ?
  AND phase <> ?`,
		DirectClosePhaseAttention, truncateDirectCloseError(errors.New(reason)), formatMailboxTime(time.Now().UTC()),
		key.ParentSessionID, key.OriginTurnID, key.TaskID, key.ExecutionGeneration, DirectClosePhaseClosed)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return fmt.Errorf("agentmailbox: close intent is missing")
	}
	return nil
}

var _ DirectCloseRecoveryStore = (*MemoryStore)(nil)
var _ DirectCloseRecoveryStore = (*SQLiteStore)(nil)
