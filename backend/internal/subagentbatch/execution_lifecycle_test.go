package subagentbatch

import "testing"

func TestExecutionStatusFromBatchUsesUnifiedVocabulary(t *testing.T) {
	cases := map[BatchStatus]ExecutionStatus{
		BatchQueued: ExecutionPending, BatchRunning: ExecutionRunning,
		BatchParked: ExecutionRunning, BatchPartiallyCompleted: ExecutionRunning,
		BatchCompleted: ExecutionSucceeded, BatchFailed: ExecutionFailed,
		BatchCanceled: ExecutionCanceled, BatchTimedOut: ExecutionTimedOut,
		BatchOrphaned: ExecutionOrphaned,
	}
	for input, want := range cases {
		if got := ExecutionStatusFromBatch(input); got != want {
			t.Fatalf("status %q = %q, want %q", input, got, want)
		}
	}
}

func TestBatchExecutionIDAliasesBatchID(t *testing.T) {
	batch := &SubagentBatch{BatchID: "batch-1"}
	if got := batch.ExecutionID(); got != "batch-1" || ExecutionIDFromBatch(batch) != "batch-1" {
		t.Fatalf("execution id did not alias batch id: %q/%q", got, ExecutionIDFromBatch(batch))
	}
}
