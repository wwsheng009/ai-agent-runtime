package subagentbatch

import "testing"

// TestExecutionStatusFromRuntimeStatusIsSingleMapping pins the runtime status
// mapping so a host projection and the audit cannot classify differently.
func TestExecutionStatusFromRuntimeStatusIsSingleMapping(t *testing.T) {
	cases := map[string]ExecutionStatus{
		"idle":             ExecutionPending,
		"running":          ExecutionRunning,
		"waiting_approval": ExecutionRunning,
		"waiting_input":    ExecutionRunning,
		"rewinding":        ExecutionRunning,
		"stopped":          ExecutionCanceled,
		"closed":           ExecutionCanceled,
		"interrupted":      ExecutionCanceled,
		"failed":           ExecutionFailed,
		"completed":        ExecutionSucceeded,
		"timed_out":        ExecutionTimedOut,
		"orphaned":         ExecutionOrphaned,
		" RUNNING ":        ExecutionRunning,
		"mystery":          "",
		"":                 "",
	}
	for status, want := range cases {
		if got := ExecutionStatusFromRuntimeStatus(status); got != want {
			t.Fatalf("runtime status %q = %q, want %q", status, got, want)
		}
	}
	// The live/terminal classifiers must agree with this mapping.
	for _, status := range []string{"running", "waiting_approval", "waiting_input", "rewinding"} {
		if !IsLiveExecutionStatus(status) {
			t.Fatalf("%q must be live", status)
		}
		if ExecutionTerminal(ExecutionStatusFromRuntimeStatus(status)) {
			t.Fatalf("%q must not map to a terminal execution status", status)
		}
	}
	for _, status := range []string{"stopped", "closed", "failed", "timed_out", "orphaned"} {
		if IsLiveExecutionStatus(status) {
			t.Fatalf("%q must not be live", status)
		}
		if !ExecutionTerminal(ExecutionStatusFromRuntimeStatus(status)) {
			t.Fatalf("%q must map to a terminal execution status", status)
		}
	}
}
