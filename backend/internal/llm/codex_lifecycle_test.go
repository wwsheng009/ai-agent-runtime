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

func TestResponsesIsolationAndEviction(test *testing.T) {
	server := llmtest.NewResponses(test, nil)
	runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	other := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	provider, err := runtime.GetProvider("p")
	require.NoError(test, err)
	direct := provider.(*ProviderWrapper)
	sample := func(owner *LLMRuntime, thread string) {
		req := &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true, Session: SessionContext{RootID: "root", ThreadID: thread, TurnID: "turn"}, Messages: llmtest.History(0)}
		require.NoError(test, runSample(test.Context(), owner, "direct-aggregate", req))
	}
	runtime.Responses.capacity = 2
	for _, thread := range []string{"root", "child", "root", "fork", "child"} {
		sample(runtime, thread)
	}
	require.Equal(test, [3]int{4, 5, 0}, server.Counts())
	sample(other, "child")
	for _, key := range []string{"key-b", "test"} {
		direct.config.APIKey = key
		sample(runtime, "child")
	}
	direct.config.Headers = map[string]string{"X-Account": "changed"}
	sample(runtime, "child")
	runtime.Responses.CloseThread("child")
	sample(runtime, "child")
	require.NoError(test, runtime.ReplaceProviderRegistration("p", provider))
	sample(runtime, "child")
	require.Equal(test, [3]int{10, 11, 0}, server.Counts())
	runtime.Responses.ttl = 20 * time.Millisecond
	sample(runtime, "child")
	require.Eventually(test, func() bool {
		runtime.Responses.mu.Lock()
		defer runtime.Responses.mu.Unlock()
		return runtime.Responses.used == 0
	}, time.Second, time.Millisecond)
	sample(runtime, "child")
	require.Equal(test, [3]int{11, 13, 0}, server.Counts())
	runtime.Responses.Close()
	require.Error(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{11, 13, 0}, server.Counts())
}

func TestResponsesEvictionWithCoarseClock(t *testing.T) {
	server := llmtest.NewResponses(t, llmtest.ToolThenText)
	rt := responsesRuntime(t, server, "direct-stream", incrementalConfig())
	rt.Responses.capacity = 2
	tick := time.Now()
	rt.Responses.now = func() time.Time { return tick }
	var reasons []string
	ctx := WithHTTPDebugReporter(t.Context(), func(e HTTPDebugEvent) {
		if e.TransportEvent == "attempt" {
			reasons = append(reasons, e.TransportReason)
		}
	})
	sample := func(id string, step int) {
		req := continuationRequest(step)
		req.Session.ThreadID = id
		require.NoError(t, runSample(ctx, rt, "direct-stream", req))
	}
	sample("main", 0)
	sample("child", 0)
	sample("main", 1) // Both idle timestamps are identical. Child is older.
	sample("fork", 0)
	sample("main", 2)
	sample("child", 0)
	frames := server.Frames()
	require.Equal(t, [3]int{4, 6, 0}, server.Counts())
	require.Equal(t, frames[0].Connection, frames[4].Connection)
	require.Equal(t, "response_3", frames[4].Body["previous_response_id"])
	require.NotContains(t, frames[5].Body, "previous_response_id")
	require.Equal(t, []string{"initial", "initial", "initial", "capacity_evicted"}, reasons)
}

