package subagentbatch

import (
	"context"
	"time"
)

// StoreConfig controls persistence settings for the batch store.
type StoreConfig struct {
	// Path is the on-disk SQLite file path. Empty means in-memory.
	Path string
	// DSN overrides Path when set (advanced).
	DSN string
}

// BatchUpdate is a CAS-friendly mutation: the callback must be monotonic and
// idempotent; the store bumps Version and writes a new UpdatedAt.
type BatchUpdate func(*SubagentBatch)

// TaskUpdate is a CAS-friendly mutation on a task record.
type TaskUpdate func(*SubagentTaskRecord)

// BatchFilter selects batches for listing/recovery.
type BatchFilter struct {
	ParentSessionID string
	RootScopeID     string
	Status          []BatchStatus
	ExecutionMode   []ExecutionMode
	Limit           int
}

// BatchStore persists the durable subagent batch control plane
// (plan §4.1 control plane). Implementations must provide version/CAS and
// idempotency so late events, recovery and cancel requests cannot overwrite
// each other.
type BatchStore interface {
	// CreateBatch inserts a batch and its task records atomically. When
	// IdempotencyKey is set and an existing batch holds the same key under the
	// same parent session, the existing batch is returned with found=true and
	// nothing is inserted.
	CreateBatch(ctx context.Context, batch *SubagentBatch, tasks []SubagentTaskRecord) (created bool, err error)

	// GetBatch returns one batch by id.
	GetBatch(ctx context.Context, batchID string) (*SubagentBatch, error)

	// ListBatches returns batches matching the filter (empty filter = all,
	// newest first).
	ListBatches(ctx context.Context, filter BatchFilter) ([]SubagentBatch, error)

	// UpdateBatch applies a CAS update. expectedVersion -1 skips the CAS guard.
	UpdateBatch(ctx context.Context, batchID string, expectedVersion int64, update BatchUpdate) (*SubagentBatch, error)

	// GetTask returns one task record.
	GetTask(ctx context.Context, batchID, taskID string) (*SubagentTaskRecord, error)

	// ListTasks returns task records for a batch in order_index order.
	ListTasks(ctx context.Context, batchID string) ([]SubagentTaskRecord, error)

	// UpdateTask applies a CAS update to one task.
	UpdateTask(ctx context.Context, batchID, taskID string, expectedVersion int64, update TaskUpdate) (*SubagentTaskRecord, error)

	// UpdateTasks applies updates to many tasks; used when the whole cohort
	// changes together. Each update is keyed by task id.
	UpdateTasks(ctx context.Context, batchID string, updates map[string]TaskUpdate) error

	// RecordTaskResult persists a task result capsule and updates the task's
	// terminal status atomically.
	RecordTaskResult(ctx context.Context, batchID, taskID string, expectedVersion int64, status TaskStatus, result *TaskResult) error

	// Recoverable returns batches that are not terminal and may need resume or
	// orphan classification after process restart.
	Recoverable(ctx context.Context, limit int) ([]SubagentBatch, error)

	// IsDurable reports whether the store survives a process restart. An
	// in-memory store answers false, and the I9 durability gate (design §6.13)
	// must then degrade supervised suspension to the legacy synchronous path
	// instead of returning a batch handle whose state dies with the process.
	IsDurable() bool

	// ParkTurnSuspension upserts the §6.12 parked-turn record for one parent
	// turn. Callers must check IsDurable first: on a non-durable store the
	// record cannot outlive the process and must not be written at all.
	ParkTurnSuspension(ctx context.Context, record *TurnSuspension) error

	// GetTurnSuspension returns one parked-turn record; ok=false when absent.
	GetTurnSuspension(ctx context.Context, sessionID, turnID string) (*TurnSuspension, bool, error)

	// ListTurnSuspensions returns every parked-turn record of one session,
	// newest parked first. Read-only: the settlement wake path uses it to find
	// a turn that may have settled after its run ended, and diagnostics use it
	// to report the durable waiting state.
	ListTurnSuspensions(ctx context.Context, sessionID string) ([]*TurnSuspension, error)

	// ListAllTurnSuspensions returns every parked-turn record in the store,
	// newest parked first. The periodic settlement sweep (self-heal layer 3,
	// 真机 2026-10-10) needs a store-wide view: an orphaned record whose
	// terminal wake and next run both went missing is otherwise never visited
	// again, and the session keeps rendering "Waiting for subagents" forever.
	ListAllTurnSuspensions(ctx context.Context) ([]*TurnSuspension, error)

	// ClearTurnSuspension removes a parked-turn record (resume or abort).
	ClearTurnSuspension(ctx context.Context, sessionID, turnID string) error

	Close() error
}

// TurnResultsConsumptionCASStore is the identity-fenced synthesis receipt
// capability. Runtime paths that can race with a re-park must use this instead
// of any turn-only mutation: the receipt only applies to the exact episode,
// park timestamp and result segment observed by the caller.
type TurnResultsConsumptionCASStore interface {
	MarkTurnResultsConsumedIfMatch(
		ctx context.Context,
		sessionID, turnID, episodeID string,
		parkedAt time.Time,
		Epoch int,
	) (matched bool, err error)
}

// TaskCancellationStore records cancellation requests independently from task
// completion. A request is durable intent; only the owning worker may settle
// the task after its execution context has unwound.
type TaskCancellationStore interface {
	RequestTaskCancellation(ctx context.Context, batchID, taskID, reason string) error
	ListTaskCancellationRequests(ctx context.Context, batchID string) ([]TaskCancellationRequest, error)
}

