package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

var subagentTaskCanceledCause = errors.New("task cancellation requested")

func taskCancellationCause(reason string) error {
	if reason = strings.TrimSpace(reason); reason != "" {
		return fmt.Errorf("%w: %s", subagentTaskCanceledCause, reason)
	}
	return subagentTaskCanceledCause
}

// batchCancellationRelay is only a worker-local delivery cache. The store is
// authoritative; coordinators sharing it do not need to share process globals.
// One poller per worker covers both active tasks and future admission.
type batchCancellationRelay struct {
	coordinator *SubagentBatchCoordinator
	batchID     string
	cancelBatch context.CancelFunc
	refreshMu   sync.Mutex
	mu          sync.Mutex
	requested   map[string]string
	active      map[string]context.CancelCauseFunc
}

func (r *batchCancellationRelay) refresh(ctx context.Context) error {
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	batch, err := r.coordinator.store.GetBatch(ctx, r.batchID)
	if err != nil {
		return err
	}
	if batch == nil {
		return fmt.Errorf("subagent batch %q not found", r.batchID)
	}
	if batch.CancelRequestedAt != nil {
		r.cancelBatch()
	}
	store, ok := r.coordinator.store.(subagentbatch.TaskCancellationStore)
	if !ok {
		return nil
	}
	requests, err := store.ListTaskCancellationRequests(ctx, r.batchID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, request := range requests {
		r.requested[request.TaskID] = request.Reason
		if cancel := r.active[request.TaskID]; cancel != nil {
			cancel(taskCancellationCause(request.Reason))
		}
	}
	return nil
}

func (r *batchCancellationRelay) taskContext(parent context.Context, taskID string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	r.mu.Lock()
	r.active[taskID] = cancel
	if reason, requested := r.requested[taskID]; requested {
		cancel(taskCancellationCause(reason))
	}
	r.mu.Unlock()
	// Re-read before admission, not just on a timer: a request may have arrived
	// while this task was blocked on dependencies or a previous writer.
	readCtx, done := context.WithTimeout(parent, 2*time.Second)
	if err := r.refresh(readCtx); err != nil && parent.Err() == nil {
		cancel(err)
	}
	done()
	return ctx, func() {
		r.mu.Lock()
		delete(r.active, taskID)
		r.mu.Unlock()
		cancel(nil)
	}
}

func (c *SubagentBatchCoordinator) cancellationRelay(ctx context.Context, batchID string, cancelBatch context.CancelFunc) (*batchCancellationRelay, func(), error) {
	r := &batchCancellationRelay{coordinator: c, batchID: batchID, cancelBatch: cancelBatch,
		requested: make(map[string]string), active: make(map[string]context.CancelCauseFunc)}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	err := r.refresh(readCtx)
	cancel()
	if err != nil {
		return nil, nil, err
	}
	watchCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				readCtx, cancel := context.WithTimeout(watchCtx, 2*time.Second)
				if err := r.refresh(readCtx); err != nil && watchCtx.Err() == nil {
					c.recordTaskProgressWriteError(batchID, "", err)
				}
				cancel()
			}
		}
	}()
	return r, func() { stop(); <-done }, nil
}

// RequestTaskCancel records only durable intent for the scheduler owner. It
// neither claims an idle batch nor writes a task's execution status/result.
func (c *SubagentBatchCoordinator) RequestTaskCancel(ctx context.Context, batchID, taskID, reason string) error {
	_, err := c.requestTaskCancellation(ctx, batchID, taskID, reason)
	return err
}

// CancelTask preserves the owner/administrator's idle-settlement operation.
func (c *SubagentBatchCoordinator) CancelTask(ctx context.Context, batchID, taskID, reason string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	requested, err := c.requestTaskCancellation(ctx, batchID, taskID, reason)
	if err != nil || !requested {
		return err
	}
	return c.settleIdleCancellation(ctx, strings.TrimSpace(batchID))
}

