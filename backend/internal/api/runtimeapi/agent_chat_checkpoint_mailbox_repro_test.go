package runtimeapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestAgentChatCommitDurableTranscriptMailboxDuplicateUserShape(t *testing.T) {
	h := newAgentChatCheckpointHarness(t)
	execSession, contextMessages := h.seedTurn(t)
	first := *types.NewUserMessage("审查mailbox v2架构重构的状态")
	execSession.AddMessage(first)
	mailbox := agent.NewSystemReminderMessage(agent.SystemReminder{Kind: "child_mailbox", Body: "child completed", Durable: true})
	require.NotNil(t, mailbox)
	execSession.AddMessage(*mailbox)
	second := *types.NewUserMessage(first.Content)
	execSession.AddMessage(second)

	checkpointer := newAgentChatHistoryCheckpointer(h.handler, nil, h.session, execSession, contextMessages, "turn-mailbox")
	err := checkpointer.CommitDurableTranscript(context.Background(), execSession.GetMessages())
	require.NoError(t, err)
	stored := h.storedMessages(t)
	require.Len(t, stored, 5)
	require.Equal(t, first.Content, stored[2].Content)
	require.Equal(t, mailbox.Content, stored[3].Content)
	require.Equal(t, second.Content, stored[4].Content)
}

func TestAgentChatCommitDurableTranscriptMailboxAfterInitialCheckpoint(t *testing.T) {
	h := newAgentChatCheckpointHarness(t)
	execSession, contextMessages := h.seedTurn(t)
	first := *types.NewUserMessage("审查mailbox v2架构重构的状态")
	execSession.AddMessage(first)
	checkpointer := newAgentChatHistoryCheckpointer(h.handler, nil, h.session, execSession, contextMessages, "turn-mailbox")
	checkpointer.OnCheckpoint(context.Background(), nil)

	mailbox := agent.NewSystemReminderMessage(agent.SystemReminder{Kind: "child_mailbox", Body: "child completed", Durable: true})
	require.NotNil(t, mailbox)
	execSession.AddMessage(*mailbox)
	second := *types.NewUserMessage(first.Content)
	execSession.AddMessage(second)
	all := execSession.GetMessages()
	durable := make([]types.Message, 0, len(all))
	for _, message := range all {
		if message.Role != "system" {
			durable = append(durable, message)
		}
	}
	err := checkpointer.CommitDurableTranscript(context.Background(), durable)
	require.NoError(t, err)
}
