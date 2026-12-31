package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

func TestResponsesEligibility(test *testing.T) {
	on, off := true, false
	for _, provider := range []*bool{nil, &on, &off} {
		for _, model := range []*bool{nil, &on, &off} {
			for _, cli := range []bool{true, false} {
				expected := provider == &on && model != &off || provider == nil && model == &on && !cli
				require.Equal(test, expected, CodexWebSocketEnabled(agentconfig.CodexConfig{SupportsWebsockets: provider}, "model", map[string]agentconfig.ModelCapabilitySpec{"model": {PreferWebsockets: model}}, cli))
			}
		}
	}
}

func writeTerminalFixture(conn *websocket.Conn, index int, kind string) bool {
	payload := llmtest.Completed(index)
	if kind == "pretty" {
		payload = bytes.ReplaceAll(payload, []byte(","), []byte(",\n"))
	} else {
		payload = bytes.Replace(payload, []byte("response.completed"), []byte(kind), 1)
	}
	return conn.WriteMessage(websocket.TextMessage, payload) == nil
}

func checkTerminalFixture(test *testing.T, server *llmtest.Responses, kind string) {
	config := fullResponsesConfig()
	// Only the silent peer should consume a retry on an idle timeout. A
	// scheduling delay must not turn a first-frame rejection into attempt 2.
	config.Websocket.StreamIdleTimeout = 5 * time.Second
	if kind == "timeout" {
		config.Websocket.StreamIdleTimeout = 200 * time.Millisecond
	}
	runtime := responsesRuntime(test, server, "direct-aggregate", config)
	runtime.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
	err := sampleResponses(test.Context(), runtime, "direct-aggregate", "turn")
	counts := [3]int{1, 1, 0}
	switch kind {
	case "timeout":
		require.NoError(test, err)
		counts = [3]int{2, 2, 1}
	case "limit":
		require.NoError(test, err, "upgrades/creates/posts: %v", server.Counts())
		counts = [3]int{2, 2, 0}
	case "too-large":
		require.NoError(test, err)
		counts[2] = 1
	case "pretty", "done", "response.done":
		require.NoError(test, err)
	default:
		require.True(test, ReplayBlocked(err), "%v", err)
	}
	require.Equal(test, counts, server.Counts())
}

func TestResponsesFallbackRetryBudget(test *testing.T) {
	for _, path := range responsesPaths {
		test.Run(path, func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			server.Handshake = func(index int, headers http.Header) int { return http.StatusUpgradeRequired }
			captured := make(chan bool, 8)
			server.Post = func(writer http.ResponseWriter, req *http.Request) {
				var body map[string]any
				err := json.NewDecoder(req.Body).Decode(&body)
				captured <- err == nil && body["type"] == nil && body["previous_response_id"] == nil && body["input"] != nil && req.Header.Get("OpenAI-Beta") != "responses_websockets=2026-02-06"
				writer.WriteHeader(http.StatusServiceUnavailable)
			}
			runtime := responsesRuntime(test, server, path, fullResponsesConfig())
			runtime.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			err := sampleResponses(test.Context(), runtime, path, "turn")
			require.True(test, ReplayBlocked(err), "%v", err)
			require.Equal(test, [3]int{1, 0, 3}, server.Counts())
			for range 3 {
				require.True(test, <-captured)
			}
		})
	}
}

func TestResponsesFallbackFailures(test *testing.T) {
	for _, path := range responsesPaths {
		for _, kind := range []string{"redirect", "truncated", "empty-result"} {
			test.Run(path+"/"+kind, func(test *testing.T) {
				server := llmtest.NewResponses(test, nil)
				server.FailFallback(kind)
				runtime := responsesRuntime(test, server, path, fullResponsesConfig())
				runtime.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
				ctx, cancel := context.WithTimeout(test.Context(), 4*time.Second)
				defer cancel()
				err := sampleResponses(ctx, runtime, path, "turn")
				want := [3]int{1, 0, 1}
				if kind == "truncated" {
					want[2] = 3
				}
				require.Equal(test, want, server.Counts())
				require.True(test, ReplayBlocked(err), "%v", err)
			})
		}
	}
}

