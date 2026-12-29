package llm

import (
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestResponsesContinuationBoundaries(test *testing.T) {
	for _, change := range []string{"empty_suffix", "tool_result", "call_arguments", "instructions", "tools", "model", "store", "reasoning", "max_tokens"} {
		test.Run(change, func(test *testing.T) {
			server := llmtest.NewResponses(test, llmtest.ToolThenText)
			runtime := responsesRuntime(test, server, "direct-aggregate", incrementalConfig())
			sample := func(request *LLMRequest) {
				test.Helper()
				require.NoError(test, runSample(test.Context(), runtime, "direct-aggregate", request))
			}
			sample(continuationRequest(0))
			sample(continuationRequest(1))
			request := continuationRequest(2)
			switch change {
			case "empty_suffix":
				request.Messages = request.Messages[:4]
			case "tool_result":
				request.Messages[2].Content = "late result"
			case "call_arguments":
				request.Messages[1].ToolCalls[0].Args["count"] = 2
			case "instructions":
				request.Messages = append([]types.Message{{Role: "system", Content: "new instructions"}}, request.Messages...)
			case "tools":
				request.Tools = []types.ToolDefinition{{Name: "read_logs", Parameters: map[string]any{"type": "object"}}}
			case "model":
				request.Model = "gpt-other"
			case "store":
				request.Metadata = map[string]any{"store": true}
			case "reasoning":
				request.ReasoningEffort = "high"
			case "max_tokens":
				request.Metadata = map[string]any{"max_output_tokens": 321}
			}
			sample(request)
			require.Equal(test, [3]int{1, 3, 0}, server.Counts())
			frames := server.Frames()
			require.Equal(test, "first", frames[1].Body["previous_response_id"])
			body := frames[2].Body
			if change == "empty_suffix" {
				require.Equal(test, "response_2", body["previous_response_id"])
				require.Equal(test, []any{}, body["input"])
				return
			}
			require.NotContains(test, body, "previous_response_id")
			require.Len(test, body["input"], 5)
			if change == "tool_result" {
				require.Equal(test, "late result", body["input"].([]any)[2].(map[string]any)["output"])
			}
		})
	}
}

func TestResponsesContinuationRejectsUnpairedTool(test *testing.T) {
	for _, path := range responsesPaths {
		test.Run(path, func(test *testing.T) {
			server := llmtest.NewResponses(test, llmtest.ToolThenText)
			runtime := responsesRuntime(test, server, path, incrementalConfig())
			invalid := continuationRequest(1)
			invalid.Messages[2].ToolCallID = "unpaired"
			err := runSample(test.Context(), runtime, path, invalid)
			require.ErrorContains(test, err, "tool_output_missing")
			require.Equal(test, [3]int{}, server.Counts())
		})
	}
}

func TestResponsesContinuationConflictingOutputClearsBaseline(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 2 {
			delta := []byte(`{"type":"response.output_text.delta","output_index":1,"item_id":"msg_orphan","delta":"ok"}`)
			if conn.WriteMessage(websocket.TextMessage, delta) != nil {
				return false
			}
		}
		return llmtest.ToolThenText(conn, index)
	})
	runtime := responsesRuntime(test, server, "direct-aggregate", incrementalConfig())
	for step := range 3 {
		require.NoError(test, runSample(test.Context(), runtime, "direct-aggregate", continuationRequest(step)))
	}
	require.Equal(test, [3]int{1, 3, 0}, server.Counts())
	frames := server.Frames()
	require.Equal(test, "first", frames[1].Body["previous_response_id"])
	require.NotContains(test, frames[2].Body, "previous_response_id")
	require.Len(test, frames[2].Body["input"], 5)
}

func TestResponsesContinuationReasoningReplay(test *testing.T) {
	for _, mode := range []string{"intact", "stripped", "changed"} {
		test.Run(mode, func(test *testing.T) {
			items := []map[string]any{
				{"type": "reasoning", "id": "rs_original", "encrypted_content": "opaque", "summary": []any{}},
				{"type": "function_call", "id": "fc_original", "call_id": "call_a", "name": "read_logs", "arguments": "{}"},
			}
			server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
				if index != 1 {
					return llmtest.ToolThenText(conn, index)
				}
				for position, item := range items {
					if conn.WriteJSON(map[string]any{"type": "response.output_item.done", "output_index": position, "item": item}) != nil {
						return false
					}
				}
				return conn.WriteJSON(map[string]any{"type": "response.completed", "response": map[string]any{
					"id": "reasoned", "status": "completed", "output": items,
				}}) == nil
			})
			runtime := responsesRuntime(test, server, "direct-stream", incrementalConfig())
			require.NoError(test, runSample(test.Context(), runtime, "direct-stream", continuationRequest(0)))
			request := continuationRequest(1)
			replay := append([]map[string]any(nil), items...)
			switch mode {
			case "stripped":
				request.Metadata = map[string]any{"strip_reasoning_client_state": true}
			case "changed":
				replay[0] = map[string]any{"type": "reasoning", "id": "rs_original", "encrypted_content": "changed", "summary": []any{}}
			}
			p, err := runtime.GetProvider(request.Provider)
			require.NoError(test, err)
			scope := p.(*ProviderWrapper).nativeReplayScope(request.Model)
			request.Messages[1].Metadata = types.NewMetadata()
			request.Messages[1].Metadata["reasoning_details"] = (&types.ReasoningBlock{
				Format: "openai_responses", Visibility: types.ReasoningVisibilityOpaque,
				Metadata: map[string]any{"response_output_items": replay, "native_replay_scope": scope},
			}).ToMap()
			require.NoError(test, runSample(test.Context(), runtime, "direct-stream", request))
			require.Equal(test, [3]int{1, 2, 0}, server.Counts())
			body := server.Frames()[1].Body
			input := body["input"].([]any)
			switch mode {
			case "intact":
				require.Equal(test, "reasoned", body["previous_response_id"])
				require.Len(test, input, 1)
			case "stripped":
				require.NotContains(test, body, "previous_response_id")
				require.Len(test, input, 3)
				require.Equal(test, "fc_original", input[1].(map[string]any)["id"])
			case "changed":
				require.NotContains(test, body, "previous_response_id")
				require.Len(test, input, 4)
				require.Equal(test, "changed", input[1].(map[string]any)["encrypted_content"])
			}
		})
	}
}
