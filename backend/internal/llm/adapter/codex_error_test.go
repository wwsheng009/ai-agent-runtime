package adapter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseCodexEventErrorKeepsProviderDetails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		event   map[string]interface{}
		code    string
		message string
		status  int
	}{
		{
			name: "top level status and nested type",
			event: map[string]interface{}{
				"status": 400,
				"error":  map[string]interface{}{"type": "invalid_request_error", "message": "pirten: 历史上下文引用无效"},
			},
			code:    "invalid_request_error",
			message: "pirten: 历史上下文引用无效",
			status:  400,
		},
		{
			name: "numeric code does not replace provider code",
			event: map[string]interface{}{
				"status_code": 400,
				"code":        400,
				"error":       map[string]interface{}{"code": "invalid_vault_reference", "message": "reference rejected"},
			},
			code:    "invalid_vault_reference",
			message: "reference rejected",
			status:  400,
		},
		{
			name: "nested response failed",
			event: map[string]interface{}{
				"type": "response.failed",
				"response": map[string]interface{}{
					"status": "failed",
					"error":  map[string]interface{}{"code": "invalid_vault_reference", "message": "rejected by provider"},
				},
			},
			code:    "invalid_vault_reference",
			message: "rejected by provider",
			status:  0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseCodexEventError(tc.event)
			require.Equal(t, tc.code, got.Code)
			require.Equal(t, tc.message, got.Message)
			require.Equal(t, tc.status, got.StatusCode)
		})
	}
}

func TestSanitizeCodexErrorTextIsSingleLineBoundedAndRedacted(t *testing.T) {
	raw := "invalid field\n\x1b[31m Bearer secret-token pirten_ref:v1:private-reference " + strings.Repeat("长", 2048)
	got := SanitizeCodexErrorText(raw)

	require.Contains(t, got, "invalid field")
	for _, forbidden := range []string{"private-", "\x1b", "\n", "\ufffd"} {
		require.NotContains(t, got, forbidden)
	}
	require.LessOrEqual(t, len([]rune(got)), maxCodexPublicErrorRunes)
}

func TestCodexResponseErrorExposesStructuredFailure(t *testing.T) {
	err := &codexResponseError{
		kind:    "codex response failed",
		code:    "invalid_request_error",
		message: "pirten: 历史上下文引用无效",
		status:  400,
	}

	require.Contains(t, err.Error(), "历史上下文引用无效")
	require.Equal(t, "invalid_request_error", err.RetryErrorCode())
	require.Equal(t, 400, err.HTTPStatusCode())
}
