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
	DefaultRequiredTaskWatchLimit       = 64
	DefaultRequiredTaskWatchMaxAttempts = 3
	DefaultRequiredTaskWatchBackoff     = time.Second
	DefaultRequiredTaskWatchMaxBackoff  = time.Minute
	DefaultRequiredTaskWatchPoll        = 2 * time.Second
	DefaultRequiredTaskWatchGrace       = 5 * time.Second
)

const (
	RequiredTaskWatchPhasePending   = "pending"
	RequiredTaskWatchPhaseAttention = "attention"
	RequiredTaskWatchPhaseSettled   = "settled"
)

// ErrRequiredTaskWatchMissing means this generation is no longer pending
// (removed, superseded, or already handled by another watchdog).
var ErrRequiredTaskWatchMissing = errors.New("agentmailbox: required task watch row is missing")

// RequiredTaskLiveness is the host-injected observation for one required child
// task. Only Alive is healthy evidence; every other value lets the watchdog
// wake the child a bounded number of times and then escalate attention.
type RequiredTaskLiveness string

const (
	RequiredTaskLivenessAlive   RequiredTaskLiveness = "alive"
	RequiredTaskLivenessIdle    RequiredTaskLiveness = "idle"
	RequiredTaskLivenessClosed  RequiredTaskLiveness = "closed"
	RequiredTaskLivenessMissing RequiredTaskLiveness = "missing"
	RequiredTaskLivenessNoLease RequiredTaskLiveness = "no_lease"
)

func (l RequiredTaskLiveness) Stalled() bool {
	return l != RequiredTaskLivenessAlive
}

// RequiredTaskWatchState is one durable required child task plus its watchdog
// bookkeeping. ExecutionGeneration is the latest direct binding generation so
// an attention report passes the gate's stale-generation fence.
type RequiredTaskWatchState struct {
	ParentSessionID     string
	TurnID              string
	TaskID              string
	ExecutionGeneration int64
	Phase               string
	Attempts            int
	NextAttemptAt       time.Time
	LastError           string
	Liveness            RequiredTaskLiveness
	ObservedAt          time.Time
}

// RequiredTaskWatchUpdate is the watchdog-owned part of one observation.
type RequiredTaskWatchUpdate struct {
	Liveness      RequiredTaskLiveness
	Attempts      int
	NextAttemptAt time.Time
	Reason        string
	ObservedAt    time.Time
}

// RequiredTaskWatchStore persists the watchdog state for direct required tasks.
type RequiredTaskWatchStore interface {
	ListPendingRequiredTasks(ctx context.Context, now time.Time, limit int) ([]RequiredTaskWatchState, error)
	RecordRequiredTaskWatch(ctx context.Context, state RequiredTaskWatchState, update RequiredTaskWatchUpdate) (RequiredTaskWatchState, error)
	MarkRequiredTaskAttention(ctx context.Context, state RequiredTaskWatchState, reason string) error
	SettleRequiredTaskWatch(ctx context.Context, state RequiredTaskWatchState, reason string) error
}

var (
	_ RequiredTaskWatchStore = (*MemoryStore)(nil)
	_ RequiredTaskWatchStore = (*SQLiteStore)(nil)
)

// RequiredTaskProbe reports whether a required child task is healthy. Probe
// errors are transient transport/read failures: they never consume the wake
// budget and never create attention.
type RequiredTaskProbe func(ctx context.Context, task RequiredTaskWatchState) (RequiredTaskLiveness, string, error)

// RequiredTaskWake asks the host to revive one stalled child execution.
type RequiredTaskWake func(ctx context.Context, task RequiredTaskWatchState) error

// RequiredTaskWatchOptions bounds one watchdog pass.
type RequiredTaskWatchOptions struct {
	Now          time.Time
	Limit        int
	MaxAttempts  int
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	PollInterval time.Duration
	InitialGrace time.Duration
	Probe        RequiredTaskProbe
	Wake         RequiredTaskWake
}

