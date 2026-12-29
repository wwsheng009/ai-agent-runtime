package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

func TestRenderLLMRequestFinishedShowsCodexFailureDetailAndAction(t *testing.T) {
	event := runtimeevents.Event{Payload: map[string]interface{}{
		"success":    false,
		"error":      "codex websocket terminal: upstream_error (terminal, status 400, close 0): invalid_request_error: pirten: 历史上下文引用无效",
		"error_code": "UPSTREAM_HISTORY_REFERENCE_INVALID",
		"retryable":  false,
		"next_action": "The provider rejected a history reference. Use /compact handoff for a local text summary " +
			"and start a new session; do not replay the same history.",
	}}

	rendered := renderLLMRequestFinishedTimelineEvent(event)

	require.NotNil(t, rendered.Timeline)
	require.Contains(t, rendered.Timeline.Title, "UPSTREAM_HISTORY_REFERENCE_INVALID")
	require.Contains(t, rendered.Timeline.Title, "历史上下文引用无效")
	require.NotEmpty(t, rendered.Timeline.Details)
	require.Contains(t, rendered.Timeline.Details[0], "/compact handoff")
}
