package llm

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestResponsesStartupPrewarmTimeoutReservesBusinessDeadline(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			// A relay may accept the upgrade but ignore generate=false.
			_, _, _ = conn.ReadMessage()
			return false
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)
	ctx, cancel := context.WithTimeout(test.Context(), 2*time.Second)
	defer cancel()
	require.NoError(test, sampleResponses(ctx, runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{2, 2, 0}, server.Counts())
	frames := server.Frames()
	require.Equal(test, false, frames[0].Body["generate"])
	require.NotContains(test, frames[1].Body, "generate")
	require.NotContains(test, frames[1].Body, "previous_response_id")
	require.Len(test, frames[1].Body["input"], 1)
}

func TestResponsesStartupUpgradePolicy(test *testing.T) {
	for _, mode := range []string{"connect", "prewarm"} {
		for _, status := range []int{403, 426, 429} {
			test.Run(fmt.Sprintf("%s/%d", mode, status), func(test *testing.T) {
				server := llmtest.NewResponses(test, nil)
				server.Handshake = func(index int, headers http.Header) int {
					if status == 429 {
						headers.Set("Retry-After", "120")
					}
					return status
				}
				config := fullResponsesConfig()
				config.Websocket.Startup = mode
				runtime := responsesRuntime(test, server, "direct-aggregate", config)
				clock := llmtest.Clock{Now: time.Now()}
				runtime.Responses.now = func() time.Time { return clock.Now }
				sample := func() error { return sampleResponses(test.Context(), runtime, "direct-aggregate", "turn") }
				if status == 426 {
					require.NoError(test, sample())
					clock.Now = clock.Now.Add(24 * time.Hour)
					require.NoError(test, sample())
					require.Equal(test, [3]int{1, 0, 2}, server.Counts())
				} else {
					require.True(test, ReplayBlocked(sample()))
					if status == 429 {
						clock.Now = clock.Now.Add(time.Minute)
						require.True(test, ReplayBlocked(sample()))
					}
					require.Equal(test, [3]int{1, 0, 0}, server.Counts())
				}
			})
		}
	}
}

func TestResponsesStartupPrewarmIsolation(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			metadata := []byte(`{"type":"response.metadata","headers":{"x-codex-turn-state":"warm-only"}}`)
			if conn.WriteMessage(websocket.TextMessage, metadata) != nil {
				return false
			}
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := fullResponsesConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)
	var prewarms, business int
	ctx := WithHTTPDebugReporter(test.Context(), func(event HTTPDebugEvent) {
		if event.TransportEvent == "completed" {
			if event.TransportPrewarm {
				prewarms++
			} else {
				business++
			}
		}
	})
	sample := func() error { return sampleResponses(ctx, runtime, "direct-aggregate", "turn") }
	require.NoError(test, sample())
	frames := server.Frames()
	require.Len(test, frames, 2)
	require.NotContains(test, frames[1].Body["client_metadata"], "x-codex-turn-state")
	require.Empty(test, frames[0].Header.Get("X-Codex-Turn-Metadata"))
	server.Disconnect()
	require.Eventually(test, func() bool { return runtime.Responses.ActiveConnections() == 0 }, time.Second, time.Millisecond)
	require.NoError(test, sample())
	require.Equal(test, [3]int{2, 3, 0}, server.Counts())
	require.NotContains(test, server.Frames()[2].Body, "generate")
	require.Equal(test, 1, prewarms)
	require.Equal(test, 2, business)
}

func TestResponsesStartupPrewarmOmitsDynamicInstructions(test *testing.T) {
	server := llmtest.NewResponses(test, nil)
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)
	request := continuationRequest(1)
	request.Messages = append([]types.Message{{Role: "developer", Content: "private-workspace"}}, request.Messages...)
	request.Tools = []types.ToolDefinition{{Name: "private_tool", Parameters: map[string]any{"type": "object"}}}
	require.NoError(test, runSample(test.Context(), runtime, "direct-aggregate", request))
	require.Equal(test, [3]int{1, 2, 0}, server.Counts())
	warm, frame := server.Frames()[0], server.Frames()[1]
	require.Equal(test, false, warm.Body["generate"])
	require.Empty(test, warm.Body["input"])
	for _, field := range []string{"tools", "instructions", "tool_choice", "text", "access_programs"} {
		require.NotContains(test, warm.Body, field)
	}
	require.Equal(test, warm.Connection, frame.Connection)
	require.NotContains(test, frame.Body, "previous_response_id")
	require.NotEmpty(test, frame.Body["tools"])
	require.NotContains(test, frame.Body, "generate")
	require.Equal(test, "private-workspace", frame.Body["instructions"])
	require.Len(test, frame.Body["input"], 3)
}