type RequiredTaskWatchResult struct {
	Scanned     int
	Alive       int
	Observed    int
	Woken       int
	Attention   int
	Settled     int
	ProbeErrors int
}

func normalizeRequiredTaskWatchOptions(options RequiredTaskWatchOptions) RequiredTaskWatchOptions {
	if options.Now.IsZero() {
		options.Now = time.Now().UTC()
	} else {
		options.Now = options.Now.UTC()
	}
	if options.Limit <= 0 {
		options.Limit = DefaultRequiredTaskWatchLimit
	}
	if options.Limit > MaxReadLimit {
		options.Limit = MaxReadLimit
	}
	if options.MaxAttempts <= 0 {
		options.MaxAttempts = DefaultRequiredTaskWatchMaxAttempts
	}
	if options.BaseBackoff <= 0 {
		options.BaseBackoff = DefaultRequiredTaskWatchBackoff
	}
	if options.MaxBackoff <= 0 {
		options.MaxBackoff = DefaultRequiredTaskWatchMaxBackoff
	}
	if options.PollInterval <= 0 {
		options.PollInterval = DefaultRequiredTaskWatchPoll
	}
	if options.InitialGrace <= 0 {
		options.InitialGrace = DefaultRequiredTaskWatchGrace
	}
	return options
}

