package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// TestLocalAgentApprovalBridgeUsesMailboxOnly verifies the CLI host projects a
// child approval and its resolution exclusively through mailbox v2. No
// supervision notification store participates.
func TestLocalAgentApprovalBridgeUsesMailboxOnly(t *testing.T) {
	ctx := context.Background()
	host := &localChatRuntimeHost{
		SessionStore: runtimechat.NewInMemoryStorage(),
		AgentMailbox: agentmailbox.NewMemoryStore(),
	}
	registry := &localActorRegistry{Host: host}

	child := runtimechat.NewSession("user-cli-approval")
	child.ID = "child-cli-approval-1"
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, "parent-cli-1")
	require.NoError(t, host.SessionStore.Save(ctx, child))

	const childPath = "/root/child-cli-approval-1"
	registry.projectLocalAgentApproval(ctx, "parent-cli-1", child.ID, childPath, runtimechat.EventApprovalRequested, map[string]interface{}{
		"request_id": "req-cli-1",
		"tool_name":  "write_file",
	})

	messages, err := host.AgentMailbox.ReadAfter(ctx, "parent-cli-1", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, agentmailbox.KindAttention, messages[0].Kind)
	require.Equal(t, agentmailbox.StatusNeedsAttention, messages[0].Status)
	require.Equal(t, child.ID, messages[0].TaskID)
	require.Equal(t, "req-cli-1", strings.TrimPrefix(messages[0].ResultRef, "attention:"))

	registry.resolveLocalAgentApproval(ctx, "parent-cli-1", child.ID, childPath, runtimechat.EventApprovalResolved, map[string]interface{}{
		"request_id": "req-cli-1",
		"allowed":    true,
	})

	resolution, err := host.AgentMailbox.ReadAfter(ctx, "parent-cli-1", agentmailbox.ConsumerParent, messages[0].Seq, 10)
	require.NoError(t, err)
	require.Len(t, resolution, 1)
	require.Equal(t, agentmailbox.KindProgress, resolution[0].Kind)
	require.Equal(t, agentmailbox.StatusRunning, resolution[0].Status)
	require.Equal(t, child.ID, resolution[0].TaskID)
	require.Contains(t, resolution[0].Summary, "resolved")
}
