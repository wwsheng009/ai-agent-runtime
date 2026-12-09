package subagentbatch

import "testing"

// TestExecutionStatusForTeamStatusIsSingleMapping pins the shared team status
// mapping used by both hosts' team obligation resolvers.
func TestExecutionStatusForTeamStatusIsSingleMapping(t *testing.T) {
	cases := map[string]ExecutionStatus{
		"active":              ExecutionRunning,
		"paused":              ExecutionRunning,
		" ACTIVE ":            ExecutionRunning,
		"done":                ExecutionSucceeded,
		"partially_completed": ExecutionSucceeded,
		"failed":              ExecutionFailed,
		"canceled":            ExecutionCanceled,
		"cancelled":           ExecutionCanceled,
		"mystery":             "",
		"":                    "",
	}
	for status, want := range cases {
		if got := ExecutionStatusForTeamStatus(status); got != want {
			t.Fatalf("team status %q = %q, want %q", status, got, want)
		}
	}
}

// TestTeamStatusMapsToObligationStateEndToEnd checks the full chain a resolver
// uses, so a done team always projects as a terminal succeeded obligation.
func TestTeamStatusMapsToObligationStateEndToEnd(t *testing.T) {
	pairs := map[string]ObligationState{
		"active":   ObligationRunning,
		"paused":   ObligationRunning,
		"done":     ObligationSucceeded,
		"failed":   ObligationFailed,
		"canceled": ObligationCanceled,
	}
	for status, want := range pairs {
		execution := ExecutionStatusForTeamStatus(status)
		got := ObligationStateFromExecution(execution)
		if got != want {
			t.Fatalf("team status %q -> %q, want %q", status, got, want)
		}
		terminalState := got == ObligationSucceeded || got == ObligationFailed ||
			got == ObligationCanceled || got == ObligationTimedOut || got == ObligationOrphaned
		if terminalState != ExecutionTerminal(execution) {
			t.Fatalf("team status %q: state %q vs terminal %v disagree", status, got, ExecutionTerminal(execution))
		}
	}
}
