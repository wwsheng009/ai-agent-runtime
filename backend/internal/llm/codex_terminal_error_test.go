package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

func TestResponsesTerminalErrorDetails(t *testing.T) {
	for _, tc := range []struct {
		name, frame, code, message, category string
		status                               int
	}{
		{"history", `{"type":"error","status":400,"error":{"type":"invalid_request_error","message":"pirten: 历史上下文引用无效"}}`, "invalid_request_error", "历史上下文引用无效", "UPSTREAM_HISTORY_REFERENCE_INVALID", 400},
		{"vault", `{"type":"error","status_code":400,"code":400,"error":{"code":"invalid_vault_reference","message":"reference rejected"}}`, "invalid_vault_reference", "reference rejected", "UPSTREAM_HISTORY_REFERENCE_INVALID", 400},
		{"generic", `{"type":"error","status":400,"code":"unsupported_parameter","message":"parameter xyz is unsupported"}`, "unsupported_parameter", "parameter xyz is unsupported", "UPSTREAM_INVALID_REQUEST", 400},
		{"message_only", `{"type":"error","status":400,"message":"unknown parameter"}`, "", "unknown parameter", "UPSTREAM_INVALID_REQUEST", 400},
		{"nested", `{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_vault_reference","message":"rejected by provider"}}}`, "invalid_vault_reference", "rejected by provider", "UPSTREAM_HISTORY_REFERENCE_INVALID", 0},
	} {
		for _, path := range responsesPaths {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
					return conn.WriteMessage(websocket.TextMessage, []byte(tc.frame)) == nil
				})
				runtime := responsesRuntime(t, server, path, fullResponsesConfig())
				err := sampleResponses(t.Context(), runtime, path, "turn")
				require.ErrorContains(t, err, tc.message)
				require.True(t, ReplayBlocked(err))
				require.Equal(t, [3]int{1, 1, 0}, server.Counts())
				require.Equal(t, tc.code, extractRetryErrorCode(err))
				if tc.status > 0 {
					status, ok := providerCallHTTPStatus(err)
					require.True(t, ok)
					require.Equal(t, tc.status, status)
				}
				d := DiagnoseFailure(fmt.Errorf("wrapped: %w", err))
				require.Equal(t, tc.category, d.ErrorCode)
				require.False(t, d.Retryable)
				if IsHistoryRejection(err) {
					require.Contains(t, d.NextAction, "/compact handoff")
				}
			})
		}
	}
}

func TestResponsesTerminalErrorPublicText(t *testing.T) {
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
		return conn.WriteJSON(map[string]any{
			"type": "error", "status": 400, "headers": map[string]string{"Authorization": "private-header"},
			"error": map[string]any{"code": "bad_input", "message": "invalid field\n\x1b[31m Bearer private-credential-123 pirten_ref:v1:private-reference " + strings.Repeat("长", 2048), "input": "private-input"},
		}) == nil
	})
	runtime := responsesRuntime(t, server, "direct-aggregate", fullResponsesConfig())
	var events []HTTPDebugEvent
	ctx := WithHTTPDebugReporter(t.Context(), func(e HTTPDebugEvent) {
		if e.Phase == "transport" {
			events = append(events, e)
		}
	})
	err := sampleResponses(ctx, runtime, "direct-aggregate", "turn")
	require.ErrorContains(t, err, "invalid field")
	for _, forbidden := range []string{"private-", "\x1b", "\n", "\ufffd"} {
		require.NotContains(t, err.Error(), forbidden)
	}
	require.Less(t, len([]rune(err.Error())), 1024)
	encoded, marshalErr := json.Marshal(events)
	require.NoError(t, marshalErr)
	require.NotContains(t, string(encoded), "invalid field")
	require.NotContains(t, string(encoded), "private-")
}
