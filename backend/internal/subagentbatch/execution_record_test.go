package subagentbatch

import (
	"testing"
	"time"
)

// TestExecutionRecordFromBatchIsDerivedNotDuplicated pins that the unified
// record is a read projection of the batch row: same identity, same status, no
// extra persisted state.
func TestExecutionRecordFromBatchIsDerivedNotDuplicated(t *testing.T) {
	started := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	finished := started.Add(time.Minute)
	batch := &SubagentBatch{
		BatchID: "batch-rec", RootScopeID: "root", ParentSessionID: "sess",
		ParentTurnID: "turn", ParentEpisodeID: "ep", ParentToolCallID: "call",
		Status: BatchFailed, ErrorClass: "boom", ErrorDetail: "provider timeout",
		CreatedAt: started, StartedAt: &started, FinishedAt: &finished, Version: 3,
	}
	record, ok := ExecutionRecordFromBatch(batch)
	if !ok {
		t.Fatal("expected a record for a non-nil batch")
	}
	if record.ExecutionID != "batch-rec" || record.Kind != ExecutionKindBatch {
		t.Fatalf("identity = %q/%q", record.ExecutionID, record.Kind)
	}
	if record.Status != ExecutionFailed {
		t.Fatalf("status = %q", record.Status)
	}
	if record.ParentEpisodeID != "ep" || record.ParentToolCall != "call" {
		t.Fatalf("parent link lost: %+v", record)
	}
	if record.Disposition != ResultDispositionAvailable {
		t.Fatalf("failed with a summary must be consumable, got %q", record.Disposition)
	}
	if record.Version != 3 {
		t.Fatalf("version = %d", record.Version)
	}
	if _, ok := ExecutionRecordFromBatch(nil); ok {
		t.Fatal("nil batch must not yield a record")
	}
}

// TestExecutionStatusRoundTripsThroughObligationState keeps the two vocabularies
// from drifting: status -> obligation -> status is stable for every value.
func TestExecutionStatusRoundTripsThroughObligationState(t *testing.T) {
	for _, status := range []ExecutionStatus{
		ExecutionPending, ExecutionRunning, ExecutionSucceeded,
		ExecutionFailed, ExecutionCanceled, ExecutionTimedOut, ExecutionOrphaned,
	} {
		state := ObligationStateFromExecution(status)
		if back := ExecutionStatusFromObligationState(state); back != status {
			t.Fatalf("%q -> %q -> %q not stable", status, state, back)
		}
	}
	if got := ExecutionStatusFromObligationState(ObligationUnknown); got != "" {
		t.Fatalf("unknown obligation state -> %q, want empty", got)
	}
}

// Availability describes captured evidence, not whether the execution ended.
func TestDispositionRequiresResultEvidence(t *testing.T) {
	for _, status := range []ExecutionStatus{
		ExecutionSucceeded, ExecutionFailed, ExecutionCanceled, ExecutionTimedOut, ExecutionOrphaned,
	} {
		if got := DispositionForStatus(status, false); got != ResultDispositionUnavailable {
			t.Fatalf("terminal %q without evidence = %q, want unavailable", status, got)
		}
		if got := DispositionForStatus(status, true); got != ResultDispositionAvailable {
			t.Fatalf("terminal %q with evidence = %q, want available", status, got)
		}
	}
	for _, status := range []ExecutionStatus{ExecutionPending, ExecutionRunning} {
		if got := DispositionForStatus(status, false); got != ResultDispositionPending {
			t.Fatalf("non-terminal %q disposition = %q, want pending", status, got)
		}
	}
}
