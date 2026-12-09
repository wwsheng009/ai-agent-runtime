package supervision

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestRunStatusAgreesWithExecutionVocabulary pins that the supervision run-status
// enumeration and the shared execution vocabulary agree on which statuses are
// live and which are terminal. If either side gains a status the other treats
// differently, a child could read running in one plane and terminal in another.
func TestRunStatusAgreesWithExecutionVocabulary(t *testing.T) {
	liveRunStatuses := []string{
		RunStatusQueued, RunStatusRunning,
		RunStatusWaitingApproval, RunStatusWaitingInput,
	}
	for _, status := range liveRunStatuses {
		if RunStatusTerminal(status) {
			t.Fatalf("run status %q must not be terminal", status)
		}
		if execution := subagentbatch.ExecutionStatusFromRuntimeStatus(status); subagentbatch.ExecutionTerminal(execution) {
			t.Fatalf("run status %q maps to terminal execution %q", status, execution)
		}
	}

	terminalRunStatuses := JoinTerminalStatuses()
	for _, status := range terminalRunStatuses {
		if !RunStatusTerminal(status) {
			t.Fatalf("run status %q must be terminal", status)
		}
		// Every terminal run status must map to a terminal execution status OR be
		// one of the supervision-only terminal spellings that has no execution
		// equivalent (superseded/rejected/abandoned/completed_with_failures).
		execution := subagentbatch.ExecutionStatusFromRuntimeStatus(status)
		if execution == "" {
			switch status {
			case RunStatusSuperseded, RunStatusRejected, RunStatusAbandoned, RunStatusCompletedWithFailures:
				continue
			}
			t.Fatalf("terminal run status %q has no execution mapping and is not an allowed supervision-only spelling", status)
		}
		if !subagentbatch.ExecutionTerminal(execution) {
			t.Fatalf("terminal run status %q maps to non-terminal execution %q", status, execution)
		}
	}
}
