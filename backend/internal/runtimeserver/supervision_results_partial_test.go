package runtimeserver

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

// TestCompletionRecordCarriesMailboxPartialReport pins the mailbox-v2 partial
// mapping: a canceled terminal report with partial=true still carries its
// salvage summary, without borrowing AgentControl metadata fields.
func TestCompletionRecordCarriesMailboxPartialReport(t *testing.T) {
	message := agentmailbox.Message{
		MessageID:       "msg-child-killed",
		ParentSessionID: "parent-1",
		TaskID:          "task-killed",
		ChildID:         "child-killed",
		Kind:            agentmailbox.KindTerminal,
		Status:          agentmailbox.StatusCanceled,
		Summary:         "halfway deliverable before ESC",
		ResultBody:      "halfway deliverable before ESC",
		Partial:         true,
		ErrorClass:      "canceled",
		CreatedAt:       time.Now().UTC(),
	}

	record, ok := completionRecord(message)
	require.True(t, ok)
	require.NotNil(t, record.PartialProduct)
	require.Equal(t, "halfway deliverable before ESC", record.PartialProduct.Summary)
	require.Equal(t, "mailbox", record.PartialProduct.Source)

	plain, ok := completionRecord(agentmailbox.Message{
		MessageID:       "msg-child-ok",
		ParentSessionID: "parent-1",
		TaskID:          "task-ok",
		ChildID:         "child-ok",
		Kind:            agentmailbox.KindTerminal,
		Status:          agentmailbox.StatusCompleted,
		Summary:         "done",
		CreatedAt:       time.Now().UTC(),
	})
	require.True(t, ok)
	require.Nil(t, plain.PartialProduct)
}