func TestResponsesIdleAndRollback(test *testing.T) {
	pong := make(chan string, 1)
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			conn.SetPongHandler(func(value string) error { pong <- value; return nil })
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	provider, err := runtime.GetProvider("p")
	require.NoError(test, err)
	config := &provider.(*ProviderWrapper).config.Codex
	sample := func() { require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn")) }
	sample()
	require.NoError(test, server.Ping())
	select {
	case value := <-pong:
		require.Equal(test, "probe", value)
	case <-time.After(time.Second):
		test.Fatal("missing pong")
	}
	sample()
	require.Equal(test, [3]int{1, 2, 0}, server.Counts())
	disabled := false
	config.SupportsWebsockets = &disabled
	sample()
	require.Equal(test, [3]int{1, 2, 1}, server.Counts())
	*config = fullResponsesConfig()
	sample()
	require.Equal(test, [3]int{2, 3, 1}, server.Counts())
	config.Websocket.Reuse = &disabled
	sample()
	sample()
	require.Equal(test, [3]int{4, 5, 1}, server.Counts())
}

func TestResponsesSlowConsumer(test *testing.T) {
	resume := make(chan struct{})
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index > 1 {
			return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
		}
		conn.WriteJSON(map[string]string{"type": "response.output_text.delta", "delta": "partial"})
		select {
		case <-resume:
		case <-time.After(3 * time.Second):
			return false
		}
		for range maxCodexQueueEvents + 1 {
			if conn.WriteJSON(map[string]string{"type": "response.output_text.delta", "delta": "x"}) != nil {
				return false
			}
		}
		return true
	})
	runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	var closed HTTPDebugEvent
	ctx := WithHTTPDebugReporter(test.Context(), func(event HTTPDebugEvent) {
		if event.TransportEvent == "closed" {
			closed = event
		}
	})
	ctx = runtime.Responses.ChatContext(ctx, SessionContext{ThreadID: "thread", TurnID: "turn"}, false)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
	require.NoError(test, err)
	route := codexWebSocketRoute{provider: "p", client: server.Client()}
	config := fullResponsesConfig()
	config.Websocket.StreamIdleTimeout = 500 * time.Millisecond
	response, err := route.tryWebSocket(req, []byte(`{"stream":true}`), config, nil, time.Second)
	require.NoError(test, err)
	defer AbortCodexResponse(response)
	stream := response.Body.(*codexWebSocketStream)
	close(resume)
	select {
	case <-stream.done:
	case <-time.After(4 * time.Second):
		test.Fatal("queue overflow left the pipe writer blocked")
	}
	err = stream.Finish(nil)
	require.True(test, ReplayBlocked(err), "%v", err)
	require.EqualError(test, err, "codex websocket read: queue_overflow (business_output, status 0, close 0)")
	require.ErrorIs(test, err, errCodexQueueOverflow)
	diag := DiagnoseFailure(err)
	require.False(test, diag.Retryable)
	require.Equal(test, "LOCAL_STREAM_QUEUE_OVERFLOW", diag.ErrorCode)
	require.Contains(test, diag.NextAction, "HTTP/SSE")
	require.Equal(test, "queue_overflow", closed.TransportReason)
	require.NotNil(test, closed.TransportQueue)
	require.Equal(test, "events", closed.TransportQueue.Limit)
	require.Equal(test, maxCodexQueueEvents, closed.TransportQueue.Depth)
	require.Equal(test, int64(maxCodexQueueEvents*closed.TransportQueue.PendingBytes), closed.TransportQueue.Bytes)
	require.GreaterOrEqual(test, closed.TransportQueue.WaitMS, config.Websocket.StreamIdleTimeout.Milliseconds())
	require.Zero(test, stream.inbox.bytes.Load())
	require.Zero(test, runtime.Responses.ActiveConnections())
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "next"))
	require.Equal(test, [3]int{2, 2, 0}, server.Counts())
}

func TestResponsesBusyShutdown(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool { return true })
	runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	ctx, cancel := context.WithTimeout(test.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 9)
	sample := func() { result <- sampleResponses(ctx, runtime, "direct-aggregate", "turn") }
	go sample()
	require.Eventually(test, func() bool { return server.Counts() == [3]int{1, 1, 0} }, time.Second, time.Millisecond)
	for range 8 {
		go sample()
	}
	require.Eventually(test, func() bool {
		runtime.Responses.mu.Lock()
		defer runtime.Responses.mu.Unlock()
		return runtime.Responses.threads["thread"].waiting == 8
	}, time.Second, time.Millisecond)
	err := sampleResponses(ctx, runtime, "direct-aggregate", "turn")
	require.ErrorContains(test, err, "queue_full")
	runtime.Responses.Close()
	for range 9 {
		require.Error(test, <-result)
	}
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
	require.Zero(test, runtime.Responses.used)
	require.Empty(test, runtime.Responses.threads)
}

func TestResponsesCancelQueue(test *testing.T) {
	for _, terminal := range []string{"response.cancelled", "response.canceled", "response.completed"} {
		for _, order := range []string{"ack-first", "terminal-first"} {
			test.Run(terminal+"/"+order, func(test *testing.T) {
				checkResponsesCancelQueue(test, terminal, order)
			})
		}
	}
}