// TaskCancellationRequest is a durable request for one task. It does not imply
// that the task has stopped or that its terminal result has been persisted.
type TaskCancellationRequest struct {
	BatchID     string
	TaskID      string
	Reason      string
	RequestedAt time.Time
}

// TurnStallRecoveryStore is the durable recovery capability for a parked turn
// whose resume was proven started (status=running) but whose parent run never
// finished. Such a row has no lease, so neither the expired-lease recovery
// (delivering only) nor the parked sweep can visit it: without this transition
// the turn is stranded and the session renders "Waiting for subagents" forever.
type TurnStallRecoveryStore interface {
	// ListStalledRunningTurns returns up to limit running rows whose resume
	// started before the cutoff.
	ListStalledRunningTurns(ctx context.Context, before time.Time, limit int) ([]*TurnSuspension, error)
	// ReopenRunningTurn moves one running row back to parked (version+1,
	// epoch+1, cleared resume marker) so the resume path may lease it again.
	ReopenRunningTurn(ctx context.Context, sessionID, turnID string, expectedVersion int64, now time.Time) (bool, error)
}

// TurnAttemptResetStore is an explicit operator repair. Automatic recovery must
// use TurnLegacyRepairStore instead: a process-start cutoff is not durable.
type TurnAttemptResetStore interface {
	ResetTurnAttempt(ctx context.Context, sessionID, turnID string, expectedEpoch int64, minAttempt int, now time.Time) (bool, error)
}

// TurnLegacyRepairStore resets an exact version/epoch-fenced legacy exhausted
// snapshot and writes its one-shot repair receipt in the same transaction.
// A named episode cannot buy another reset by changing epoch/park time, clearing
// its row, or restarting. An anonymous legacy row is keyed by its park time.
// Automatic callers must never fall back to the independent operator reset.
type TurnLegacyRepairStore interface {
	RepairLegacyTurnAttempt(ctx context.Context, expected *TurnSuspension, minAttempt int, now time.Time) (bool, error)
}

// TurnResumeDeliveryStore spends the automatic-resume budget at the only
// moment a delivery is proven: after the settlement resume was injected into
// the parent actor. Charging the budget at every parent run end instead let a
// user turn that merely ended while a child result was unread consume the
// retries of a resume that never happened, which stranded the parked turn on
// the ceiling with no delivery in its history.
type TurnResumeDeliveryStore interface {
	// RecordTurnResumeDelivery atomically inserts the captured segment's durable
	// receipt and charges once. Duplicate, stale, consumed or exhausted => false.
	RecordTurnResumeDelivery(ctx context.Context, expected *TurnSuspension, maxAttempts int, now time.Time) (bool, error)
}

// TurnSuspensionCASStore is the optional identity-fenced removal capability
// for parked turns. It is intentionally separate from BatchStore so custom
// stores can remain source-compatible while durable stores prevent an old
// settlement/sweep from deleting a newer park episode for the same
// (session_id, turn_id).
type TurnSuspensionCASStore interface {
	// ClearTurnSuspensionIfMatch removes the row only when its episode,
	// parked-at and settlement-epoch identity still match. The epoch fence is
	// required because appending a new obligation to the same park episode keeps
	// episode/parked-at stable while advancing the result segment. matched=false
	// is a benign compare-and-swap miss (the row was replaced, advanced, cleared,
	// or never existed).
	ClearTurnSuspensionIfMatch(
		ctx context.Context,
		sessionID, turnID, episodeID string,
		parkedAt time.Time,
		Epoch int,
	) (matched bool, err error)
}

// TurnSuspensionRetryStore is the optional atomic mutation used when a parked
// turn settled but its child results were not consumed. The bump must be
// identity-fenced and bounded so concurrent run-end observers cannot create an
// unbounded retry loop or advance a newer park episode by mistake.
type TurnSuspensionRetryStore interface {
	// BumpUnconsumedSettlementRetry advances the settlement epoch and retry
	// counter for one exact parked episode snapshot. expectedVersion fences the
	// mutation so concurrent run-end observers holding the same snapshot cannot
	// spend the bounded retry budget multiple times. It only applies while the
	// record is still unconsumed and below maxRetries. applied=false is a benign
	// CAS miss (stale version, already consumed, at the limit, or replaced).
	BumpUnconsumedSettlementRetry(
		ctx context.Context,
		sessionID, turnID, episodeID string,
		parkedAt time.Time,
		expectedVersion int64,
		maxRetries int,
	) (applied bool, err error)
}

// TurnSuspensionVersionStore is the optional optimistic-concurrency park
// mutation. record.Version is the version observed by the caller; the store
// applies the write only when the durable row still has that version. A zero
// expected version means "insert a new row".
type TurnSuspensionVersionStore interface {
	ParkTurnSuspensionIfMatch(ctx context.Context, record *TurnSuspension) (applied bool, err error)
}

// ParkTurnSuspensionVersioned applies a parked-turn write through the durable
// CAS capability. Custom/test stores without CAS keep the legacy unconditional
// write behavior. Callers treat applied=false as a benign conflict and retry /
// project a degradation instead of assuming the write landed.
func ParkTurnSuspensionVersioned(ctx context.Context, store BatchStore, record *TurnSuspension) (bool, error) {
	if store == nil || record == nil {
		return false, nil
	}
	if versioned, ok := store.(TurnSuspensionVersionStore); ok && versioned != nil {
		return versioned.ParkTurnSuspensionIfMatch(ctx, record)
	}
	return true, store.ParkTurnSuspension(ctx, record)
}

// Clock is an injectable time source for deterministic tests.
type Clock func() time.Time

// Now is the default clock.
func Now() time.Time { return time.Now().UTC() }