func TestResponsesRateLimit(test *testing.T) {
	server := llmtest.NewResponses(test, nil)
	server.Handshake = func(index int, headers http.Header) int {
		if index == 1 {
			headers.Set("Retry-After", "120")
			return 429
		}
		return 0
	}
	runtime := responsesRuntime(test, server, "gateway-aggregate", fullResponsesConfig())
	clock := llmtest.Clock{Now: time.Now()}
	runtime.Responses.now = func() time.Time { return clock.Now }
	for range 2 {
		require.Error(test, sampleResponses(test.Context(), runtime, "gateway-aggregate", "turn"))
	}
	require.Equal(test, [3]int{1, 0, 0}, server.Counts())
	clock.Now = clock.Now.Add(2 * time.Minute)
	require.NoError(test, sampleResponses(test.Context(), runtime, "gateway-aggregate", "next"))
	require.Equal(test, [3]int{2, 1, 0}, server.Counts())
}

func TestResponsesFrameRateLimit(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","status_code":429,"headers":{"Retry-After":"120"},"error":{"code":"websocket_connection_limit_reached","headers":{"retry-after":"480"}}}`)) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	start := time.Unix(1000, 0)
	clock := llmtest.Clock{Now: start}
	runtime.Responses.now = func() time.Time { return clock.Now }
	sample := func() error { return sampleResponses(test.Context(), runtime, "direct-aggregate", "turn") }
	var outcome *AttemptOutcome
	require.ErrorAs(test, sample(), &outcome)
	require.Equal(test, 429, outcome.Status)
	require.Equal(test, start.Add(8*time.Minute), outcome.RetryAfter)
	clock.Now = start.Add(7 * time.Minute)
	require.True(test, ReplayBlocked(sample()))
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
	clock.Now = start.Add(8 * time.Minute)
	require.NoError(test, sample())
	require.Equal(test, [3]int{2, 2, 0}, server.Counts())
}

func TestResponsesRepeatedLimit(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","error":{"code":"websocket_connection_limit_reached"}}`)) == nil
	})
	runtime := responsesRuntime(test, server, "gateway-stream", fullResponsesConfig())
	runtime.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
	err := sampleResponses(test.Context(), runtime, "gateway-stream", "turn")
	require.True(test, ReplayBlocked(err), "%v", err)
	require.Equal(test, [3]int{2, 2, 0}, server.Counts())
	require.Zero(test, runtime.Responses.ActiveConnections())
}

func TestResponsesFallback(test *testing.T) {
	for _, status := range []int{401, 403, 426, 429, 503} {
		test.Run(fmt.Sprint(status), func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			server.Handshake = func(index int, headers http.Header) int {
				if status == 503 && index > 2 {
					return 0
				}
				return status
			}
			runtime := responsesRuntime(test, server, "gateway-aggregate", fullResponsesConfig())
			runtime.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			clock := llmtest.Clock{Now: time.Now()}
			runtime.Responses.now = func() time.Time { return clock.Now }
			sample := func() error { return sampleResponses(test.Context(), runtime, "gateway-aggregate", "turn") }
			err := sample()
			if status != 426 && status != 503 {
				require.True(test, ReplayBlocked(err))
				require.Equal(test, [3]int{1, 0, 0}, server.Counts())
				return
			}
			require.NoError(test, err)
			if status == 426 {
				clock.Now = clock.Now.Add(24 * time.Hour)
				require.NoError(test, sample())
				require.Equal(test, [3]int{1, 0, 2}, server.Counts())
				runtime.Responses.CloseThread("thread")
				require.NoError(test, sample())
				require.Equal(test, [3]int{2, 0, 3}, server.Counts())
				return
			}
			require.NoError(test, sample())
			require.Equal(test, [3]int{2, 0, 2}, server.Counts())
			clock.Now = clock.Now.Add(6 * time.Minute)
			require.NoError(test, sample())
			require.Equal(test, [3]int{3, 1, 2}, server.Counts())
		})
	}
}

func TestResponsesRetryAfter(test *testing.T) {
	for _, minutes := range []int{2, 8} {
		test.Run(fmt.Sprint(minutes), func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			server.Handshake = func(index int, headers http.Header) int {
				if index == 1 {
					headers.Set("Retry-After", fmt.Sprint(minutes*60))
					return 503
				}
				return 0
			}
			runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
			start := time.Now()
			clock := llmtest.Clock{Now: start}
			runtime.Responses.now = func() time.Time { return clock.Now }
			sample := func(minute int) error {
				clock.Now = start.Add(time.Duration(minute) * time.Minute)
				ctx, cancel := context.WithTimeout(test.Context(), time.Second)
				defer cancel()
				return sampleResponses(ctx, runtime, "direct-aggregate", "turn")
			}
			require.Error(test, sample(0))
			require.Error(test, sample(minutes-1))
			require.Equal(test, [3]int{1, 0, 0}, server.Counts())
			if minutes == 2 {
				require.NoError(test, sample(2))
				require.Equal(test, [3]int{1, 0, 1}, server.Counts())
			}
			require.NoError(test, sample(max(5, minutes)))
			require.Equal(test, 2, server.Counts()[0])
			require.Equal(test, 1, server.Counts()[1])
		})
	}
}

