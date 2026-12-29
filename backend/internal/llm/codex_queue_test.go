package llm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

func waitForCodexBackpressure(t *testing.T, shared *codexSharedConnection) {
	t.Helper()
	require.Eventually(t, func() bool {
		shared.mu.Lock()
		defer shared.mu.Unlock()
		return shared.current != nil && shared.current.waiting
	}, 3*time.Second, time.Millisecond)
}

func TestCodexQueueByteLimit(t *testing.T) {
	// Reuse a backing slice to exercise the actual accounting threshold.
	block := make([]byte, maxCodexFrameBytes/2)
	for _, mode := range []string{"resume", "expire", "detach", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			shared := &codexSharedConnection{done: make(chan struct{})}
			inbox := shared.attach(time.Minute)
			require.Equal(t, maxCodexQueueWait, inbox.maxWait)
			if mode == "expire" {
				inbox.maxWait = 25 * time.Millisecond
			}
			require.True(t, shared.enqueue(block))
			require.True(t, shared.enqueue(block))
			result := make(chan bool, 1)
			go func() { result <- shared.enqueue([]byte("next")) }()
			if mode != "expire" {
				waitForCodexBackpressure(t, shared)
				require.Equal(t, int64(maxCodexFrameBytes), inbox.bytes.Load())
			}
			switch mode {
			case "resume":
				inbox.consume(<-inbox.events)
			case "detach":
				require.False(t, shared.detach("first"))
			case "shutdown":
				close(shared.done)
			}
			select {
			case accepted := <-result:
				require.Equal(t, mode == "resume", accepted)
			case <-time.After(time.Second):
				t.Fatal("reader remained blocked")
			}
			switch mode {
			case "resume":
				require.Equal(t, int64(len(block)+4), inbox.bytes.Load())
				inbox.consume(<-inbox.events)
				require.Equal(t, "next", string(inbox.consume(<-inbox.events)))
				require.Zero(t, inbox.bytes.Load())
				require.Equal(t, "bytes", shared.queueStats(inbox).Limit)
			case "expire":
				require.ErrorIs(t, shared.readError(), errCodexQueueOverflow)
				q := shared.queueStats(inbox)
				require.NotNil(t, q)
				require.Equal(t, "bytes", q.Limit)
				require.Equal(t, 2, q.Depth)
				require.Equal(t, int64(maxCodexFrameBytes), q.Bytes)
				require.Equal(t, 4, q.PendingBytes)
				require.GreaterOrEqual(t, q.WaitMS, inbox.maxWait.Milliseconds())
			default:
				require.NoError(t, shared.readError())
			}
			shared.detach("first")
			require.Zero(t, inbox.bytes.Load())
		})
	}
}

func TestResponsesCancelBackpressure(t *testing.T) {
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
		for range maxCodexQueueEvents + 2 {
			if conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_text.delta","delta":"x"}`)) != nil {
				return false
			}
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	rt := responsesRuntime(t, server, "direct-aggregate", fullResponsesConfig())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	chat := rt.Responses.ChatContext(ctx, SessionContext{ThreadID: "thread", TurnID: "turn"}, false)
	req, err := http.NewRequestWithContext(chat, http.MethodPost, server.URL, nil)
	require.NoError(t, err)
	route := codexWebSocketRoute{provider: "p", client: server.Client()}
	resp, err := route.tryWebSocket(req, []byte(`{"stream":true}`), fullResponsesConfig(), nil, time.Second)
	require.NoError(t, err)
	defer AbortCodexResponse(resp)
	stream := resp.Body.(*codexWebSocketStream)
	waitForCodexBackpressure(t, stream.shared)
	cancel()
	select {
	case <-stream.done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation waited for queue timeout")
	}
	err = stream.Finish(nil)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, ReplayBlocked(err))
	require.Zero(t, stream.inbox.bytes.Load())
	rt.Responses.CloseThread("thread")
	select {
	case <-stream.shared.readerDone:
	case <-time.After(time.Second):
		t.Fatal("socket reader leaked after cancellation")
	}
	require.Zero(t, rt.Responses.ActiveConnections())
	require.Equal(t, [3]int{1, 1, 0}, server.Counts())
}

// Pause the SSE reader across a burst larger than the old queue, then across
// a whole long answer. Both cases must preserve order and the next response.
func TestResponsesBurstBackpressure(t *testing.T) {
	for _, count := range []int{321, 4142} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var want bytes.Buffer
			frames := make([][]byte, count)
			for i := range frames {
				frames[i] = []byte(fmt.Sprintf(`{"type":"response.output_text.delta","delta":"%d"}`, i))
				fmt.Fprintf(&want, "event: response.output_text.delta\ndata: %s\n\n", frames[i])
			}
			fmt.Fprintf(&want, "event: response.completed\ndata: %s\n\n", llmtest.Completed(1))
			pong := make(chan string, 1)
			server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
				if index == 1 {
					conn.SetPongHandler(func(value string) error { pong <- value; return nil })
					for _, frame := range frames {
						if conn.WriteMessage(websocket.TextMessage, frame) != nil {
							return false
						}
					}
					if conn.WriteControl(websocket.PingMessage, []byte("burst"), time.Now().Add(time.Second)) != nil {
						return false
					}
				}
				return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
			})
			rt := responsesRuntime(t, server, "direct-aggregate", fullResponsesConfig())
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			var completed HTTPDebugEvent
			open := func(turn string) *codexWebSocketStream {
				chat := rt.Responses.ChatContext(ctx, SessionContext{ThreadID: "thread", TurnID: turn}, false)
				chat = WithHTTPDebugReporter(chat, func(e HTTPDebugEvent) {
					if e.TransportEvent == "completed" {
						completed = e
					}
				})
				req, err := http.NewRequestWithContext(chat, http.MethodPost, server.URL, nil)
				require.NoError(t, err)
				route := codexWebSocketRoute{provider: "p", client: server.Client()}
				resp, err := route.tryWebSocket(req, []byte(`{"stream":true}`), fullResponsesConfig(), nil, time.Second)
				require.NoError(t, err)
				t.Cleanup(func() { AbortCodexResponse(resp) })
				return resp.Body.(*codexWebSocketStream)
			}
			stream := open("first")
			expectPong := func() {
				select {
				case value := <-pong:
					require.Equal(t, "burst", value)
				case <-time.After(3 * time.Second):
					t.Fatal("missing pong")
				}
			}
			if count > maxCodexQueueEvents {
				waitForCodexBackpressure(t, stream.shared)
			} else {
				expectPong()
			}
			got, err := io.ReadAll(stream)
			require.NoError(t, err)
			require.NoError(t, stream.Finish(nil))
			require.True(t, bytes.Equal(want.Bytes(), got), "lost or reordered events")
			require.Zero(t, stream.inbox.bytes.Load())
			require.Equal(t, count+1, completed.TransportFrameCount)
			if count > maxCodexQueueEvents {
				expectPong()
				require.NotNil(t, completed.TransportQueue)
				require.Equal(t, "events", completed.TransportQueue.Limit)
			} else {
				require.Nil(t, completed.TransportQueue)
			}
			next := open("next")
			_, err = io.Copy(io.Discard, next)
			require.NoError(t, err)
			require.NoError(t, next.Finish(nil))
			require.Equal(t, [3]int{1, 2, 0}, server.Counts())
		})
	}
}