// ReconcileRequiredTasks is the host recovery/watchdog entry point for direct
// required child tasks. It never fabricates a terminal: stalled tasks are woken
// a bounded number of times and then surface a durable attention report so the
// parent turn cannot park forever behind a child that will never run.
func ReconcileRequiredTasks(ctx context.Context, store Store, options RequiredTaskWatchOptions) (RequiredTaskWatchResult, error) {
	var result RequiredTaskWatchResult
	if store == nil {
		return result, nil
	}
	watch, ok := store.(RequiredTaskWatchStore)
	if !ok || watch == nil {
		return result, nil
	}
	if err := contextErr(ctx); err != nil {
		return result, err
	}
	options = normalizeRequiredTaskWatchOptions(options)
	if options.Probe == nil {
		return result, nil
	}
	tasks, err := watch.ListPendingRequiredTasks(ctx, options.Now, options.Limit)
	if err != nil {
		return result, err
	}
	var errs []error
	for _, task := range tasks {
		if err := contextErr(ctx); err != nil {
			errs = append(errs, err)
			break
		}
		result.Scanned++

		report, settledErr := requiredTaskMailboxState(ctx, store, task)
		if settledErr != nil {
			errs = append(errs, fmt.Errorf("read required task mailbox %s: %w", task.TaskID, settledErr))
			continue
		}
		if report == KindAttention {
			// A request can be resolved by a later progress message. Suspend
			// probing until then without retiring this generation's watch.
			_, err := watch.RecordRequiredTaskWatch(ctx, task, RequiredTaskWatchUpdate{
				NextAttemptAt: options.Now.Add(options.PollInterval),
			})
			if err != nil && !errors.Is(err, ErrRequiredTaskWatchMissing) {
				errs = append(errs, fmt.Errorf("defer required task %s: %w", task.TaskID, err))
			}
			continue
		}
		if report == KindTerminal {
			if err := watch.SettleRequiredTaskWatch(ctx, task, "mailbox report already recorded"); err != nil && !errors.Is(err, ErrRequiredTaskWatchMissing) {
				errs = append(errs, fmt.Errorf("settle required task %s: %w", task.TaskID, err))
				continue
			}
			result.Settled++
			continue
		}

		liveness, reason, probeErr := options.Probe(ctx, task)
		if probeErr == nil && strings.TrimSpace(string(liveness)) == "" {
			probeErr = errors.New("required task probe returned no liveness")
		}
		if probeErr != nil {
			result.ProbeErrors++
			next := options.Now.Add(requiredTaskWatchBackoff(task.Attempts+1, options.BaseBackoff, options.MaxBackoff))
			if _, err := watch.RecordRequiredTaskWatch(ctx, task, RequiredTaskWatchUpdate{
				Liveness:      task.Liveness,
				Attempts:      task.Attempts,
				NextAttemptAt: next,
				Reason:        truncateDirectCloseError(probeErr),
				ObservedAt:    task.ObservedAt,
			}); err != nil && !errors.Is(err, ErrRequiredTaskWatchMissing) {
				errs = append(errs, fmt.Errorf("record required task probe failure %s: %w", task.TaskID, err))
			}
			continue
		}

		if !liveness.Stalled() {
			if _, err := watch.RecordRequiredTaskWatch(ctx, task, RequiredTaskWatchUpdate{
				Liveness:      liveness,
				Attempts:      0,
				NextAttemptAt: options.Now.Add(options.PollInterval),
				Reason:        "",
				ObservedAt:    options.Now,
			}); err != nil && !errors.Is(err, ErrRequiredTaskWatchMissing) {
				errs = append(errs, fmt.Errorf("record required task liveness %s: %w", task.TaskID, err))
				continue
			}
			result.Alive++
			continue
		}

		// First observation of a non-alive task only starts the grace window.
		// The child may legitimately be between registration and first run.
		if task.ObservedAt.IsZero() {
			if _, err := watch.RecordRequiredTaskWatch(ctx, task, RequiredTaskWatchUpdate{
				Liveness:      liveness,
				Attempts:      task.Attempts,
				NextAttemptAt: options.Now.Add(options.InitialGrace),
				Reason:        strings.TrimSpace(reason),
				ObservedAt:    options.Now,
			}); err != nil && !errors.Is(err, ErrRequiredTaskWatchMissing) {
				errs = append(errs, fmt.Errorf("observe required task stall %s: %w", task.TaskID, err))
				continue
			}
			result.Observed++
			continue
		}

		failure := strings.TrimSpace(reason)
		if failure == "" {
			failure = fmt.Sprintf("required task is %s", liveness)
		}
		attempts := task.Attempts
		if attempts < options.MaxAttempts {
			attempts++
			if options.Wake != nil {
				if wakeErr := options.Wake(ctx, task); wakeErr != nil {
					failure = failure + "; wake failed: " + wakeErr.Error()
				}
			}
		}
		next := options.Now.Add(requiredTaskWatchBackoff(attempts, options.BaseBackoff, options.MaxBackoff))
		updated, err := watch.RecordRequiredTaskWatch(ctx, task, RequiredTaskWatchUpdate{
			Liveness:      liveness,
			Attempts:      attempts,
			NextAttemptAt: next,
			Reason:        failure,
			ObservedAt:    options.Now,
		})
		if errors.Is(err, ErrRequiredTaskWatchMissing) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("record required task stall %s: %w", task.TaskID, err))
			continue
		}
		if attempts < options.MaxAttempts {
			result.Woken++
			continue
		}

		attention := newRequiredTaskAttention(updated, failure, options.Now)
		if err := EnqueueOrAppend(ctx, store, attention); err != nil {
			errs = append(errs, fmt.Errorf("persist required task attention %s: %w", task.TaskID, err))
			continue
		}
		if err := watch.MarkRequiredTaskAttention(ctx, updated, failure); err != nil && !errors.Is(err, ErrRequiredTaskWatchMissing) {
			errs = append(errs, fmt.Errorf("mark required task attention %s: %w", task.TaskID, err))
			continue
		}
		result.Attention++
	}
	return result, errors.Join(errs...)
}

