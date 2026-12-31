package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func incrementalConfig() agentconfig.CodexConfig {
	config := fullResponsesConfig()
	config.Websocket.Incremental = config.Websocket.Reuse
	return config
}

func TestBuildCodexPrewarmBodyFiltersDynamicProperties(test *testing.T) {
	source := []byte(`{"model":"gpt-test","stream":true,"input":[{"role":"user","content":"secret"}],"client_metadata":{"thread_id":"thread","turn_id":"turn","x-codex-turn-metadata":"private"}}`)
	body, ok := buildCodexPrewarmBody(source, true, false)
	require.True(test, ok)
	var payload map[string]any
	require.NoError(test, json.Unmarshal(body, &payload))
	require.Empty(test, payload["input"])
	require.Equal(test, false, payload["generate"])
	metadata := payload["client_metadata"].(map[string]any)
	require.Equal(test, "prewarm", metadata["request_kind"])
	require.Equal(test, "thread", metadata["thread_id"])
	require.NotContains(test, metadata, "turn_id")
	require.NotContains(test, metadata, "x-codex-turn-metadata")
	require.NotContains(test, metadata, "x-codex-turn-state")

	body, ok = buildCodexPrewarmBody(source, false, false)
	require.True(test, ok)
	require.JSONEq(test, `{"model":"gpt-test","stream":true,"input":[],"generate":false,"client_metadata":{"request_kind":"prewarm"}}`, string(body))
	_, ok = buildCodexPrewarmBody([]byte(`{"model":"gpt-test","stream":true,"attachments":["secret"]}`), true, false)
	require.False(test, ok)
	_, ok = buildCodexPrewarmBody([]byte(`{"model":"gpt-test","stream":true,"previous_response_id":"response_1"}`), true, false)
	require.False(test, ok)
	body, ok = buildCodexPrewarmBody([]byte(`{"model":"test","input":[{"type":"additional_tools","tools":["private"]}],"tool_choice":{"name":"private"},"text":{"verbosity":"low","format":{"name":"private"}}}`), true, true)
	require.True(test, ok)
	require.JSONEq(test, `{"model":"test","input":[],"generate":false,"text":{"verbosity":"low"},"client_metadata":{"request_kind":"prewarm"}}`, string(body))
}

func continuationRequest(step int) *LLMRequest {
	return &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true, Session: SessionContext{RootID: "thread", ThreadID: "thread", TurnID: "turn"}, Messages: llmtest.History(step)}
}

func TestResponsesContinuationRecovery(test *testing.T) {
	for _, mode := range []string{"recover", "repeat", "explicit", "started", "unauthorized", "unknown", "unlinked"} {
		test.Run(mode, func(test *testing.T) {
			server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
				if index == 1 || index == 3 && mode != "repeat" {
					return llmtest.ToolThenText(conn, index)
				}
				status := 400
				switch mode {
				case "started":
					conn.WriteJSON(json.RawMessage(`{"type":"response.created","response":{"id":"started"}}`))
				case "unauthorized":
					status = 403
				case "unknown":
					return false
				}
				return conn.WriteJSON(map[string]any{"type": "error", "status": status, "error": map[string]string{"code": "previous_response_not_found"}}) == nil
			})
			runtime := responsesRuntime(test, server, "direct-stream", incrementalConfig())
			runtime.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			require.NoError(test, runSample(test.Context(), runtime, "direct-stream", continuationRequest(0)))
			request := continuationRequest(1)
			if mode == "explicit" {
				request.Metadata = map[string]any{"previous_response_id": "manual"}
			}
			if mode == "unlinked" {
				request.Messages[0].Content = "other"
			}
			err := runSample(test.Context(), runtime, "direct-stream", request)
			if mode == "recover" || mode == "unknown" {
				require.NoError(test, err)
			} else {
				require.True(test, ReplayBlocked(err), "%v", err)
			}
			if mode == "recover" || mode == "repeat" || mode == "unknown" {
				require.Equal(test, [3]int{2, 3, 0}, server.Counts())
				frames := server.Frames()
				require.Equal(test, "first", frames[1].Body["previous_response_id"])
				require.NotContains(test, frames[2].Body, "previous_response_id")
				require.Len(test, frames[2].Body["input"], 3)
			} else {
				require.Equal(test, [3]int{1, 2, 0}, server.Counts())
			}
		})
	}
}

func TestCodexResponsesReuseDoesNotLinkUnrelatedHistories(t *testing.T) {
	reuse, incremental := true, true
	server := llmtest.NewResponses(t, nil)
	config := agentconfig.CodexConfig{Websocket: agentconfig.CodexWebSocketConfig{Reuse: &reuse, Incremental: &incremental, Startup: "off"}}
	runtime := responsesRuntime(t, server, "direct-aggregate", config)
	state := new(CodexTurnState)
	ctx := state.WithContext(context.Background())
	messages := func(prompt string) []types.Message {
		return []types.Message{{Role: "user", Content: prompt}}
	}
	for _, prompt := range []string{"first", "second", "third"} {
		_, err := runtime.Call(ctx, &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true, Session: SessionContext{ThreadID: "thread", TurnID: prompt}, Messages: messages(prompt)})
		require.NoError(t, err)
	}
	require.Equal(t, [3]int{1, 3, 0}, server.Counts())
	frames := server.Frames()
	require.Len(t, frames, 3)
	for index, prompt := range []string{"first", "second", "third"} {
		require.NotContains(t, frames[index].Body, "previous_response_id")
		input := frames[index].Body["input"].([]any)
		require.Len(t, input, 1)
		content := input[0].(map[string]any)["content"].([]any)
		require.Equal(t, prompt, content[0].(map[string]any)["text"])
	}
}

