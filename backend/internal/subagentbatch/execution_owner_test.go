package subagentbatch

import "testing"

func TestTerminalOwnerForKindIsSingleMapping(t *testing.T) {
	cases := map[ExecutionKind]TerminalOwner{
		ExecutionKindBatch:         TerminalOwnerBatch,
		ExecutionKindAgentSession:  TerminalOwnerAgentSession,
		ExecutionKindTeam:          TerminalOwnerTeam,
		ExecutionKindBackgroundJob: TerminalOwnerBackgroundJob,
	}
	for kind, want := range cases {
		if got := TerminalOwnerForKind(kind); got != want {
			t.Fatalf("kind %q owner = %q, want %q", kind, got, want)
		}
	}
}

func TestLiveAndTerminalStatusClassification(t *testing.T) {
	for _, status := range []string{"running", "rewinding", "waiting_approval", "waiting_input", " ACTIVE ", "queued"} {
		if !IsLiveExecutionStatus(status) {
			t.Fatalf("%q should be live", status)
		}
		if IsTerminalIdentityStatus(status) {
			t.Fatalf("%q must not be terminal", status)
		}
	}
	for _, status := range []string{"closed", "stopped", "done", "terminated", "failed", "timed_out", "orphaned", " stale "} {
		if !IsTerminalIdentityStatus(status) {
			t.Fatalf("%q should be terminal", status)
		}
		if IsLiveExecutionStatus(status) {
			t.Fatalf("%q must not be live", status)
		}
	}
	for _, status := range []string{"", "unknown", "whatever"} {
		if IsLiveExecutionStatus(status) || IsTerminalIdentityStatus(status) {
			t.Fatalf("%q must be neither live nor terminal", status)
		}
	}
}
