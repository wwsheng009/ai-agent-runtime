package llm

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

// Mirror the actor's first request: the adapter uses the prompt cache key
// (not just SessionContext) for the stable Session-Id handshake header.
func startupBusinessRequest(session SessionContext, cacheKey string) *LLMRequest {
	req := continuationRequest(0)
	req.Session = session
	req.Session.TurnID = "first"
	req.Metadata = map[string]any{"session_id": session.ThreadID, "prompt_cache_key": cacheKey, "prompt_cache_epoch": session.Epoch}
	return req
}

func TestResponsesBeforeInput(t *testing.T) {
	for _, mode := range []string{"full", "headers", ""} {
		t.Run(mode, func(t *testing.T) {
			server := llmtest.NewResponses(t, nil)
			config := incrementalConfig()
			config.IdentityMode = mode
			config.Websocket.Startup = ""
			runtime := responsesRuntime(t, server, "direct-stream", config)
			session := SessionContext{ThreadID: "thread", RootID: "thread"}
			start := func() bool { return runtime.StartCodexPrewarm(t.Context(), "p", "gpt-test", session, "thread") }
			require.True(t, start())
			require.False(t, start())
			require.Eventually(t, func() bool {
				host := &runtime.Responses
				host.mu.Lock()
				defer host.mu.Unlock()
				thread := host.threads[session.ThreadID]
				return thread != nil && !thread.active && !thread.conn.closed()
			}, 2*time.Second, time.Millisecond)
			require.Equal(t, [3]int{1, 1, 0}, server.Counts())
			warm := server.Frames()[0]
			require.Equal(t, false, warm.Body["generate"])
			require.Empty(t, warm.Body["input"])
			require.Empty(t, warm.Header.Get("X-Codex-Turn-Metadata"))
			for _, field := range []string{"instructions", "tools", "tool_choice", "text", "access_programs", "previous_response_id"} {
				require.NotContains(t, warm.Body, field)
			}
			req := startupBusinessRequest(session, "thread")
			require.NoError(t, runSample(t.Context(), runtime, "direct-stream", req))
			require.Equal(t, [3]int{1, 2, 0}, server.Counts())
			require.Equal(t, "thread", warm.Header.Get("Session-Id"))
			require.Equal(t, "thread", warm.Body["prompt_cache_key"])
			require.NotContains(t, server.Frames()[1].Body, "generate")
			require.False(t, start())
		})
	}
}

func TestResponsesBeforeInputYieldsToBusiness(t *testing.T) {
	received := make(chan struct{})
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			close(received)
			_, _, _ = conn.ReadMessage()
			return false
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(t, server, "direct-stream", config)
	session := SessionContext{ThreadID: "thread", RootID: "thread"}
	require.True(t, runtime.StartCodexPrewarm(t.Context(), "p", "gpt-test", session, "thread"))
	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("no startup frame before the first turn")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 750*time.Millisecond)
	defer cancel()
	require.NoError(t, runSample(ctx, runtime, "direct-stream", startupBusinessRequest(session, "thread")))
	require.Equal(t, [3]int{2, 2, 0}, server.Counts())
	require.NotContains(t, server.Frames()[1].Body, "previous_response_id")
	require.NotContains(t, server.Frames()[1].Body, "generate")
}

func TestResponsesBeforeInputDuringHandshake(t *testing.T) {
	for _, scenario := range []string{"ready", "stalled"} {
		t.Run(scenario, func(t *testing.T) {
			server := llmtest.NewResponses(t, nil)
			cfg := incrementalConfig()
			cfg.Websocket.Startup = "prewarm"
			runtime := responsesRuntime(t, server, "direct-stream", cfg)
			runtime.Responses.capacity = 1
			session := SessionContext{RootID: "thread", ThreadID: "thread", Epoch: 2}
			const key = "thread#prompt-cache-epoch-2"
			started, release := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			server.Handshake = func(index int, _ http.Header) int {
				if index == 1 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				return 0
			}
			require.True(t, runtime.StartCodexPrewarm(ctx, "p", "gpt-test", session, key))
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("startup handshake did not start")
			}
			business, stop := context.WithTimeout(ctx, 750*time.Millisecond)
			defer stop()
			result := make(chan error, 1)
			go func() { result <- runSample(business, runtime, "direct-stream", startupBusinessRequest(session, key)) }()
			upgrades := 2
			if scenario == "ready" {
				host := &runtime.Responses
				require.Eventually(t, func() bool {
					host.mu.Lock()
					defer host.mu.Unlock()
					return host.threads[session.ThreadID].waiting == 1
				}, time.Second, time.Millisecond)
				close(release)
				upgrades = 1
			}
			require.NoError(t, <-result)
			require.Equal(t, [3]int{upgrades, 1, 0}, server.Counts())
			first := server.Frames()[0]
			require.Equal(t, key, first.Header.Get("Session-Id"))
			require.Len(t, first.Body["input"], 1)
			require.NotContains(t, first.Body, "generate")
			require.NotContains(t, first.Body, "previous_response_id")
		})
	}
}

func TestResponsesBeforeInputUpgradeRequired(t *testing.T) {
	server := llmtest.NewResponses(t, nil)
	server.Handshake = func(int, http.Header) int { return http.StatusUpgradeRequired }
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(t, server, "direct-aggregate", config)
	session := SessionContext{ThreadID: "thread", RootID: "thread", Epoch: 2}
	const cacheKey = "thread#prompt-cache-epoch-2"
	require.True(t, runtime.StartCodexPrewarm(t.Context(), "p", "gpt-test", session, cacheKey))
	require.Eventually(t, func() bool {
		host := &runtime.Responses
		host.mu.Lock()
		defer host.mu.Unlock()
		return !host.threads[session.ThreadID].active
	}, 2*time.Second, time.Millisecond)
	require.Equal(t, [3]int{1, 0, 0}, server.Counts())
	require.NoError(t, runSample(t.Context(), runtime, "direct-aggregate", startupBusinessRequest(session, cacheKey)))
	require.Equal(t, [3]int{1, 0, 1}, server.Counts())
}
