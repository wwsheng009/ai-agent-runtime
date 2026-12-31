package llm

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestResponsesContinuationDiagnostics(t *testing.T) {
	server := llmtest.NewResponses(t, llmtest.ToolThenText)
	rt := responsesRuntime(t, server, "direct-stream", incrementalConfig())
	var dials, writes []string
	ctx := WithHTTPDebugReporter(t.Context(), func(e HTTPDebugEvent) {
		switch e.TransportEvent {
		case "attempt":
			dials = append(dials, e.TransportReason)
		case "write_succeeded":
			writes = append(writes, e.TransportReason)
		}
	})
	for i := range 2 {
		require.NoError(t, runSample(ctx, rt, "direct-stream", continuationRequest(i)))
	}
	changed := continuationRequest(2)
	changed.Messages[2].Content = "late edit"
	require.NoError(t, runSample(ctx, rt, "direct-stream", changed))
	server.Disconnect()
	require.Eventually(t, func() bool { return rt.Responses.ActiveConnections() == 0 }, time.Second, time.Millisecond)
	require.NoError(t, runSample(ctx, rt, "direct-stream", continuationRequest(0)))
	require.Equal(t, []string{"no_baseline", "incremental", "input_changed", "no_baseline"}, writes)
	require.Len(t, dials, 2)
	require.Equal(t, "initial", dials[0])
	require.Contains(t, []string{"peer_closed", "read_error", "unexpected_eof"}, dials[1])
	require.Equal(t, [3]int{2, 4, 0}, server.Counts())
}

// Some providers send the items only in the stream and leave completed.output
// empty. Use the production history projection for the subsequent tool step.
func TestResponsesStreamedContinuation(t *testing.T) {
	for _, mode := range []string{"empty", "complete", "changed_args", "changed_text", "changed_reasoning", "changed_metadata", "conflicting_terminal"} {
		t.Run(mode, func(t *testing.T) {
			items := []map[string]any{
				{"type": "reasoning", "id": "rs_native", "encrypted_content": "opaque", "summary": []any{}, "content": []any{}},
				{"type": "message", "id": "msg_native", "status": "completed", "role": "assistant", "phase": "commentary",
					"content": []any{map[string]any{"type": "output_text", "text": "checking", "annotations": []any{}, "logprobs": []any{}}}},
				{"type": "function_call", "id": "fc_native", "call_id": "call_a", "status": "completed", "name": "read_logs", "arguments": "{}"},
			}
			for _, item := range items {
				item["metadata"] = map[string]any{"turn_id": "server"}
				item["internal_chat_message_metadata_passthrough"] = map[string]any{"turn_id": "server", "create_time": 123, "content_token_count": 2}
			}
			items[1]["encrypted_content"] = "private-output"
			items[2]["encrypted_function_args"] = []any{"private-args"}
			if mode == "changed_metadata" {
				items[2]["metadata"].(map[string]any)["extension"] = "must match"
			}
			server := llmtest.NewResponses(t, func(c *websocket.Conn, index int) bool {
				if index != 1 {
					return llmtest.ToolThenText(c, index)
				}
				for i, item := range items {
					for _, kind := range []string{"response.output_item.added", "response.output_item.done"} {
						if c.WriteJSON(map[string]any{"type": kind, "output_index": i, "item": item}) != nil {
							return false
						}
					}
				}
				output := []map[string]any{}
				if mode == "complete" {
					output = items
				}
				if mode == "conflicting_terminal" {
					output = items[:1]
				}
				return c.WriteJSON(map[string]any{"type": "response.completed", "response": map[string]any{"id": "first", "status": "completed", "output": output}}) == nil
			})
			rt := responsesRuntime(t, server, "direct-stream", incrementalConfig())
			require.NoError(t, runSample(t.Context(), rt, "direct-stream", continuationRequest(0)))
			raw, err := json.Marshal(items)
			require.NoError(t, err)
			var replay []map[string]any
			require.NoError(t, json.Unmarshal(raw, &replay))
			switch mode {
			case "changed_args":
				replay[2]["arguments"] = `{"new":1}`
			case "changed_text":
				replay[1]["content"].([]any)[0].(map[string]any)["text"] = "edited"
			case "changed_reasoning":
				replay[0]["encrypted_content"] = "new"
			}
			req := continuationRequest(1)
			p, err := rt.GetProvider(req.Provider)
			require.NoError(t, err)
			scope := p.(*ProviderWrapper).nativeReplayScope(req.Model)
			req.Messages[1].Metadata = types.NewMetadata()
			req.Messages[1].Metadata["reasoning_details"] = (&types.ReasoningBlock{
				Format: "openai_responses", Visibility: types.ReasoningVisibilityOpaque,
				Metadata: map[string]any{"response_output_items": replay, "native_replay_scope": scope},
			}).ToMap()
			ctx, attempt := WithRequestPrefixAttempt(t.Context(), RequestPrefix{}, "")
			require.NoError(t, runSample(ctx, rt, "direct-stream", req))
			stats := attempt.Snapshot().Codex
			require.Equal(t, 5, stats.Items)
			require.Equal(t, 1, stats.AssistantText)
			require.Equal(t, 1, stats.Commentary)
			require.Equal(t, 1, stats.Reasoning)
			require.Equal(t, 1, stats.FunctionCalls)
			require.Equal(t, 1, stats.ToolResults)
			require.Positive(t, stats.WebSocketBytes)
			require.Equal(t, [3]int{1, 2, 0}, server.Counts())
			frame := server.Frames()[1].Body
			require.Len(t, frame["input"], stats.WebSocketItems)
			require.Equal(t, frame["previous_response_id"] != nil, stats.Incremental)
			if mode == "empty" || mode == "complete" {
				require.Equal(t, "first", frame["previous_response_id"])
				require.Len(t, frame["input"], 1)
				require.Equal(t, "function_call_output", frame["input"].([]any)[0].(map[string]any)["type"])
			} else {
				require.NotContains(t, frame, "previous_response_id")
				require.Len(t, frame["input"], 5)
				full := decodeSliceOfMaps(frame["input"])
				require.Equal(t, replay[0]["encrypted_content"], full[1]["encrypted_content"])
				require.NotContains(t, full[2], "encrypted_content")
				require.NotContains(t, full[3], "encrypted_function_args")
				for _, item := range full {
					require.NotContains(t, item, "internal_chat_message_metadata_passthrough")
				}
			}
		})
	}
}
