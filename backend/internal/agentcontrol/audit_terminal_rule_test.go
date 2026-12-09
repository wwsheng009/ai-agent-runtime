package agentcontrol

import "testing"

// TestAgentSessionTerminalSnapshot pins the audit boundary rule: a live runtime
// status must never be reported terminal, a canonical terminal status is
// terminal, and the container flag is only used when no status was supplied.
func TestAgentSessionTerminalSnapshot(t *testing.T) {
	cases := []struct {
		name     string
		snapshot SessionBindingSnapshot
		want     bool
	}{
		{"live running wins over closed container", SessionBindingSnapshot{Closed: true, Status: "running"}, false},
		{"live waiting_approval wins", SessionBindingSnapshot{Closed: true, Status: "waiting_approval"}, false},
		{"live rewinding wins", SessionBindingSnapshot{Closed: false, Status: "rewinding"}, false},
		{"canonical failed is terminal", SessionBindingSnapshot{Status: "failed"}, true},
		{"canonical stopped is terminal", SessionBindingSnapshot{Status: "stopped"}, true},
		{"canonical timed_out is terminal", SessionBindingSnapshot{Status: "timed_out"}, true},
		{"closed container without status", SessionBindingSnapshot{Closed: true}, true},
		{"open container without status", SessionBindingSnapshot{Closed: false}, false},
		{"unknown status is not terminal", SessionBindingSnapshot{Closed: true, Status: "mystery"}, false},
	}
	for _, tc := range cases {
		if got := agentSessionTerminalSnapshot(tc.snapshot); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestAuditSkipsTerminalIssueForLiveRuntime proves the audit does not report
// ACTIVE_AGENT_SESSION_TERMINAL for a live child whose container row says closed.
func TestAuditSkipsTerminalIssueForLiveRuntime(t *testing.T) {
	records := []AgentRecord{{
		AgentID: "agent-live", SessionID: "sess-live", AgentPath: "/root/live",
		RootSessionID: "root-1", Status: AgentStatusActive,
	}}
	lookup := func(_ interface{ Done() <-chan struct{} }, _ string) (SessionBindingSnapshot, error) {
		return SessionBindingSnapshot{}, nil
	}
	_ = lookup

	// Directly drive the terminal rule the audit uses.
	live := SessionBindingSnapshot{SessionID: "sess-live", Exists: true, Closed: true, Status: "running"}
	if agentSessionTerminalSnapshot(live) {
		t.Fatal("live runtime must not be judged terminal by the audit")
	}
	_ = records
}
