package commands

import (
	"context"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"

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

// Terminal outcomes remain execution evidence even after the identity closes.
// Replacing failed/timed_out with closed loses the result the parent must read.
func TestClosedIdentityPreservesRuntimeOutcomeInRegistryProjection(t *testing.T) {
	ctx := context.Background()
	for _, status := range []runtimechat.SessionStatus{"failed", "stopped", "timed_out", "idle"} {
		t.Run(string(status), func(t *testing.T) {
			sessions := runtimechat.NewInMemoryStorage()
			session := runtimechat.NewSession("outcome-test")
			require.NoError(t, sessions.Save(ctx, session))
			runtimeStore := runtimechat.NewInMemoryRuntimeStore(16)
			require.NoError(t, runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
				SessionID: session.ID, Status: status, UpdatedAt: time.Now().UTC(),
			}))
			registry := newLocalActorRegistry(&localChatRuntimeHost{SessionStore: sessions, RuntimeStore: runtimeStore})
			closedAt := time.Now().UTC()
			got, err := registry.localAgentStatusFromRecord(ctx, agentcontrol.AgentRecord{
				AgentID: "child", SessionID: session.ID, Status: agentcontrol.AgentStatusClosed, ClosedAt: &closedAt,
			})
			require.NoError(t, err)
			require.Equal(t, string(status), got.Status)
		})
	}
}

func TestAgentStatusTerminalExecutionIsNotIdentityFallback(t *testing.T) {
	for _, status := range []string{"failed", "stopped", "canceled", "timed_out", "succeeded", "idle", "orphaned", " FAILED "} {
		require.False(t, agentStatusNeedsIdentityFallback(toolbroker.AgentStatusResult{Status: status}),
			"observed runtime status %q must survive identity closure", status)
	}
}
