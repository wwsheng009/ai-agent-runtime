package runtimeapi

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestBatchTerminalDispositionFollowsExecutionVocabulary pins that the API batch
// projector can derive its supervision disposition from the shared execution
// vocabulary, so a failed/timed-out/orphaned batch cannot be projected as clean
// success. The switch cases in the projector are keyed on exactly these values.
func TestBatchTerminalDispositionFollowsExecutionVocabulary(t *testing.T) {
	cases := []struct {
		status   subagentbatch.BatchStatus
		want     subagentbatch.ExecutionStatus
		terminal bool
	}{
		{subagentbatch.BatchCompleted, subagentbatch.ExecutionSucceeded, true},
		{subagentbatch.BatchFailed, subagentbatch.ExecutionFailed, true},
		{subagentbatch.BatchCanceled, subagentbatch.ExecutionCanceled, true},
		{subagentbatch.BatchTimedOut, subagentbatch.ExecutionTimedOut, true},
		{subagentbatch.BatchOrphaned, subagentbatch.ExecutionOrphaned, true},
		{subagentbatch.BatchRunning, subagentbatch.ExecutionRunning, false},
		{subagentbatch.BatchQueued, subagentbatch.ExecutionPending, false},
		{subagentbatch.BatchParked, subagentbatch.ExecutionRunning, false},
	}
	for _, tc := range cases {
		execution := subagentbatch.ExecutionStatusFromBatch(tc.status)
		if execution != tc.want {
			t.Fatalf("batch %q -> %q, want %q", tc.status, execution, tc.want)
		}
		if got := subagentbatch.ExecutionTerminal(execution); got != tc.terminal {
			t.Fatalf("batch %q terminal=%v, want %v", tc.status, got, tc.terminal)
		}
	}
}
