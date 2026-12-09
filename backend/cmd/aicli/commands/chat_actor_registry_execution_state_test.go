package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestAgentStatusIdentityDoesNotOverrideCanonicalRuntimeState(t *testing.T) {
	require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "running"}))
	require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "idle"}))
	require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "failed"}))
	require.True(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: ""}))
	require.True(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "missing"}))
	require.True(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: "unknown"}))
}
