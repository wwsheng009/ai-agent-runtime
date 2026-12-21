package agentmailbox

import (
	"context"
	"fmt"
	"time"
)

// DirectCloseIntent is a durable restriction, not evidence of cancellation.
// It never authorizes taking ownership from a live or unknown execution.
type DirectCloseIntent struct {
	Key           DirectExecutionKey `json:"execution"`
	RequestID     string             `json:"request_id"`
	Reason        string             `json:"reason"`
	Phase         string             `json:"phase"`
	Attempts      int                `json:"attempts,omitempty"`
	LastError     string             `json:"last_error,omitempty"`
	NextAttemptAt time.Time          `json:"next_attempt_at,omitempty"`
}

const (
	DirectClosePhaseRequested             = "requested"
	DirectClosePhaseCancellationConfirmed = "cancellation_confirmed"
	DirectClosePhaseAttention             = "needs_attention"
	DirectClosePhaseClosed                = "closed"
)

// DurableDirectCloseStore is implemented by SQLiteStore and by MemoryStore for
// host/unit tests. Only a durable implementation provides a production close
// receipt; the in-memory adapter is intentionally not evidence of persistence.
type DurableDirectCloseStore interface {
	BeginDirectClose(context.Context, DirectExecutionKey, string) (DirectCloseIntent, error)
	CompleteDirectClose(context.Context, DirectExecutionKey) error
	HasDirectClose(context.Context, DirectExecutionKey) (bool, error)
}

// DirectCloseRecoveryStore is the durable maintenance surface for close
// intents that survived the actor/process which originally accepted them.
// Recovery is deliberately separate from DurableDirectCloseStore: callers that
// only need the synchronous close receipt do not have to understand retry
// bookkeeping, and a recovery pass never unregisters a required task.
type DirectCloseRecoveryStore interface {
	DurableDirectCloseStore
	ListPendingDirectCloseIntents(context.Context, time.Time, int) ([]DirectCloseIntent, error)
	ReadDirectCloseIntent(context.Context, DirectExecutionKey) (DirectCloseIntent, bool, error)
	ConfirmDirectCloseCancellation(context.Context, DirectExecutionKey) error
	RecordDirectCloseRetry(context.Context, DirectExecutionKey, time.Time, string) (DirectCloseIntent, error)
	MarkDirectCloseAttention(context.Context, DirectExecutionKey, string) error
}

// PrepareRequiredDirectClose must precede any cancellation or cleanup. The
// caller must have resolved a direct child (not batch/Team/job) and fixed K.
func PrepareRequiredDirectClose(ctx context.Context, store Store, key DirectExecutionKey, reason string) (*DirectCloseIntent, error) {
	key, err := resolveDirectExecutionKey(ctx, store, key)
	if err != nil {
		return nil, err
	}
	required, ok := store.(RequiredTaskStore)
	if !ok || required == nil {
		return nil, fmt.Errorf("agentmailbox: required-task store is unavailable")
	}
	tasks, err := required.ListRequiredTasks(ctx, key.ParentSessionID, key.OriginTurnID)
	if err != nil {
		return nil, err
	}
	for _, task := range tasks {
		if task != key.TaskID {
			continue
		}
		durable, ok := store.(DurableDirectCloseStore)
		if !ok {
			return nil, fmt.Errorf("agentmailbox: durable direct close store is unavailable")
		}
		intent, err := durable.BeginDirectClose(ctx, key, reason)
		if err != nil {
			return nil, err
		}
		return &intent, nil
	}
	return nil, nil
}

// CheckDirectCloseAdmission restores the restriction after actor eviction or a
// host restart. Read errors fail closed; a close intent is never cleared by a
// failed caller or used to infer a result. The full execution key is required:
// a task/session id can be reused by another parent turn.
func CheckDirectCloseAdmission(ctx context.Context, store Store, key DirectExecutionKey) error {
	durable, ok := store.(DurableDirectCloseStore)
	if !ok {
		return nil // legacy/unbound/test sessions have no durable intent
	}
	key, err := resolveDirectExecutionKey(ctx, store, key)
	if err != nil {
		return err
	}
	closing, err := durable.HasDirectClose(ctx, key)
	if err != nil {
		return err
	}
	if closing {
		return fmt.Errorf("agentmailbox: execution %s has a durable close intent; retry close, not resume", key.TaskID)
	}
	return nil
}

// ConfirmRequiredDirectCloseCancellation records the independent evidence
// produced by the active close coordinator. Recovery may synthesize a canceled
// terminal only for an intent in this phase; an actor/session lifecycle state
// alone never advances the phase.
func ConfirmRequiredDirectCloseCancellation(ctx context.Context, store Store, key DirectExecutionKey) error {
	recovery, ok := store.(DirectCloseRecoveryStore)
	if !ok || recovery == nil {
		return fmt.Errorf("agentmailbox: direct close recovery store is unavailable")
	}
	resolved, err := resolveDirectExecutionKey(ctx, store, key)
	if err != nil {
		return err
	}
	return recovery.ConfirmDirectCloseCancellation(ctx, resolved)
}

// CloseWaitContext bounds synchronous close work even for background callers.
// A timeout never clears an intent or supplies evidence for a fallback result.
func CloseWaitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, DirectCloseRecoveryTimeout)
}

const DirectCloseRecoveryTimeout = 15 * time.Second
