package subagentbatch

import "testing"

// TestBatchObligationViewTerminalAgreesWithExecutionMapping pins that the batch
// view's Terminal flag comes from the same execution mapping as its State, so a
// status can never be "succeeded" yet non-terminal (or the reverse).
func TestBatchObligationViewTerminalAgreesWithExecutionMapping(t *testing.T) {
	statuses := []BatchStatus{
		BatchQueued, BatchRunning, BatchParked, BatchPartiallyCompleted,
		BatchCompleted, BatchFailed, BatchCanceled, BatchTimedOut, BatchOrphaned,
		BatchStatus("unknown-status"),
	}
	for _, status := range statuses {
		execution := ExecutionStatusFromBatch(status)
		state := BatchStatusObligationState(status)
		terminal := ExecutionTerminal(execution)

		terminalState := state == ObligationSucceeded || state == ObligationFailed ||
			state == ObligationCanceled || state == ObligationTimedOut || state == ObligationOrphaned
		if terminalState != terminal {
			t.Fatalf("status %q: state=%q terminal=%v disagree", status, state, terminal)
		}
		view := ObligationView{ID: "b", Kind: ObligationKindBatch, State: state, Terminal: terminal}
		if err := ValidateObligationView(view); err != nil {
			t.Fatalf("status %q: %v", status, err)
		}
	}
}
