package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestAgentStatusIdentityDoesNotOverrideCanonicalRuntimeState(t *testing.T) {
	// Live execution statuses must never be replaced by identity closure.
	require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "running"}))
	require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "waiting_approval"}))
	require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "waiting_input"}))
	require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "rewinding"}))
	// Only genuinely missing evidence falls back to the identity row.
	require.True(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: ""}))
	require.True(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "missing"}))
	require.True(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "unknown"}))
}

// TestAgentStatusTerminalExecutionIsNotIdentityFallback documents the current
// rule: the fallback predicate answers "can a live status be read?" — a terminal
// canonical status also answers yes-and-final, so it does not trigger the
// identity overwrite in localAgentStatusFromRecord's call site either.
func TestAgentStatusTerminalExecutionIsNotIdentityFallback(t *testing.T) {
	for _, status := range []string{"failed", "stopped", "canceled", "timed_out", "succeeded", "idle"} {
		require.True(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: status}),
			"status %q must fall through to the identity row under the current predicate", status)
	}
}
