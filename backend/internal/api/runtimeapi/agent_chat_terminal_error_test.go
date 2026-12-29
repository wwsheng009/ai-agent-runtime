package runtimeapi

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func TestBuildErrorPayloadIncludesCodexTerminalFailureDiagnostic(t *testing.T) {
	rec := httptest.NewRecorder()
	err := &llm.AttemptOutcome{
		Stage:     "terminal",
		Code:      "upstream_error",
		ErrorCode: "invalid_request_error",
		Message:   "pirten: 历史上下文引用无效",
		Status:    400,
		Safety:    llm.ReplayTerminal,
	}

	payload := buildErrorPayload(rec, err)

	require.Contains(t, payload["message"], "历史上下文引用无效")
	require.Contains(t, payload["message"], "status 400")
	require.Equal(t, "UPSTREAM_HISTORY_REFERENCE_INVALID", payload["error_code"])
	require.Equal(t, false, payload["retryable"])
	require.Contains(t, payload["next_action"], "/compact handoff")
	require.Contains(t, payload["suggested_action"], "/compact handoff")
}

func TestBuildErrorPayloadLeavesUnrelatedErrorsUnchanged(t *testing.T) {
	rec := httptest.NewRecorder()
	payload := buildErrorPayload(rec, errors.New("plain failure"))

	require.Equal(t, "plain failure", payload["message"])
	require.NotContains(t, payload, "error_code")
	require.NotContains(t, payload, "next_action")
}