func TestResponsesGatewayKeyScope(test *testing.T) {
	server := llmtest.NewResponses(test, nil)
	server.Handshake = func(index int, headers http.Header) int {
		if index == 1 {
			return 426
		}
		return 0
	}
	runtime := responsesRuntime(test, server, "gateway-aggregate", fullResponsesConfig())
	provider, err := runtime.GetProvider("p")
	require.NoError(test, err)
	gateway := provider.(*GatewayClient)
	selected, err := gateway.resourceManager.SelectResource(RetryInfo{})
	require.NoError(test, err)
	for _, key := range []string{"first", "second", "first", "second"} {
		selected.KeyID = key
		request := &LLMRequest{Provider: "p", Stream: true, Model: "gpt-test", Session: SessionContext{ThreadID: "thread", TurnID: "turn"}, Messages: llmtest.History(0), Metadata: map[string]any{"prompt_cache_key": "key"}}
		require.NoError(test, runSample(test.Context(), runtime, "gateway-aggregate", request))
	}
	require.Equal(test, [3]int{3, 2, 2}, server.Counts())
	for _, frame := range server.Frames() {
		require.Equal(test, frame.Header.Get("Session-Id"), frame.Body["prompt_cache_key"])
		require.Contains(test, frame.Header.Get("Session-Id"), "gw_")
	}
}

func TestResponsesGatewayCredentialRefresh(test *testing.T) {
	for _, path := range []string{"gateway-aggregate", "gateway-stream"} {
		test.Run(path, func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			server.Handshake = func(index int, headers http.Header) int {
				if index == 1 {
					return 401
				}
				return 0
			}
			runtime := responsesRuntime(test, server, path, fullResponsesConfig())
			provider, err := runtime.GetProvider("p")
			require.NoError(test, err)
			gateway := provider.(*GatewayClient)
			selected, err := gateway.resourceManager.SelectResource(RetryInfo{})
			require.NoError(test, err)
			next := *selected
			next.KeyID = "other"
			next.KeyValue = "replacement"
			gateway.resourceManager = &gatewaySequenceResourceManager{selected: []*SelectedResource{selected, &next}}
			require.NoError(test, sampleResponses(test.Context(), runtime, path, "turn"))
			require.Equal(test, [3]int{2, 1, 0}, server.Counts())
		})
	}
}

func TestResponsesOutboundLimit(test *testing.T) {
	for _, limit := range []string{"0", "-1", "bad"} {
		test.Run(limit, func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			server.Handshake = func(index int, headers http.Header) int {
				headers.Set("X-Codex-Websocket-Max-Message-Bytes", limit)
				return 0
			}
			runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
			for range 2 {
				require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
			}
			if limit == "0" {
				require.Equal(test, [3]int{1, 0, 2}, server.Counts())
			} else {
				require.Equal(test, [3]int{1, 2, 0}, server.Counts())
			}
		})
	}
}

func TestResponsesProtocol(test *testing.T) {
	for _, kind := range []string{"limit", "too-large", "late-1009", "binary", "bad-type", "invalid", "conflict", "late-created", "stray-ack", "timeout", "pretty", "done", "response.done", "response.cancelled", "response.canceled", "response.failed", "response.incomplete", "error"} {
		test.Run(kind, func(test *testing.T) {
			server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
				switch kind {
				case "timeout":
					return true
				case "binary":
					return conn.WriteMessage(websocket.BinaryMessage, llmtest.Completed(index)) == nil
				case "bad-type":
					return conn.WriteJSON(map[string]string{"type": "response.completed\ndata:"}) == nil
				case "invalid":
					return conn.WriteMessage(websocket.TextMessage, []byte("[DONE]")) == nil
				case "late-created":
					conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_text.delta","delta":"out"}`))
					conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"response_1"}}`))
					return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
				case "stray-ack":
					conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.interrupt.accepted","response_id":"response_1"}`))
					return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
				case "conflict", "late-1009":
					conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"other"}}`))
					if kind == "conflict" {
						return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
					}
					fallthrough
				case "too-large":
					conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1009, ""), time.Now().Add(time.Second))
					return false
				case "limit":
					if index == 1 {
						return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","error":{"code":"websocket_connection_limit_reached"}}`)) == nil
					}
					return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
				}
				return writeTerminalFixture(conn, index, kind)
			})
			checkTerminalFixture(test, server, kind)
		})
	}
}
