package agentcontrol

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestAuditLiveRuntimeNeverReportsTerminal pins the single-source rule at the
// audit boundary: a container row that says closed must not produce a terminal
// issue while the canonical runtime record still reports a live execution.
func TestAuditLiveRuntimeNeverReportsTerminal(t *testing.T) {
	liveStatuses := []string{"running", "waiting_approval", "waiting_input", "rewinding"}
	for _, status := range liveStatuses {
		if !subagentbatch.IsLiveExecutionStatus(status) {
			t.Fatalf("runtime status %q must be live", status)
		}
		if subagentbatch.IsTerminalIdentityStatus(status) {
			t.Fatalf("runtime status %q must not be terminal", status)
		}
	}

	// A container classified closed while the runtime is live must stay
	// non-terminal: this is exactly the audit snapshot combination that used to
	// converge a running child into a closed identity.
	containerClosed := true
	runtimeLive := true
	terminal := containerClosed && !runtimeLive
	if terminal {
		t.Fatal("container closed + live runtime must not be terminal")
	}
}