// A server write can finish before the client's response.create write returns.
// Cancelling during that write correctly retires the socket without interrupting.
// These cases exercise cancellation after the client has accepted the response ID.
func startInterruptibleResponse(t *testing.T, ctx context.Context, runtime *LLMRuntime) <-chan error {
	t.Helper()
	created := make(chan struct{}, 1)
	ctx = WithHTTPDebugReporter(ctx, func(e HTTPDebugEvent) {
		if e.TransportEvent == "read" && e.TransportEventName == "response.created" && e.HasResponseID {
			created <- struct{}{}
		}
	})
	result := make(chan error, 1)
	go func() { result <- sampleResponses(ctx, runtime, "direct-aggregate", "turn") }()
	select {
	case <-created:
	case err := <-result:
		t.Fatalf("request ended before response.created: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("client did not receive response.created with an ID")
	}
	return result
}

func checkResponsesCancelQueue(test *testing.T, terminal, order string) {
	received := make(chan map[string]any, 1)
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index > 1 {
			return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
		}
		conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"first"}}`))
		var interrupt map[string]any
		if conn.ReadJSON(&interrupt) != nil {
			return false
		}
		received <- interrupt
		ack := []byte(`{"type":"response.interrupt.accepted","response_id":"first"}`)
		end := []byte(`{"type":"` + terminal + `","response":{"id":"first","usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`)
		if order == "ack-first" {
			return conn.WriteMessage(websocket.TextMessage, ack) == nil && conn.WriteMessage(websocket.TextMessage, end) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, end) == nil && conn.WriteMessage(websocket.TextMessage, ack) == nil
	})
	runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	tracker := NewAttemptUsageTracker()
	ctx, cancel := context.WithCancel(WithAttemptUsageTracker(test.Context(), tracker))
	defer cancel()
	result := startInterruptibleResponse(test, ctx, runtime)
	wait, stop := context.WithTimeout(test.Context(), 50*time.Millisecond)
	defer stop()
	require.Error(test, sampleResponses(wait, runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
	cancel()
	require.Error(test, <-result)
	select {
	case msg := <-received:
		require.Equal(test, "response.interrupt", msg["type"])
		require.Equal(test, "first", msg["response_id"])
	case <-time.After(time.Second):
		test.Fatal("missing interrupt")
	}
	require.Equal(test, 1, tracker.Attempts())
	require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "next"))
	require.Equal(test, [3]int{1, 2, 0}, server.Counts())
}

func TestResponsesIncompleteCancelRetires(test *testing.T) {
	for _, kind := range []string{"wrong-id", "only-ack", "only-terminal", "failed", "incomplete", "refused", "duplicate-ack"} {
		test.Run(kind, func(test *testing.T) {
			received := make(chan bool, 1)
			server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
				if index > 1 {
					return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
				}
				conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"first"}}`))
				var interrupt map[string]any
				if conn.ReadJSON(&interrupt) != nil {
					return false
				}
				received <- interrupt["type"] == "response.interrupt" && interrupt["response_id"] == "first"
				if kind == "only-terminal" {
					return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"first"}}`)) == nil
				}
				if kind == "refused" {
					return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.interrupt.failed","response_id":"first"}`)) == nil
				}
				ack := []byte(`{"type":"response.interrupt.accepted","response_id":"first"}`)
				conn.WriteMessage(websocket.TextMessage, ack)
				switch kind {
				case "wrong-id":
					conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancelled","response":{"id":"wrong"}}`))
				case "duplicate-ack":
					conn.WriteMessage(websocket.TextMessage, ack)
				case "failed":
					conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.failed","response":{"id":"first"}}`))
				case "incomplete":
					conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.incomplete","response":{"id":"first"}}`))
				}
				return true
			})
			runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
			ctx, cancel := context.WithCancel(test.Context())
			defer cancel()
			result := startInterruptibleResponse(test, ctx, runtime)
			cancel()
			require.Error(test, <-result)
			select {
			case ok := <-received:
				require.True(test, ok)
			case <-time.After(time.Second):
				test.Fatal("missing interrupt")
			}
			require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "next"))
			require.Equal(test, [3]int{2, 2, 0}, server.Counts())
		})
	}
}

func TestResponsesReloadInFlight(test *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			close(started)
			select {
			case <-resume:
			case <-time.After(2 * time.Second):
				return false
			}
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	runtime := responsesRuntime(test, server, "direct-aggregate", fullResponsesConfig())
	provider, err := runtime.GetProvider("p")
	require.NoError(test, err)
	ctx := new(CodexTurnState).WithContext(test.Context())
	result := make(chan error, 1)
	go func() { result <- sampleResponses(ctx, runtime, "direct-aggregate", "turn") }()
	select {
	case <-started:
	case <-time.After(time.Second):
		test.Fatal("missing create")
	}
	require.NoError(test, runtime.ReplaceProviderRegistration("p", provider))
	close(resume)
	require.NoError(test, <-result)
	require.NoError(test, sampleResponses(ctx, runtime, "direct-aggregate", "turn"))
	require.Equal(test, [3]int{2, 2, 0}, server.Counts())
}