func TestResponsesHistoryRewriteReplacesBaselineButExplicitIDDoesNot(t *testing.T) {
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
		return llmtest.ToolThenText(conn, index)
	})
	runtime := responsesRuntime(t, server, "direct-stream", incrementalConfig())

	require.NoError(t, runSample(t.Context(), runtime, "direct-stream", continuationRequest(0)))
	rewritten := continuationRequest(1)
	rewritten.Messages[0].Content = "rewritten"
	rewritten.Messages[2].Content = "rewritten"
	require.NoError(t, runSample(t.Context(), runtime, "direct-stream", rewritten))

	explicit := continuationRequest(1)
	explicit.Metadata = map[string]any{"previous_response_id": "manual"}
	require.NoError(t, runSample(t.Context(), runtime, "direct-stream", explicit))

	frames := server.Frames()
	require.Len(t, frames, 3)
	require.NotContains(t, frames[1].Body, "previous_response_id")
	require.Len(t, frames[1].Body["input"], 3)
	require.Equal(t, "manual", frames[2].Body["previous_response_id"])

	next := continuationRequest(2)
	next.Messages[0].Content = "rewritten"
	next.Messages[2].Content = "rewritten"
	require.NoError(t, runSample(t.Context(), runtime, "direct-stream", next))
	frames = server.Frames()
	require.Len(t, frames, 4)
	require.Equal(t, "response_2", frames[3].Body["previous_response_id"])
	require.Len(t, frames[3].Body["input"], 1)
	require.Equal(t, [3]int{1, 4, 0}, server.Counts())
}

func TestResponsesHistoryShrinkCannotResurrectOldBaseline(test *testing.T) {
	server := llmtest.NewResponses(test, llmtest.ToolThenText)
	runtime := responsesRuntime(test, server, "direct-stream", incrementalConfig())
	for _, step := range []int{0, 1, 0, 2} {
		require.NoError(test, runSample(test.Context(), runtime, "direct-stream", continuationRequest(step)))
	}
	frames := server.Frames()
	require.Equal(test, [3]int{1, 4, 0}, server.Counts())
	require.NotContains(test, frames[2].Body, "previous_response_id")
	require.NotContains(test, frames[3].Body, "previous_response_id")
	require.Len(test, frames[3].Body["input"], 5)
}

func TestCodexContinuationRedactsTransportIDs(test *testing.T) {
	server := llmtest.NewResponses(test, llmtest.ToolThenText)
	runtime := responsesRuntime(test, server, "direct-stream", incrementalConfig())
	var events []HTTPDebugEvent
	ctx := WithHTTPDebugReporter(test.Context(), func(event HTTPDebugEvent) {
		if event.Phase == "transport" {
			events = append(events, event)
		}
	})

	require.NoError(test, runSample(ctx, runtime, "direct-stream", continuationRequest(0)))
	require.NoError(test, runSample(ctx, runtime, "direct-stream", continuationRequest(1)))
	explicit := continuationRequest(1)
	explicit.Metadata = map[string]any{"previous_response_id": "private-explicit"}
	require.NoError(test, runSample(ctx, runtime, "direct-stream", explicit))
	frames := server.Frames()
	require.Len(test, frames, 3)
	require.Equal(test, "first", frames[1].Body["previous_response_id"])
	require.Equal(test, "private-explicit", frames[2].Body["previous_response_id"])

	var incremental, completed int
	var linked []bool
	for _, event := range events {
		switch event.TransportEvent {
		case "write_succeeded":
			linked = append(linked, event.HasPreviousID)
		case "incremental":
			incremental++
		case "completed":
			require.True(test, event.HasResponseID)
			completed++
		}
	}
	require.Equal(test, []bool{false, true, true}, linked)
	require.Equal(test, 1, incremental)
	require.Equal(test, 3, completed)
	encoded, err := json.Marshal(events)
	require.NoError(test, err)
	for _, forbidden := range []string{`"first"`, "response_2", "response_3", "private-explicit", `"provider_response_id"`, `"previous_response_id"`} {
		require.NotContains(test, string(encoded), forbidden)
	}
}

func TestCodexContinuationDropsOversizedSnapshotWithoutTruncatingHistory(t *testing.T) {
	large := strings.Repeat("x", codexContinuationMaxBytes)
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			payload := fmt.Sprintf(`{"type":"response.completed","response":{"id":"large","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}}`, large)
			return conn.WriteMessage(websocket.TextMessage, []byte(payload)) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	runtime := responsesRuntime(t, server, "direct-aggregate", incrementalConfig())

	require.NoError(t, runSample(t.Context(), runtime, "direct-aggregate", continuationRequest(0)))
	runtime.Responses.mu.Lock()
	snapshotBytes := runtime.Responses.snapshotBytes
	runtime.Responses.mu.Unlock()
	require.Zero(t, snapshotBytes)

	require.NoError(t, runSample(t.Context(), runtime, "direct-aggregate", continuationRequest(0)))
	frames := server.Frames()
	require.Len(t, frames, 2)
	require.NotContains(t, frames[1].Body, "previous_response_id")
	require.Len(t, frames[1].Body["input"], 1)
}
