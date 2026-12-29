package llm

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

type blockedCreateConn struct {
	net.Conn
	blocked  net.Conn
	writing  chan struct{}
	upgraded bool
}

func (conn *blockedCreateConn) Write(data []byte) (int, error) {
	if !conn.upgraded {
		conn.upgraded = true
		return conn.Conn.Write(data)
	}
	close(conn.writing)
	return conn.blocked.Write(data)
}

func (conn *blockedCreateConn) SetWriteDeadline(deadline time.Time) error {
	return conn.blocked.SetWriteDeadline(deadline)
}

func (conn *blockedCreateConn) Close() error {
	conn.blocked.Close()
	return conn.Conn.Close()
}

func TestResponsesBlockedWrite(test *testing.T) {
	for _, mode := range []string{"cancel", "timeout"} {
		test.Run(mode, func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			config := fullResponsesConfig()
			if mode == "timeout" {
				config.Websocket.StreamIdleTimeout = 100 * time.Millisecond
			}
			runtime := responsesRuntime(test, server, "direct-aggregate", config)
			writing := make(chan struct{})
			writer, reader := net.Pipe()
			defer reader.Close()
			ctx, cancel := context.WithTimeout(test.Context(), 4*time.Second)
			defer cancel()
			ctx = context.WithValue(ctx, codexDialKey{}, func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := new(net.Dialer).DialContext(ctx, network, address)
				return &blockedCreateConn{Conn: conn, blocked: writer, writing: writing}, err
			})
			result := make(chan error, 1)
			go func() { result <- sampleResponses(ctx, runtime, "direct-aggregate", "turn") }()
			select {
			case <-writing:
			case <-time.After(2 * time.Second):
				test.Fatal("create not attempted")
			}
			if mode == "cancel" {
				cancel()
			}
			select {
			case err := <-result:
				require.True(test, ReplayBlocked(err), "%v", err)
				var outcome *AttemptOutcome
				require.ErrorAs(test, err, &outcome)
				require.Equal(test, "write", outcome.Stage)
				if mode == "cancel" {
					require.Equal(test, ReplayCancelled, outcome.Safety)
				} else {
					require.Equal(test, ReplayWriteUnknown, outcome.Safety)
				}
			case <-time.After(time.Second):
				test.Fatal("blocked write did not stop")
			}
			require.Equal(test, [3]int{1, 0, 0}, server.Counts())
			require.Zero(test, runtime.Responses.ActiveConnections())
		})
	}
}

func TestResponsesHeartbeatDeadline(test *testing.T) {
	var pings atomic.Int32
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		for range 100 {
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) != nil {
				return false
			}
			pings.Add(1)
			time.Sleep(15 * time.Millisecond)
		}
		return false
	})
	config := fullResponsesConfig()
	config.Websocket.StreamIdleTimeout = 200 * time.Millisecond
	runtime := responsesRuntime(test, server, "gateway-aggregate", config)
	err := sampleResponses(test.Context(), runtime, "gateway-aggregate", "turn")
	require.ErrorIs(test, err, ErrStreamIdleTimeout)
	require.True(test, ReplayBlocked(err))
	require.Greater(test, pings.Load(), int32(1))
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
}
