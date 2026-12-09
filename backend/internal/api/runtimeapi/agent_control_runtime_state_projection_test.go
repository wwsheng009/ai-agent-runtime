package runtimeapi

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestAgentRuntimeStatusIdentityFallbackDoesNotOverrideLiveState(t *testing.T) {
	for _, status := range []string{"running", "idle", "failed", "waiting_approval"} {
		if agentRuntimeStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: status}) {
			t.Fatalf("runtime status %q incorrectly requires identity fallback", status)
		}
	}
	for _, status := range []string{"", "missing", "unknown"} {
		if !agentRuntimeStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: status}) {
			t.Fatalf("status %q should require identity fallback", status)
		}
	}
}
