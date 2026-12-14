package subagentbatch

import (
	"bytes"
	"context"
	"strings"
)

// ExecutionClaim identifies one admission, not merely the coordinator. A
// heartbeat can advance Version without changing this identity. Never rebuild
// a worker's claim from a fresh read of the batch it is about to write.
type ExecutionClaim struct {
	BatchID      string
	OwnerID      string
	FencingToken string
}

func (claim ExecutionClaim) Matches(batch *SubagentBatch) bool {
	return batch != nil && strings.TrimSpace(claim.BatchID) != "" &&
		strings.TrimSpace(claim.OwnerID) != "" && strings.TrimSpace(claim.FencingToken) != "" &&
		claim.BatchID == batch.BatchID && claim.OwnerID == batch.OwnerID && claim.FencingToken == batch.FencingToken
}

// CanSettle allows an in-flight owner to finish an explicit legacy cancellation.
// The task transition and terminal-write guards still apply.
func (claim ExecutionClaim) CanSettle(batch *SubagentBatch) bool {
	return claim.Matches(batch) && (batch.Status == BatchRunning || batch.Status == BatchPartiallyCompleted || batch.Status == BatchCanceled)
}

type executionClaimKey struct{}

// WriteContext passes a value copy through BatchStore decorators. Scope it to
// persistence, never to child execution (which may start another batch).
func (claim ExecutionClaim) WriteContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, executionClaimKey{}, claim)
}

// validateTaskExecution runs against the batch read in the write transaction.
// Parked is deliberately unowned, not a legacy writable state. Task writes
// must wait for a new admission; expiry is a separate management transaction.
func validateTaskExecution(ctx context.Context, batch *SubagentBatch) error {
	claim, supplied := ctx.Value(executionClaimKey{}).(ExecutionClaim)
	if supplied {
		if !claim.CanSettle(batch) {
			return terminalBatchWriteConflict(batch)
		}
	} else if batch.Status == BatchParked || batch.OwnerID != "" || batch.FencingToken != "" {
		return terminalBatchWriteConflict(batch)
	}
	return nil
}

// applyBatchUpdate separates worker commits from the existing management
// CAS. An unclaimed writer may request cancellation, maintain/replace the lease
// or converge a specific stale snapshot, but not publish an execution outcome.
func applyBatchUpdate(ctx context.Context, batch *SubagentBatch, expectedVersion int64, update BatchUpdate) error {
	if claim, supplied := ctx.Value(executionClaimKey{}).(ExecutionClaim); supplied {
		if !claim.CanSettle(batch) {
			return terminalBatchWriteConflict(batch)
		}
		update(batch)
		if batch.Status == BatchParked {
			if batch.OwnerID != "" || batch.FencingToken != "" {
				return terminalBatchWriteConflict(batch)
			}
		} else if !claim.Matches(batch) {
			return terminalBatchWriteConflict(batch)
		}
		return nil
	}
	if batch.OwnerID == "" && batch.FencingToken == "" {
		update(batch)
		return nil // initial/resume admission and legacy unowned records
	}
	before := *batch
	before.ResultSummary = bytes.Clone(batch.ResultSummary)
	finished := timeFromPtr(batch.FinishedAt)
	update(batch)
	if !bytes.Equal(before.ResultSummary, batch.ResultSummary) {
		return terminalBatchWriteConflict(&before)
	}
	if before.Status != batch.Status {
		if expectedVersion != before.Version || (batch.Status != BatchOrphaned && batch.Status != BatchTimedOut) ||
			before.OwnerID != batch.OwnerID || before.FencingToken != batch.FencingToken {
			return terminalBatchWriteConflict(&before)
		}
		return nil
	}
	if before.RunningCount != batch.RunningCount || before.QueuedCount != batch.QueuedCount ||
		before.CompletedCount != batch.CompletedCount || before.FailedCount != batch.FailedCount ||
		before.TimedOutCount != batch.TimedOutCount || before.CanceledCount != batch.CanceledCount ||
		before.ErrorClass != batch.ErrorClass || before.ErrorDetail != batch.ErrorDetail ||
		!finished.Equal(timeFromPtr(batch.FinishedAt)) {
		return terminalBatchWriteConflict(&before)
	}
	if before.OwnerID != batch.OwnerID || before.FencingToken != batch.FencingToken {
		if expectedVersion != before.Version || before.Status != BatchRunning ||
			strings.TrimSpace(batch.OwnerID) == "" || strings.TrimSpace(batch.FencingToken) == "" {
			return terminalBatchWriteConflict(&before)
		}
	}
	return nil
}
