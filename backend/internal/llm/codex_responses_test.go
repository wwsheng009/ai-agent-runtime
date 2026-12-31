package llm

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

var responsesPaths = []string{"direct-stream", "direct-aggregate", "gateway-stream", "gateway-aggregate"}

func responsesRuntime(test testing.TB, server *llmtest.Responses, path string, config agentconfig.CodexConfig) *LLMRuntime {
	enabled := true
	capabilities := map[string]agentconfig.ModelCapabilitySpec{"gpt-test": {PreferWebsockets: &enabled}}
	runtime := NewLLMRuntime(&RuntimeConfig{DefaultProvider: "p", MaxRetries: 2})
	test.Cleanup(runtime.Responses.Close)
	var provider Provider
	if path == "direct-stream" || path == "direct-aggregate" {
		direct, err := NewProvider(&ProviderConfig{Type: "codex", Name: "p", DefaultModel: "gpt-test", Codex: config, APIKey: "test", BaseURL: server.URL, ModelCapabilities: capabilities, MaxRetries: 2, Timeout: time.Second})
		require.NoError(test, err)
		provider = direct
	} else {
		selected := &SelectedResource{KeyID: "one", KeyValue: "test", Model: "gpt-test", Provider: &ProviderResource{Name: "p", Type: "codex", BaseURL: server.URL, ModelCapabilities: capabilities, Codex: config}}
		gateway := NewGatewayClient(staticGatewayResourceManager{selected}, "gpt-test")
		gateway.SetMaxRetries(2)
		provider = gateway
	}
	require.NoError(test, runtime.RegisterProvider("p", provider))
	return runtime
}

func sampleResponses(ctx context.Context, runtime *LLMRuntime, path string, turn string) error {
	req := &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true, Session: SessionContext{RootID: "thread", ThreadID: "thread", TurnID: turn}, Messages: []types.Message{{Role: "user", Content: "hello"}}}
	return runSample(ctx, runtime, path, req)
}

func runSample(ctx context.Context, runtime *LLMRuntime, path string, req *LLMRequest) error {
	if path == "direct-aggregate" || path == "gateway-aggregate" {
		_, err := runtime.Call(ctx, req)
		return err
	}
	chunks, err := runtime.Stream(ctx, req)
	if err != nil {
		return err
	}
	for chunk := range chunks {
		if chunk.Error != "" {
			if chunk.Cause == nil {
				return errors.New(chunk.Error)
			}
			return chunk.Cause
		}
	}
	return nil
}

func fullResponsesConfig() agentconfig.CodexConfig {
	enabled, disabled := true, false
	return agentconfig.CodexConfig{IdentityMode: "full", SupportsWebsockets: &enabled, Websocket: agentconfig.CodexWebSocketConfig{Reuse: &enabled, Incremental: &disabled, Startup: "off"}}
}

func TestResponsesFullReuse(test *testing.T) {
	checkResponsesReuse(test, false)
}

func TestResponsesIncrementalReuse(test *testing.T) {
	checkResponsesReuse(test, true)
}

func TestResponsesWebSocketDefaults(t *testing.T) {
	for _, path := range responsesPaths {
		for _, mode := range []string{"", "headers", "full"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
					return llmtest.ToolThenText(conn, (index-1)%3)
				})
				// The model opts in. No provider transport or lifecycle overrides.
				runtime := responsesRuntime(t, server, path, agentconfig.CodexConfig{IdentityMode: mode})
				for _, thread := range []string{"alpha", "beta"} {
					for step, turn := range []string{"first", "next"} {
						req := continuationRequest(step)
						req.Session = SessionContext{RootID: thread, ThreadID: thread, TurnID: turn}
						require.NoError(t, runSample(t.Context(), runtime, path, req))
					}
				}
				require.Equal(t, [3]int{2, 6, 0}, server.Counts())
				frames := server.Frames()
				for i := 0; i < 2; i++ {
					warm, first, next := frames[3*i], frames[3*i+1], frames[3*i+2]
					require.Equal(t, i+1, warm.Connection)
					require.Equal(t, warm.Connection, first.Connection)
					require.Equal(t, first.Connection, next.Connection)
					require.Empty(t, warm.Body["input"])
					require.Equal(t, false, warm.Body["generate"])
					metadata := warm.Body["client_metadata"].(map[string]any)
					require.Equal(t, "prewarm", metadata["request_kind"])
					if mode != "full" {
						require.Len(t, metadata, 1)
					}
					require.NotContains(t, first.Body, "generate")
					require.NotContains(t, first.Body, "previous_response_id")
					require.Len(t, first.Body["input"], 1)
					require.NotContains(t, next.Body, "generate")
					require.Equal(t, "first", next.Body["previous_response_id"])
					require.Len(t, next.Body["input"], 1)
				}
			})
		}
	}
}

