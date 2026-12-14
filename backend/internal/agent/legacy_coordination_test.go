package agent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSanitizeLegacyCoordinationHistoryDropsLedgerButKeepsMailbox(t *testing.T) {
	history := []types.Message{
		{Role: "system", Content: "current mailbox v2 system prompt"},
		{Role: "user", Content: "Compacted context: 18 historical notifications were acknowledged.\n\nF1 offline acceptance remains valid."},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "subagent_status"}}},
		{Role: "tool", ToolCallID: "call-1", Content: `{"critical_unresolved":498,"notification_id":"n-1","rows":[]}`},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-2", Name: "subagent_ack_lifecycle"}}},
		{Role: "tool", ToolCallID: "call-2", Content: `{"cache_safe_summary":"notification n-1 acknowledged"}`},
		{Role: "system", Content: "[Child lifecycle preflight]\ncritical_unresolved: 1"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-3", Name: "subagent_wait"}}},
		{Role: "tool", ToolCallID: "call-3", Content: `{"mailbox":{"messages":[{"task_id":"task-1","status":"completed"}]}}`},
		{Role: "tool", Content: `artifact art_1 | tool=subagent_status | total_bytes=10\n{"critical_unresolved":1,"notification_id":"n-2"}`},
		{Role: "user", Content: "continue with the current task"},
	}

	sanitized := sanitizeLegacyCoordinationHistory(history)
	joined := renderMessages(sanitized)

	require.NotContains(t, joined, "subagent_status")
	require.NotContains(t, joined, "subagent_ack_lifecycle")
	require.NotContains(t, joined, "notification_id")
	require.NotContains(t, joined, "critical_unresolved")
	require.NotContains(t, joined, "art_1")
	require.NotContains(t, joined, "Child lifecycle preflight")
	require.Contains(t, joined, "F1 offline acceptance remains valid")
	require.Contains(t, joined, "subagent_wait")
	require.Contains(t, joined, "task-1")
	require.Contains(t, strings.ToLower(joined), "retired protocol")
	require.Equal(t, "system", sanitized[0].Role)
	require.True(t, strings.Contains(sanitized[1].Content, "retired protocol"))
}

func TestSanitizeLegacyCoordinationHistoryLeavesCleanPromptUntouched(t *testing.T) {
	history := []types.Message{
		{Role: "system", Content: "current prompt"},
		{Role: "user", Content: "mailbox task"},
	}
	sanitized := sanitizeLegacyCoordinationHistory(history)
	require.Equal(t, history, sanitized)
}

func TestSanitizeLegacyCoordinationHistoryKeepsCurrentSubagentTools(t *testing.T) {
	history := []types.Message{
		{Role: "system", Content: "current mailbox v2 system prompt"},
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "list-1", Name: "subagent_list"},
			{ID: "events-1", Name: "subagent_events"},
			{ID: "inspect-1", Name: "subagent_inspect_task"},
		}},
		{Role: "tool", ToolCallID: "list-1", Content: `{"count":1}`},
		{Role: "tool", ToolCallID: "events-1", Content: `{"count":1}`},
		{Role: "tool", ToolCallID: "inspect-1", Content: `{"status":"found"}`},
		{Role: "assistant", Content: "Use subagent_events only for diagnostics and subagent_wait for results."},
	}
	sanitized := sanitizeLegacyCoordinationHistory(history)
	joined := renderMessages(sanitized)
	require.Contains(t, joined, "subagent_list")
	require.Contains(t, joined, "subagent_events")
	require.Contains(t, joined, "subagent_inspect_task")
	require.Contains(t, joined, `{"status":"found"}`)
	require.NotContains(t, joined, "retired protocol")
}

func TestSanitizeLegacyCoordinationHistoryKeepsUserDiscussionOfHistoricalNotifications(t *testing.T) {
	history := []types.Message{
		{Role: "system", Content: "current prompt"},
		{Role: "user", Content: "为什么历史作业总是返回积压的通知？剩余的是历史通知积压，不是正在运行的任务。"},
		{Role: "user", Content: "notification_id 这个字段为什么会出现在历史里？critical_unresolved 是什么意思？"},
	}
	sanitized := sanitizeLegacyCoordinationHistory(history)
	require.Equal(t, history, sanitized,
		"a normal user prompt that discusses historical notifications must not be removed")
}

func renderMessages(messages []types.Message) string {
	var b strings.Builder
	for _, message := range messages {
		b.WriteString(message.Role)
		b.WriteString(":")
		b.WriteString(message.Content)
		for _, call := range message.ToolCalls {
			b.WriteString(" call=")
			b.WriteString(call.Name)
		}
		b.WriteString("\n")
	}
	return b.String()
}
