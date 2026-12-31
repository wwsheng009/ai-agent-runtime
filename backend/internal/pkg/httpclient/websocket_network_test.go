package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestWebSocketProxyRoute(t *testing.T) {
	const proxyURL = "http://user:private@proxy.invalid:8080"
	for _, key := range []string{"https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY"} {
		t.Setenv(key, "")
	}
	explicit := &agentconfig.ProxyConfig{Enabled: true, HTTPS: proxyURL}
	for _, tc := range []struct {
		name, env, bypass string
		cfg               *agentconfig.ProxyConfig
		want, target      string
	}{
		{"direct", "", "", nil, "direct", "service.invalid:443"},
		{"environment", proxyURL, "", nil, "environment", "proxy.invalid:8080"},
		{"NO_PROXY", proxyURL, "service.invalid:443", nil, "bypass", "service.invalid:443"},
		{"explicit", "", "", explicit, "explicit", "proxy.invalid:8080"},
		{"config bypass", "", "", &agentconfig.ProxyConfig{Enabled: true, HTTPS: proxyURL, NoProxy: ".invalid"}, "bypass", "service.invalid:443"},
		{"disabled", proxyURL, "", &agentconfig.ProxyConfig{HTTPS: proxyURL}, "direct", "service.invalid:443"},
		{"invalid", "", "", &agentconfig.ProxyConfig{Enabled: true, HTTPS: "http://%zz"}, "unknown", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", tc.env)
			t.Setenv("NO_PROXY", tc.bypass)
			dialer, err := ProviderWebSocketDialer(nil, tc.cfg, time.Second)
			require.NoError(t, err)
			var target string
			dialer.NetDialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
				target = addr
				return nil, errors.New("stop before network")
			}
			_, _, trace, err := DialWebSocketWithRoute(t.Context(), dialer, "wss://service.invalid", nil)
			require.Error(t, err)
			require.Equal(t, tc.target, target)
			require.Equal(t, tc.want, string(trace.Route))
			require.Equal(t, tc.target == "", trace.ResolutionFailed)
		})
	}
}

func TestWebSocketInheritedProxyResolvedOnce(t *testing.T) {
	calls := 0
	transport := &http.Transport{
		Proxy: func(r *http.Request) (*url.URL, error) {
			calls++
			require.Equal(t, "https", r.URL.Scheme)
			switch calls {
			case 1:
				return url.Parse("http://proxy.invalid:8080")
			case 2:
				return nil, nil // opaque custom dialer; direct is not established
			default:
				return nil, errors.New("resolver failed")
			}
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("stop before network")
		},
	}
	client := &http.Client{Transport: WithDefaultUserAgent(transport)}
	dialer, err := ProviderWebSocketDialer(client, nil, time.Second)
	require.NoError(t, err)
	for i, want := range []string{"inherited", "unknown", "unknown"} {
		_, _, trace, err := DialWebSocketWithRoute(t.Context(), dialer, "wss://service.invalid", nil)
		require.Error(t, err)
		require.Equal(t, i+1, calls)
		require.Equal(t, want, string(trace.Route))
		require.Equal(t, i == 2, trace.ResolutionFailed)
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
