package adapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCodexToolOutputIsolatesLogReferences(t *testing.T) {
	const prefix = "pirten_ref:v1:"
	own := prefix + strings.Repeat("a", 50)
	foreign := prefix + strings.Repeat("B-_9", 12) + "ab"
	logLine := `{"encrypted_content":"` + foreign + `","n":1}`
	redacted := `{"encrypted_content":"[REDACTED]","n":1}`
	for _, kind := range []string{"function_call", "custom_tool_call"} {
		t.Run(kind, func(t *testing.T) {
			items := []map[string]any{
				{"type": "reasoning", "id": "rs_current", "encrypted_content": own},
				{"type": kind, "name": "read_logs", "call_id": "call_logs", "arguments": "{}", "input": "logs"},
			}
			messages := []map[string]any{
				{"role": "user", "content": "inspect logs"},
				{"role": "assistant", codexResponseOutputItemsKey: items},
				{"role": "tool", "tool_call_id": "call_logs", "content": logLine + "\n" + logLine},
			}
			before, err := json.Marshal(messages)
			require.NoError(t, err)
			body := (&CodexAdapter{}).BuildRequest(RequestConfig{Model: "gpt-test", Messages: messages})
			input := body["input"].([]map[string]any)
			require.Len(t, input, 4)
			require.Equal(t, own, input[1]["encrypted_content"])
			require.Equal(t, "rs_current", input[1]["id"])
			require.Equal(t, kind+"_output", input[3]["type"])
			require.Equal(t, "call_logs", input[3]["call_id"])
			require.Equal(t, redacted+"\n"+redacted, input[3]["output"])
			after, err := json.Marshal(messages)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func TestCodexToolOutputReferenceReplay(t *testing.T) {
	ref := "pirten_ref:v1:" + strings.Repeat("x", 50)
	original := map[string]any{"type": "function_call_output", "id": "fco_logs", "call_id": "call_logs", "output": ref}
	adapter := &CodexAdapter{}
	items := adapter.convertMessagesToCodexInputWithOptions([]map[string]any{
		{"role": "assistant", codexResponseOutputItemsKey: []map[string]any{original}},
		{"role": "tool", "tool_call_id": "call_json", "content": map[string]any{"log": ref, "count": 2}},
		{"role": "tool", "tool_call_id": "call_plain", "content": "literal pirten_ref:v1: and unrelated data"},
	}, codexInputOptions{})
	require.Len(t, items, 3)
	require.Equal(t, "[REDACTED]", items[0]["output"])
	require.Equal(t, ref, original["output"])
	require.JSONEq(t, `{"log":"[REDACTED]","count":2}`, items[1]["output"].(string))
	require.Equal(t, "literal pirten_ref:v1: and unrelated data", items[2]["output"])
}

func TestCodexToolOutputReferencePartsAndConflicts(t *testing.T) {
	ref := "pirten_ref:v1:" + strings.Repeat("a", 50)
	parts := []any{
		map[string]any{"type": "input_text", "text": "before " + ref + " after"},
		map[string]any{"type": "input_image", "image_url": "data:image/png;base64,YQ=="},
	}
	replay := []map[string]any{
		{"type": "function_call_output", "call_id": "call_logs", "output": parts},
	}
	adapter := &CodexAdapter{}
	input := adapter.convertMessagesToCodexInputWithOptions([]map[string]any{
		{"role": "assistant", codexResponseOutputItemsKey: replay},
	}, codexInputOptions{})
	converted := input[0]["output"].([]any)
	require.Equal(t, "before [REDACTED] after", converted[0].(map[string]any)["text"])
	require.Equal(t, parts[1], converted[1])
	require.Equal(t, "before "+ref+" after", parts[0].(map[string]any)["text"])

	err := adapter.ValidateRequest(RequestConfig{Messages: []map[string]any{
		{"role": "assistant", codexResponseOutputItemsKey: []map[string]any{
			{"type": "function_call", "name": "read_logs", "call_id": "call_logs", "arguments": "{}"},
		}},
		{"role": "tool", "tool_call_id": "call_logs", "content": ref},
		{"role": "tool", "tool_call_id": "call_logs", "content": ref + "x"},
	}})
	require.ErrorContains(t, err, "duplicate tool output")
}
