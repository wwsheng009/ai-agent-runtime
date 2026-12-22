package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// TestAPIAgentApprovalSubscriptionProjectsAndResolves verifies the P0-2 host
// bridge end to end: a child approval edge published by the runtime reaches
// the durable parent mailbox through the existing per-child subscription, and
// the matching resolution edge records that the child is running again.
func TestAPIAgentApprovalSubscriptionProjectsAndResolves(t *testing.T) {
	ctx := context.Background()
	handler, _, _ := newAPIWakeTestHandler(t, "api-approval-bridge")
	mailbox := agentmailbox.NewMemoryStore()
	handler.SetAgentMailboxStore(mailbox)
	bus := handler.getRuntimeEventBus()
	require.NotNil(t, bus)

	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler.SetSessionManager(sessionManager)

	parent, err := sessionManager.Create(ctx, "user-approval")
	require.NoError(t, err)
	child := chat.NewSession(parent.UserID)
	child.ID = "child-approval-1"
	require.NoError(t, sessionManager.GetStorage().Save(ctx, child))

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	controller.subscribeAgentCompletion(parent.ID, child)

	bus.Publish(runtimeevents.Event{
		Type:      chat.EventApprovalRequested,
		SessionID: child.ID,
		Payload: map[string]interface{}{
			"request_id": "req-bridge-1",
			"tool_name":  "write_file",
		},
		Timestamp: time.Now().UTC(),
	})

	messages, err := mailbox.ReadAfter(ctx, parent.ID, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, agentmailbox.KindAttention, messages[0].Kind)
	require.Equal(t, agentmailbox.StatusNeedsAttention, messages[0].Status)
	require.Equal(t, child.ID, messages[0].TaskID)
	require.Equal(t, "approval_required", messages[0].ErrorClass)
	require.Equal(t, "attention:req-bridge-1", messages[0].ResultRef)
	require.Contains(t, messages[0].Summary, "write_file")

	bus.Publish(runtimeevents.Event{
		Type:      chat.EventApprovalResolved,
		SessionID: child.ID,
		Payload: map[string]interface{}{
			"request_id": "req-bridge-1",
			"allowed":    true,
		},
		Timestamp: time.Now().UTC(),
	})

	resolution, err := mailbox.ReadAfter(ctx, parent.ID, agentmailbox.ConsumerParent, messages[0].Seq, 10)
	require.NoError(t, err)
	require.Len(t, resolution, 1)
	require.Equal(t, agentmailbox.KindProgress, resolution[0].Kind)
	require.Equal(t, agentmailbox.StatusRunning, resolution[0].Status)
	require.Equal(t, child.ID, resolution[0].TaskID)
	require.Contains(t, resolution[0].Summary, "resolved")
}

// TestAPIAgentQuestionSubscriptionProjectsDigestOnly verifies that a child
// question reaches the digest without spending the critical wake budget.
