package subagentbatch

import "testing"

// TestObligationStateFromRawStatusIsTheOnlyRawClassifier pins the shared raw
// status classifier used by non-batch resolvers (runtime session, team, job).
func TestObligationStateFromRawStatusIsTheOnlyRawClassifier(t *testing.T) {
	cases := []struct {
		status       string
		terminalSucc bool
		want         ObligationState
	}{
		{"running", false, ObligationRunning},
		{"waiting_approval", false, ObligationRunning},
		{"queued", false, ObligationRunning},
		{"completed", false, ObligationSucceeded},
		{"failed", false, ObligationFailed},
		{"failed_with_result", false, ObligationFailed},
		{"canceled", false, ObligationCanceled},
		{"timed_out", false, ObligationTimedOut},
		{"orphaned", false, ObligationOrphaned},
		{"closed", true, ObligationSucceeded},
		{"stopped", false, ObligationCanceled},
		{"", false, ObligationUnknown},
		{"mystery", false, ObligationUnknown},
	}
	for _, tc := range cases {
		got := ObligationStateFromRawStatus(tc.status, tc.terminalSucc)
		if got != tc.want {
			t.Fatalf("status %q (terminalSucc=%v) = %q, want %q", tc.status, tc.terminalSucc, got, tc.want)
		}
	}
}

func TestObligationStateFromExecutionCoversEveryState(t *testing.T) {
	pairs := map[ExecutionStatus]ObligationState{
		ExecutionPending:   ObligationPending,
		ExecutionRunning:   ObligationRunning,
		ExecutionSucceeded: ObligationSucceeded,
		ExecutionFailed:    ObligationFailed,
		ExecutionCanceled:  ObligationCanceled,
		ExecutionTimedOut:  ObligationTimedOut,
		ExecutionOrphaned:  ObligationOrphaned,
	}
	for in, want := range pairs {
		if got := ObligationStateFromExecution(in); got != want {
			t.Fatalf("%q -> %q, want %q", in, got, want)
		}
	}
	if got := ObligationStateFromExecution(""); got != ObligationUnknown {
		t.Fatalf("empty -> %q, want unknown", got)
	}
}
