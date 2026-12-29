package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func TestProviderWebSocketDialPolicy(test *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	blocked := errors.New("dial policy denied")
	for _, bypass := range []string{"", "127.0.0.1"} {
		test.Run("no_proxy="+bypass, func(test *testing.T) {
			proxy := &agentconfig.ProxyConfig{Enabled: true, HTTP: server.URL, NoProxy: bypass}
			transport := &http.Transport{Proxy: ProxyFunc(proxy), DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, blocked
			}}
			client := &http.Client{Transport: WithDefaultUserAgent(transport)}
			_, err := client.Get(server.URL)
			require.ErrorIs(test, err, blocked)
			dialer, err := ProviderWebSocketDialer(client, proxy, time.Second)
			require.NoError(test, err)
			_, _, err = dialer.DialContext(test.Context(), NormalizeWebSocketURLScheme(server.URL), nil)
			require.ErrorIs(test, err, blocked)
		})
	}
}

func TestProviderWebSocketDualStack(test *testing.T) {
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, "localhost")
	require.NoError(test, err)
	var ipv4, ipv6 bool
	for _, addr := range addresses {
		require.True(test, addr.IP.IsLoopback())
		if addr.IP.To4() == nil {
			ipv6 = true
		} else {
			ipv4 = true
		}
	}
	if !ipv4 || !ipv6 {
		test.Skip("localhost does not resolve to both loopback families")
	}
	network, address := "tcp4", "127.0.0.1:0"
	if addresses[0].IP.To4() != nil {
		network, address = "tcp6", "[::1]:0"
	}
	listener, err := net.Listen(network, address)
	require.NoError(test, err)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		upgrader := websocket.Upgrader{}
		if conn, err := upgrader.Upgrade(writer, req, nil); err == nil {
			conn.Close()
		}
	}))
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	defer server.Close()
	var rejected, connected atomic.Bool
	dial := &net.Dialer{ControlContext: func(ctx context.Context, family, target string, raw syscall.RawConn) error {
		if family != network {
			rejected.Store(true)
			return errors.New("first address family unavailable")
		}
		connected.Store(true)
		return nil
	}}
	client := &http.Client{Transport: &http.Transport{DialContext: dial.DialContext}}
	dialer, err := ProviderWebSocketDialer(client, nil, 3*time.Second)
	require.NoError(test, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(test, err)
	conn, _, err := dialer.DialContext(ctx, "ws://localhost:"+port, nil)
	require.NoError(test, err)
	defer conn.Close()
	require.True(test, rejected.Load())
	require.True(test, connected.Load())
	test.Logf("localhost fallback reached %s", network)
}