func TestResponsesStartupConnect(test *testing.T) {
	server := llmtest.NewResponses(test, nil)
	config := fullResponsesConfig()
	config.Websocket.Startup = "connect"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)

	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
	frame := server.Frames()[0]
	require.Len(test, frame.Body["input"], 1)
	require.NotContains(test, frame.Body, "generate")
}

func TestResponsesStartupPrewarm(test *testing.T) {
	server := llmtest.NewResponses(test, nil)
	config := fullResponsesConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)

	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{1, 2, 0}, server.Counts())
	frames := server.Frames()
	require.Empty(test, frames[0].Body["input"])
	require.Equal(test, false, frames[0].Body["generate"])
	metadata := frames[0].Body["client_metadata"].(map[string]any)
	require.Equal(test, "prewarm", metadata["request_kind"])
	require.NotContains(test, metadata, "turn_id")
	require.NotContains(test, metadata, "x-codex-turn-state")
	require.Len(test, frames[1].Body["input"], 1)
}

func TestResponsesStartupPrewarmReusesEmptyWarmupResponse(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"response_1","status":"completed","output":[]}}`)) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)

	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	frames := server.Frames()
	require.Len(test, frames, 2)
	require.Empty(test, frames[0].Body["input"])
	require.Equal(test, false, frames[0].Body["generate"])
	require.Equal(test, "response_1", frames[1].Body["previous_response_id"])
	require.Len(test, frames[1].Body["input"], 1)
}

func TestResponsesStartupPrewarmDoesNotCommitNonEmptyOutput(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"warmup","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"not-business"}]}]}}`)) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)

	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	frames := server.Frames()
	require.Len(test, frames, 2)
	require.Empty(test, frames[0].Body["input"])
	require.Equal(test, false, frames[0].Body["generate"])
	require.NotContains(test, frames[1].Body, "previous_response_id")
	require.Len(test, frames[1].Body["input"], 1)
}

