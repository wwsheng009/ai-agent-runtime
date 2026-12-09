package subagentbatch

import "strings"

// ExecutionStatus is the single lifecycle vocabulary exposed to parent joins,
// supervision projections, and UI adapters. BatchStatus and other domain
// statuses remain storage details; callers must map through this contract.
type ExecutionStatus string

const (
	ExecutionPending   ExecutionStatus = "pending"
	ExecutionRunning   ExecutionStatus = "running"
	ExecutionSucceeded ExecutionStatus = "succeeded"
	ExecutionFailed    ExecutionStatus = "failed"
	ExecutionCanceled  ExecutionStatus = "canceled"
	ExecutionTimedOut  ExecutionStatus = "timed_out"
	ExecutionOrphaned  ExecutionStatus = "orphaned"
)

// ExecutionIDFromBatch is the canonical identity adapter. It aliases BatchID;
// it never allocates or persists a second execution row.
func ExecutionIDFromBatch(batch *SubagentBatch) string {
	if batch == nil {
		return ""
	}
	return strings.TrimSpace(batch.BatchID)
}

func ExecutionStatusFromBatch(status BatchStatus) ExecutionStatus {
	switch status {
	case BatchQueued, BatchParked:
		return ExecutionPending
	case BatchRunning, BatchPartiallyCompleted:
		return ExecutionRunning
	case BatchCompleted:
		return ExecutionSucceeded
	case BatchFailed:
		return ExecutionFailed
	case BatchCanceled:
		return ExecutionCanceled
	case BatchTimedOut:
		return ExecutionTimedOut
	case BatchOrphaned:
		return ExecutionOrphaned
	default:
		return ExecutionPending
	}
}

// ExecutionTerminal reports whether a normalized execution status is final.
func ExecutionTerminal(status ExecutionStatus) bool {
	switch status {
	case ExecutionSucceeded, ExecutionFailed, ExecutionCanceled, ExecutionTimedOut, ExecutionOrphaned:
		return true
	default:
		return false
	}
}
