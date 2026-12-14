package subagentbatch

import (
	"context"
	"database/sql"
	"maps"
)

// RecoverySnapshot freezes the observations behind a scanner's decision.
// Neither a task write nor a child re-park advances the batch version.
type RecoverySnapshot struct {
	id, owner, token string
	version          int64
	status           BatchStatus
	tasks            map[string]int64
	outbox           bool
}

func NewRecoverySnapshot(batch *SubagentBatch, tasks []SubagentTaskRecord) *RecoverySnapshot {
	r := &RecoverySnapshot{
		id: batch.BatchID, version: batch.Version, status: batch.Status,
		owner: batch.OwnerID, token: batch.FencingToken,
		tasks: make(map[string]int64, len(tasks)),
	}
	for _, task := range tasks {
		r.tasks[task.TaskID] = task.Version
	}
	return r
}

type recoverySnapshotKey struct{}

// WriteContext scopes the precondition to a single management CAS through
// BatchStore decorators. Never pass it to the admitted worker.
func (r *RecoverySnapshot) WriteContext(ctx context.Context) context.Context {
	frozen := *r
	frozen.tasks = maps.Clone(r.tasks)
	return context.WithValue(ctx, recoverySnapshotKey{}, &frozen)
}

func (r *RecoverySnapshot) check(ctx context.Context, tx *sql.Tx, batch *SubagentBatch, tasks []SubagentTaskRecord) error {
	if batch.BatchID != r.id || batch.Version != r.version || batch.Status != r.status ||
		batch.OwnerID != r.owner || batch.FencingToken != r.token || len(tasks) != len(r.tasks) {
		return terminalBatchWriteConflict(batch)
	}
	for _, task := range tasks {
		if v, ok := r.tasks[task.TaskID]; !ok || v != task.Version {
			return terminalBatchWriteConflict(batch)
		}
	}
	return nil
}

// apply runs after the ordinary batch transition checks and before the CAS.
// The only permitted task mutations are binding an admitted child and timing
// out unfinished tasks on a verified, expired deadline.
func (r *RecoverySnapshot) apply(ctx context.Context, tx *sql.Tx, before, next *SubagentBatch) error {
	tasks, err := listTasksTx(ctx, tx, before.BatchID)
	if err != nil {
		return err
	}
	if err := r.check(ctx, tx, before, tasks); err != nil {
		return err
	}
	now := Now()
	expired := !before.BatchDeadline.IsZero() && !before.BatchDeadline.After(now)
	switch next.Status {
	case BatchOrphaned:
		return nil
	case BatchTimedOut:
		if !expired {
			return terminalBatchWriteConflict(before)
		}
	default:
		return terminalBatchWriteConflict(before)
	}
	for i := range tasks {
		task := &tasks[i]
		if next.Status == BatchTimedOut {
			if task.Status.Terminal() {
				continue
			}
			if err := ValidateTaskTransition(task.Status, TaskTimedOut); err != nil {
				return err
			}
			task.Status, task.FinishedAt = TaskTimedOut, &now
			task.ErrorClass, task.ErrorCode = "timeout", next.ErrorDetail
		}
		task.UpdatedAt = now
		if err := overwriteTaskRow(ctx, tx, before.BatchID, task.TaskID, task.Version, task); err != nil {
			return err
		}
		task.Version++
		if err := enqueueChildReportTx(ctx, tx, before, task, r.outbox); err != nil {
			return err
		}
	}
	if next.Status == BatchTimedOut {
		next.TimedOutCount = DeriveTaskCounts(tasks).TimedOut
	}
	return nil
}
