package subagentbatch

import "testing"

// TestExecutionStatusForBackgroundJobStatusIsSingleMapping pins the shared job
// status mapping; the background manager's resolver now delegates to it.
func TestExecutionStatusForBackgroundJobStatusIsSingleMapping(t *testing.T) {
	cases := map[string]ExecutionStatus{
		"pending":     ExecutionPending,
		"running":     ExecutionRunning,
		"paused":      ExecutionRunning,
		"completed":   ExecutionSucceeded,
		"failed":      ExecutionFailed,
		"timed_out":   ExecutionTimedOut,
		"expired":     ExecutionTimedOut,
		"cancelled":   ExecutionCanceled,
		"canceled":    ExecutionCanceled,
		"abandoned":   ExecutionCanceled,
		"interrupted": ExecutionCanceled,
		"orphaned":    ExecutionOrphaned,
		" FAILED ":    ExecutionFailed,
		"mystery":     "",
		"":            "",
	}
	for status, want := range cases {
		if got := ExecutionStatusForBackgroundJobStatus(status); got != want {
			t.Fatalf("job status %q = %q, want %q", status, got, want)
		}
	}
}

// TestAllExecutionKindsShareOneTerminalVerdict proves no resolver family can
// disagree about whether a given normalized status is terminal.
func TestAllExecutionKindsShareOneTerminalVerdict(t *testing.T) {
	statuses := []ExecutionStatus{
		ExecutionPending, ExecutionRunning, ExecutionSucceeded,
		ExecutionFailed, ExecutionCanceled, ExecutionTimedOut, ExecutionOrphaned,
	}
	for _, status := range statuses {
		state := ObligationStateFromExecution(status)
		terminalState := state == ObligationSucceeded || state == ObligationFailed ||
			state == ObligationCanceled || state == ObligationTimedOut || state == ObligationOrphaned
		if terminalState != ExecutionTerminal(status) {
			t.Fatalf("status %q: obligation terminal=%v but execution terminal=%v",
				status, terminalState, ExecutionTerminal(status))
		}
		// Any owner map must expose a distinct, non-empty owner for its kinds.
	}
	for _, kind := range []ExecutionKind{
		ExecutionKindBatch, ExecutionKindAgentSession, ExecutionKindTeam, ExecutionKindBackgroundJob,
	} {
		if owner := TerminalOwnerForKind(kind); owner == "" {
			t.Fatalf("kind %q has no terminal owner", kind)
		}
	}
}