func TestResponsesStartupPrewarmSerializesSameThreadBusinessRequests(test *testing.T) {
	businessStarted := make(chan struct{})
	releaseBusiness := make(chan struct{})
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		switch index {
		case 1:
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"warmup","status":"completed","output":[]}}`)) == nil
		case 2:
			close(businessStarted)
			select {
			case <-releaseBusiness:
			case <-time.After(time.Second):
				return false
			}
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := fullResponsesConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)

	results := make(chan error, 2)
	call := func() { results <- sampleResponses(test.Context(), runtime, "direct-aggregate", "turn") }
	go call()
	<-businessStarted
	go call()
	require.Eventually(test, func() bool { return server.Counts() == [3]int{1, 2, 0} }, time.Second, time.Millisecond)
	close(releaseBusiness)
	require.NoError(test, <-results)
	require.NoError(test, <-results)

	require.Equal(test, [3]int{1, 3, 0}, server.Counts())
	frames := server.Frames()
	require.Len(test, frames, 3)
	require.Equal(test, 1, frames[0].Connection)
	require.Equal(test, 1, frames[1].Connection)
	require.Equal(test, 1, frames[2].Connection)
	require.Empty(test, frames[0].Body["input"])
	require.Equal(test, false, frames[0].Body["generate"])
	require.Len(test, frames[1].Body["input"], 1)
	require.Len(test, frames[2].Body["input"], 1)
}

func TestResponsesStartupPrewarmFailureKeepsBusinessLease(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			return false
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := fullResponsesConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)

	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{2, 2, 0}, server.Counts())
	frames := server.Frames()
	require.Empty(test, frames[0].Body["input"])
	require.Len(test, frames[1].Body["input"], 1)
}

func TestResponsesStartupPrewarmDoesNotCoolBusinessRoute(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			return conn.WriteJSON(map[string]any{
				"type":   "error",
				"status": 429,
				"error":  map[string]string{"code": "rate_limit_exceeded"},
			}) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := fullResponsesConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)

	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{2, 3, 0}, server.Counts())
}

func checkResponsesReuse(test *testing.T, incremental bool) {
	for _, path := range responsesPaths {
		test.Run(path, func(test *testing.T) {
			server := llmtest.NewResponses(test, llmtest.ToolThenText)
			config := fullResponsesConfig()
			config.Websocket.Incremental = &incremental
			runtime := responsesRuntime(test, server, path, config)
			var first, second CodexTurnState
			for step, turn := range []string{"turn-a", "turn-a", "turn-b"} {
				state := &first
				if step == 2 {
					state = &second
					time.Sleep(30 * time.Millisecond)
				}
				req := &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true, Session: SessionContext{RootID: "thread", ThreadID: "thread", TurnID: turn}, Messages: llmtest.History(step)}
				require.NoError(test, runSample(state.WithContext(test.Context()), runtime, path, req))
			}
			server.CheckReuse(test, incremental)
			server.Disconnect()
			require.Eventually(test, func() bool {
				runtime.Responses.mu.Lock()
				defer runtime.Responses.mu.Unlock()
				return runtime.Responses.used == 0
			}, time.Second, time.Millisecond)
			require.Equal(test, [3]int{1, 3, 0}, server.Counts())
			require.NoError(test, sampleResponses(second.WithContext(test.Context()), runtime, path, "turn-b"))
			require.Equal(test, [3]int{2, 4, 0}, server.Counts())
			require.NotContains(test, server.Frames()[3].Body, "previous_response_id")
		})
	}
}

func singleUseConfig() agentconfig.CodexConfig {
	disabled := false
	return agentconfig.CodexConfig{Websocket: agentconfig.CodexWebSocketConfig{Reuse: &disabled}}
}

func TestResponsesSingleUse(test *testing.T) {
	for _, path := range responsesPaths {
		test.Run(path, func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			runtime := responsesRuntime(test, server, path, singleUseConfig())
			var turn, next CodexTurnState
			for _, state := range []*CodexTurnState{&turn, &turn, &next} {
				require.NoError(test, sampleResponses(state.WithContext(test.Context()), runtime, path, "turn"))
			}
			require.Equal(test, [3]int{3, 3, 0}, server.Counts())
			require.NotEmpty(test, server.Frames()[1].Header.Get(codexTurnHeader))
			require.Empty(test, server.Frames()[2].Header.Get(codexTurnHeader))
		})
	}
}

func TestResponsesRecoveryBoundaries(test *testing.T) {
	for _, mode := range []string{"single", "reuse"} {
		config := singleUseConfig()
		if mode == "reuse" {
			config = fullResponsesConfig()
		}
		for _, path := range responsesPaths {
			for _, kind := range []string{"empty", "created", "text", "tool", "rejected", "partial", "flush", "malformed"} {
				test.Run(mode+"/"+path+"/"+kind, func(test *testing.T) {
					server := llmtest.NewResponses(test, llmtest.Fault(kind))
					runtime := responsesRuntime(test, server, path, config)
					tracker := NewAttemptUsageTracker()
					ctx, cancel := context.WithTimeout(WithAttemptUsageTracker(test.Context(), tracker), 4*time.Second)
					defer cancel()
					if kind == "partial" || kind == "flush" {
						ctx = context.WithValue(ctx, codexDialKey{}, func(ctx context.Context, network, address string) (net.Conn, error) {
							conn, err := new(net.Dialer).DialContext(ctx, network, address)
							return &llmtest.FaultConn{Conn: conn, Mode: kind}, err
						})
					}
					err := sampleResponses(ctx, runtime, path, "turn")
					want := [3]int{1, 1, 0}
					recoverable := kind == "empty" || kind == "created" || kind == "text"
					if recoverable {
						want = [3]int{2, 2, 1}
					}
					if kind == "partial" {
						want[1] = 0
					}
					require.Eventually(test, func() bool { return server.Counts() == want }, time.Second, time.Millisecond)
					if recoverable {
						require.NoError(test, err)
					} else {
						require.Error(test, err)
						require.True(test, ReplayBlocked(err), "%v", err)
					}
					require.LessOrEqual(test, tracker.Attempts(), 1)
					if kind == "rejected" {
						require.Equal(test, 1, tracker.Attempts())
					}
					if mode == "reuse" && kind == "rejected" {
						require.Error(test, sampleResponses(test.Context(), runtime, path, "next"))
						require.Equal(test, [3]int{2, 2, 0}, server.Counts())
					}
				})
			}
		}
	}
}