// ReconcileIdleCancellations consumes durable cancellation intents for batches
// that have no admitted worker. It is a host-owned recovery operation, not a
// request-path shortcut: RequestCancel/RequestTaskCancel remain intent-only.
// Empty parentSessionID is reserved for a host recovery loop that owns the
// shared store; normal callers should pass their parent scope.
func (c *SubagentBatchCoordinator) ReconcileIdleCancellations(ctx context.Context, parentSessionID string, limit int) (int, error) {
	if c == nil || c.store == nil {
		return 0, fmt.Errorf("subagent batch coordinator is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 256
	}
	batches, err := c.store.ListBatches(ctx, subagentbatch.BatchFilter{
		ParentSessionID: strings.TrimSpace(parentSessionID),
		Status:          []subagentbatch.BatchStatus{subagentbatch.BatchQueued, subagentbatch.BatchParked},
		Limit:           limit,
	})
	if err != nil {
		return 0, err
	}
	settled := 0
	for _, candidate := range batches {
		if err := ctx.Err(); err != nil {
			return settled, err
		}
		if err := c.settleIdleCancellation(ctx, candidate.BatchID); err != nil {
			return settled, fmt.Errorf("settle idle cancellation for batch %s: %w", candidate.BatchID, err)
		}
		latest, err := c.store.GetBatch(ctx, candidate.BatchID)
		if err != nil {
			return settled, err
		}
		if latest != nil && latest.Status.Terminal() && !candidate.Status.Terminal() {
			settled++
		}
	}
	return settled, nil
}

func (c *SubagentBatchCoordinator) requestTaskCancellation(ctx context.Context, batchID, taskID, reason string) (bool, error) {
	if c == nil || c.store == nil {
		return false, fmt.Errorf("subagent batch coordinator is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	task, err := c.store.GetTask(ctx, batchID, taskID)
	if err != nil {
		return false, err
	}
	if task == nil {
		return false, fmt.Errorf("subagent task %q not found", taskID)
	}
	if task.Status.Terminal() {
		return false, nil
	}
	store, ok := c.store.(subagentbatch.TaskCancellationStore)
	if !ok {
		return false, fmt.Errorf("subagent batch store does not support durable task cancellation")
	}
	if err := store.RequestTaskCancellation(ctx, batchID, taskID, reason); err != nil {
		// Completion may win the request transaction. It is already converged,
		// but all other errors (including an unreadable store) must propagate.
		var conflict *subagentbatch.VersionConflictError
		if errors.As(err, &conflict) {
			latest, readErr := c.store.GetTask(ctx, batchID, taskID)
			if readErr == nil && latest != nil && latest.Status.Terminal() {
				return false, nil
			}
		}
		return false, err
	}
	return true, nil
}

// settleIdleCancellation claims only a provably idle queued/parked cohort. A
// running row, even without a local actor, belongs to its durable owner. The
// claim CAS arbitrates with initial admission and parked resumers.
func (c *SubagentBatchCoordinator) settleIdleCancellation(ctx context.Context, batchID string) error {
	batch, err := c.store.GetBatch(ctx, batchID)
	if err != nil {
		return err
	}
	if !batch.CanClaimIdleCancellation() {
		return nil
	}
	requested := make(map[string]string)
	if store, ok := c.store.(subagentbatch.TaskCancellationStore); ok {
		requests, err := store.ListTaskCancellationRequests(ctx, batchID)
		if err != nil {
			return err
		}
		for _, request := range requests {
			requested[request.TaskID] = request.Reason
		}
	}
	if batch.CancelRequestedAt == nil && len(requested) == 0 {
		return nil
	}
	records, err := c.store.ListTasks(ctx, batchID)
	if err != nil {
		return err
	}
	// Never infer idleness from a missing owner alone when task rows still say
	// running. Recovery must establish their outcome instead.
	counts := subagentbatch.DeriveTaskCounts(records)
	if counts.Running > 0 {
		// A row that still says running is not idle evidence, even if its owner
		// fields are unexpectedly empty. Recovery must not forge its result.
		return nil
	}
	if batch.CancelRequestedAt == nil {
		// Do not take the cohort fence to settle a parked task while any sibling
		// has no cancellation request. The owner must resume and settle the
		// requested task without stranding the remaining parked work.
		for _, record := range records {
			if !record.Status.Terminal() {
				if _, cancelRequested := requested[record.TaskID]; !cancelRequested {
					return nil
				}
			}
		}
	}
	owner := c.coordinatorOwnerID()
	token := subagentbatch.NewID("fence")
	claimed, err := c.store.UpdateBatch(ctx, batchID, batch.Version, func(current *subagentbatch.SubagentBatch) {
		current.Status = subagentbatch.BatchRunning
		current.OwnerID = owner
		current.FencingToken = token
		current.HeartbeatAt = subagentbatch.Now()
	})
	if err != nil {
		var conflict *subagentbatch.VersionConflictError
		if errors.As(err, &conflict) {
			return nil
		}
		return err
	}
	if claimed == nil || claimed.OwnerID != owner || claimed.FencingToken != token {
		return nil
	}
	// Settlement does not execute a child, so it needs identity, not an
	// executable spec. Legacy queued rows can legitimately have no spec.
	tasks := make([]SubagentTask, len(records))
	reports := make([]SubagentResult, len(tasks))
	for i, record := range records {
		tasks[i] = SubagentTask{ID: record.TaskID, Role: record.Role}
		if record.Status.Terminal() {
			continue
		} // finalize preserves durable capsule
		reason, taskRequested := requested[record.TaskID]
		if batch.CancelRequestedAt != nil {
			reason = batch.CancelReason
		}
		if batch.CancelRequestedAt != nil || taskRequested {
			reports[i].ID = record.TaskID
			reports[i].Success = false
			reports[i].Error = taskCancellationCause(reason).Error()
			reports[i].ErrorCode = "task_canceled"
			reports[i].CancelSource = "task_close"
		}
	}
	finalizeCtx, cancel := context.WithCancel(ctx)
	if batch.CancelRequestedAt != nil {
		cancel()
	}
	defer cancel()
	settlement := batchSettlementFor(batch)
	settlement.claim = subagentbatch.ExecutionClaim{BatchID: batchID, OwnerID: owner, FencingToken: token}
	c.finalizeBatchResults(finalizeCtx, batchID, settlement, tasks, reports, nil)
	latest, err := c.store.GetBatch(ctx, batchID)
	if err != nil {
		return err
	}
	if latest.HoldsRunningFence(token) {
		return fmt.Errorf("subagent batch %s cancellation settlement did not converge", batchID)
	}
	return nil
}