func requiredTaskWatchBackoff(attempts int, base, max time.Duration) time.Duration {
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

func requiredTaskMailboxState(ctx context.Context, store Store, task RequiredTaskWatchState) (Kind, error) {
	reader, ok := store.(TaskMessagePager)
	if !ok || reader == nil {
		return "", nil
	}
	var latest Kind
	err := VisitTaskMessages(ctx, reader, task.ParentSessionID, []string{task.TaskID}, func(message Message) bool {
		if message.OriginTurnID != task.TurnID || message.ExecutionGeneration != task.ExecutionGeneration {
			return true
		}
		if latest == "" || message.Kind == KindTerminal {
			latest = message.Kind
		}
		return latest != KindTerminal
	})
	return latest, err
}

func newRequiredTaskAttention(task RequiredTaskWatchState, cause string, now time.Time) Message {
	generation := task.ExecutionGeneration
	if generation <= 0 {
		generation = 1
	}
	summary := "required child task is stalled (" + string(task.Liveness) + ")"
	if detail := truncateDirectCloseError(errors.New(cause)); detail != "" {
		summary += ": " + detail
	}
	messageID := StableMessageID(task.TaskID, task.ParentSessionID, generation, KindAttention, StatusNeedsAttention, "required-watch:stalled\x00"+task.TurnID)
	message, err := (Message{
		MessageID:           messageID,
		ParentSessionID:     task.ParentSessionID,
		OriginTurnID:        task.TurnID,
		ExecutionGeneration: generation,
		TaskID:              task.TaskID,
		ChildID:             task.TaskID,
		Kind:                KindAttention,
		Status:              StatusNeedsAttention,
		Summary:             summary,
		ResultRef:           "required_task_watchdog:" + task.TaskID,
		ErrorClass:          "required_task_stalled",
		Retryable:           true,
		CreatedAt:           now.UTC(),
	}).Normalize()
	if err != nil {
		return Message{
			MessageID:           messageID,
			ParentSessionID:     task.ParentSessionID,
			OriginTurnID:        task.TurnID,
			ExecutionGeneration: generation,
			TaskID:              task.TaskID,
			ChildID:             task.TaskID,
			Kind:                KindAttention,
			Status:              StatusNeedsAttention,
			Summary:             summary,
			ResultRef:           "required_task_watchdog:" + task.TaskID,
			ErrorClass:          "required_task_stalled",
			Retryable:           true,
			CreatedAt:           now.UTC(),
		}
	}
	return message
}

func requiredTaskWatchMapKey(parentSessionID, turnID, taskID string) string {
	return parentSessionID + "\x00" + turnID + "\x00" + taskID
}

func (s *MemoryStore) ListPendingRequiredTasks(ctx context.Context, now time.Time, limit int) ([]RequiredTaskWatchState, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	limit = NormalizeReadLimit(limit)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]RequiredTaskWatchState, 0, limit)
	for requiredKey, tasks := range s.required {
		parts := strings.SplitN(requiredKey, "\x00", 2)
		if len(parts) != 2 {
			continue
		}
		parentSessionID, turnID := parts[0], parts[1]
		for taskID := range tasks {
			generation := s.latestDirectGenerationLocked(parentSessionID, turnID, taskID)
			if generation <= 0 {
				continue
			}
			state := s.requiredWatch[requiredTaskWatchMapKey(parentSessionID, turnID, taskID)]
			if state.Phase == "" {
				state.Phase = RequiredTaskWatchPhasePending
			}
			if state.Phase != RequiredTaskWatchPhasePending {
				continue
			}
			if !state.NextAttemptAt.IsZero() && state.NextAttemptAt.After(now) {
				continue
			}
			state.ParentSessionID = parentSessionID
			state.TurnID = turnID
			state.TaskID = taskID
			state.ExecutionGeneration = generation
			out = append(out, state)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ParentSessionID != out[j].ParentSessionID {
			return out[i].ParentSessionID < out[j].ParentSessionID
		}
		if out[i].TurnID != out[j].TurnID {
			return out[i].TurnID < out[j].TurnID
		}
		return out[i].TaskID < out[j].TaskID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) latestDirectGenerationLocked(parentSessionID, turnID, taskID string) int64 {
	var generation int64
	for _, binding := range s.directBindings {
		if binding.ParentSessionID == parentSessionID &&
			binding.OriginTurnID == turnID &&
			binding.TaskID == taskID &&
			binding.ExecutionGeneration > generation {
			generation = binding.ExecutionGeneration
		}
	}
	return generation
}

func (s *MemoryStore) RecordRequiredTaskWatch(ctx context.Context, state RequiredTaskWatchState, update RequiredTaskWatchUpdate) (RequiredTaskWatchState, error) {
	if err := contextErr(ctx); err != nil {
		return RequiredTaskWatchState{}, err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(state.ParentSessionID, state.TurnID, state.TaskID)
	if err != nil {
		return RequiredTaskWatchState{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	requiredKey := parentSessionID + "\x00" + turnID
	if _, ok := s.required[requiredKey][taskID]; !ok || !s.currentWatchGenerationLocked(state, parentSessionID, turnID, taskID) {
		return RequiredTaskWatchState{}, ErrRequiredTaskWatchMissing
	}
	key := requiredTaskWatchMapKey(parentSessionID, turnID, taskID)
	current, ok := s.requiredWatch[key]
	if ok && current.Phase != "" && current.Phase != RequiredTaskWatchPhasePending {
		return RequiredTaskWatchState{}, ErrRequiredTaskWatchMissing
	}
	updated := state
	updated.ParentSessionID, updated.TurnID, updated.TaskID = parentSessionID, turnID, taskID
	updated.Phase = RequiredTaskWatchPhasePending
	updated.Liveness = update.Liveness
	updated.Attempts = update.Attempts
	updated.NextAttemptAt = update.NextAttemptAt
	updated.LastError = truncateDirectCloseError(errors.New(update.Reason))
	updated.ObservedAt = update.ObservedAt
	if s.requiredWatch == nil {
		s.requiredWatch = make(map[string]RequiredTaskWatchState)
	}
	s.requiredWatch[key] = updated
	return updated, nil
}

func (s *MemoryStore) MarkRequiredTaskAttention(ctx context.Context, state RequiredTaskWatchState, reason string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(state.ParentSessionID, state.TurnID, state.TaskID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	requiredKey := parentSessionID + "\x00" + turnID
	if _, ok := s.required[requiredKey][taskID]; !ok || !s.currentWatchGenerationLocked(state, parentSessionID, turnID, taskID) {
		return ErrRequiredTaskWatchMissing
	}
	key := requiredTaskWatchMapKey(parentSessionID, turnID, taskID)
	current := s.requiredWatch[key]
	if current.Phase != "" && current.Phase != RequiredTaskWatchPhasePending {
		return ErrRequiredTaskWatchMissing
	}
	current.ParentSessionID, current.TurnID, current.TaskID = parentSessionID, turnID, taskID
	current.ExecutionGeneration = state.ExecutionGeneration
	current.Phase = RequiredTaskWatchPhaseAttention
	current.NextAttemptAt = time.Time{}
	current.LastError = truncateDirectCloseError(errors.New(reason))
	current.Liveness = state.Liveness
	current.Attempts = state.Attempts
	current.ObservedAt = state.ObservedAt
	if s.requiredWatch == nil {
		s.requiredWatch = make(map[string]RequiredTaskWatchState)
	}
	s.requiredWatch[key] = current
	return nil
}

func (s *MemoryStore) currentWatchGenerationLocked(state RequiredTaskWatchState, parent, turn, task string) bool {
	return state.ExecutionGeneration > 0 && state.ExecutionGeneration == s.latestDirectGenerationLocked(parent, turn, task)
}

func (s *MemoryStore) SettleRequiredTaskWatch(ctx context.Context, state RequiredTaskWatchState, reason string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(state.ParentSessionID, state.TurnID, state.TaskID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentWatchGenerationLocked(state, parentSessionID, turnID, taskID) {
		return ErrRequiredTaskWatchMissing
	}
	key := requiredTaskWatchMapKey(parentSessionID, turnID, taskID)
	current := s.requiredWatch[key]
	if current.Phase != "" && current.Phase != RequiredTaskWatchPhasePending {
		return ErrRequiredTaskWatchMissing
	}
	current.ParentSessionID, current.TurnID, current.TaskID = parentSessionID, turnID, taskID
	current.ExecutionGeneration = state.ExecutionGeneration
	current.Phase = RequiredTaskWatchPhaseSettled
	current.NextAttemptAt = time.Time{}
	current.LastError = truncateDirectCloseError(errors.New(reason))
	if s.requiredWatch == nil {
		s.requiredWatch = make(map[string]RequiredTaskWatchState)
	}
	s.requiredWatch[key] = current
	return nil
}

func ensureRequiredTaskWatchColumns(ctx context.Context, db *sql.DB) error {
	for _, column := range []struct {
		name, definition string
	}{
		{"watch_phase", "TEXT NOT NULL DEFAULT 'pending'"},
		{"watch_attempts", "INTEGER NOT NULL DEFAULT 0"},
		{"watch_next_attempt_at", "TEXT NULL"},
		{"watch_last_error", "TEXT NOT NULL DEFAULT ''"},
		{"watch_liveness", "TEXT NOT NULL DEFAULT ''"},
		{"watch_observed_at", "TEXT NULL"},
	} {
		if err := ensureSQLiteColumn(ctx, db, "agent_mailbox_required_tasks", column.name, column.definition); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLiteStore) ListPendingRequiredTasks(ctx context.Context, now time.Time, limit int) ([]RequiredTaskWatchState, error) {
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
SELECT r.parent_session_id, r.turn_id, r.task_id,
       COALESCE((
           SELECT MAX(b.execution_generation)
           FROM agent_mailbox_direct_execution_bindings b
           WHERE b.parent_session_id = r.parent_session_id
             AND b.origin_turn_id = r.turn_id
             AND b.task_id = r.task_id
       ), 0),
       r.watch_phase, r.watch_attempts, r.watch_next_attempt_at,
       r.watch_last_error, r.watch_liveness, r.watch_observed_at
FROM agent_mailbox_required_tasks r
WHERE r.watch_phase = ?
  AND EXISTS (
      SELECT 1 FROM agent_mailbox_direct_execution_bindings b
      WHERE b.parent_session_id = r.parent_session_id
        AND b.origin_turn_id = r.turn_id
        AND b.task_id = r.task_id
  )
  AND (r.watch_next_attempt_at IS NULL OR julianday(r.watch_next_attempt_at) <= julianday(?))
ORDER BY r.registered_at ASC, r.task_id ASC
LIMIT ?`, RequiredTaskWatchPhasePending, formatMailboxTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RequiredTaskWatchState, 0, limit)
	for rows.Next() {
		var state RequiredTaskWatchState
		var next, observed sql.NullString
		var liveness string
		if err := rows.Scan(
			&state.ParentSessionID,
			&state.TurnID,
			&state.TaskID,
			&state.ExecutionGeneration,
			&state.Phase,
			&state.Attempts,
			&next,
			&state.LastError,
			&liveness,
			&observed,
		); err != nil {
			return nil, err
		}
		state.Liveness = RequiredTaskLiveness(liveness)
		parsedNext, parseErr := parseMailboxNullTime(next)
		if parseErr != nil {
			return nil, fmt.Errorf("agentmailbox: parse required task watch next time: %w", parseErr)
		}
		parsedObserved, parseErr := parseMailboxNullTime(observed)
		if parseErr != nil {
			return nil, fmt.Errorf("agentmailbox: parse required task watch observed time: %w", parseErr)
		}
		state.NextAttemptAt = parsedNext
		state.ObservedAt = parsedObserved
		out = append(out, state)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func parseMailboxNullTime(value sql.NullString) (time.Time, error) {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value.String)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

// Recheck ownership in the UPDATE itself. A follow-up can reset the same
// required row while the probe or wake is outside the database.
const pendingWatchWhere = `
WHERE parent_session_id = ? AND turn_id = ? AND task_id = ? AND watch_phase = ?
 AND ? = (SELECT MAX(b.execution_generation) FROM agent_mailbox_direct_execution_bindings b
          WHERE b.parent_session_id = agent_mailbox_required_tasks.parent_session_id
            AND b.origin_turn_id = agent_mailbox_required_tasks.turn_id
            AND b.task_id = agent_mailbox_required_tasks.task_id)`

func checkWatchUpdate(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrRequiredTaskWatchMissing
	}
	return nil
}

func (s *SQLiteStore) RecordRequiredTaskWatch(ctx context.Context, state RequiredTaskWatchState, update RequiredTaskWatchUpdate) (RequiredTaskWatchState, error) {
	if s == nil || s.db == nil {
		return RequiredTaskWatchState{}, fmt.Errorf("agentmailbox: durable store unavailable")
	}
	if err := contextErr(ctx); err != nil {
		return RequiredTaskWatchState{}, err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(state.ParentSessionID, state.TurnID, state.TaskID)
	if err != nil {
		return RequiredTaskWatchState{}, err
	}
	var next interface{}
	if !update.NextAttemptAt.IsZero() {
		next = formatMailboxTime(update.NextAttemptAt)
	}
	var observed interface{}
	if !update.ObservedAt.IsZero() {
		observed = formatMailboxTime(update.ObservedAt)
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_required_tasks
SET watch_liveness = ?, watch_attempts = ?, watch_next_attempt_at = ?,
    watch_last_error = ?, watch_observed_at = ?`+pendingWatchWhere,
		string(update.Liveness), update.Attempts, next,
		truncateDirectCloseError(errors.New(update.Reason)), observed,
		parentSessionID, turnID, taskID, RequiredTaskWatchPhasePending, state.ExecutionGeneration)
	if err := checkWatchUpdate(result, err); err != nil {
		return RequiredTaskWatchState{}, err
	}
	updated := state
	updated.ParentSessionID, updated.TurnID, updated.TaskID = parentSessionID, turnID, taskID
	updated.Phase = RequiredTaskWatchPhasePending
	updated.Liveness = update.Liveness
	updated.Attempts = update.Attempts
	updated.NextAttemptAt = update.NextAttemptAt
	updated.LastError = truncateDirectCloseError(errors.New(update.Reason))
	updated.ObservedAt = update.ObservedAt
	return updated, nil
}

func (s *SQLiteStore) MarkRequiredTaskAttention(ctx context.Context, state RequiredTaskWatchState, reason string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: durable store unavailable")
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(state.ParentSessionID, state.TurnID, state.TaskID)
	if err != nil {
		return err
	}
	observed := state.ObservedAt
	if observed.IsZero() {
		observed = time.Now().UTC()
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_required_tasks
SET watch_phase = ?, watch_next_attempt_at = NULL, watch_last_error = ?,
    watch_liveness = ?, watch_attempts = ?, watch_observed_at = ?`+pendingWatchWhere,
		RequiredTaskWatchPhaseAttention, truncateDirectCloseError(errors.New(reason)),
		string(state.Liveness), state.Attempts, formatMailboxTime(observed),
		parentSessionID, turnID, taskID, RequiredTaskWatchPhasePending, state.ExecutionGeneration)
	return checkWatchUpdate(result, err)
}

func (s *SQLiteStore) SettleRequiredTaskWatch(ctx context.Context, state RequiredTaskWatchState, reason string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: durable store unavailable")
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	parentSessionID, turnID, taskID, err := normalizeRequiredTaskValues(state.ParentSessionID, state.TurnID, state.TaskID)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_required_tasks
SET watch_phase = ?, watch_next_attempt_at = NULL, watch_last_error = ?, watch_observed_at = ?`+pendingWatchWhere,
		RequiredTaskWatchPhaseSettled, truncateDirectCloseError(errors.New(reason)),
		formatMailboxTime(time.Now().UTC()),
		parentSessionID, turnID, taskID, RequiredTaskWatchPhasePending, state.ExecutionGeneration)
	return checkWatchUpdate(result, err)
}
