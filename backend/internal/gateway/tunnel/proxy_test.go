package tunnel_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/gateway/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/gateway/tunnel"
	"github.com/wwsheng009/ai-agent-runtime/internal/gateway/wire"
)

// startProxy exposes the tunnel's ServeProxy for a fixed node id so the test can
// exercise the full gateway → tunnel → agent → local-service path.
func startProxy(t *testing.T, server *tunnel.Server, nodeID string) *httptest.Server {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.ServeProxy(w, r, nodeID, r.URL.Path)
	}))
	t.Cleanup(proxy.Close)
	return proxy
}

func dialAgent(t *testing.T, server *tunnel.Server, nodeID, localBaseURL string) *agent.WSConnector {
	t.Helper()
	tunnelHTTP := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(tunnelHTTP.Close)

	connector := testConnector(nodeID)
	connector.Forward = agent.ForwardConfig{LocalBaseURL: localBaseURL}
	conn, err := connector.Dial(context.Background(), agent.Config{Enabled: true, URL: tunnelHTTP.URL, Token: "agw_x"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	waitFor(t, func() bool { _, ok := server.Registry().Get(nodeID); return ok })
	return connector
}

func TestProxyRoundTrip(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Local", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "hello from local")
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test", PublicBaseURL: "https://gw.example.com"})
	dialAgent(t, server, "node-e2e", upstream.URL)

	proxy := startProxy(t, server, "node-e2e")
	resp, err := http.Get(proxy.URL + "/hello?x=1")
	if err != nil {
		t.Fatalf("proxy get: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body=%s", resp.StatusCode, body)
	}
	if string(body) != "hello from local" {
		t.Fatalf("body = %q", body)
	}
	if resp.Header.Get("X-Local") != "yes" {
		t.Fatalf("missing forwarded header X-Local: %v", resp.Header)
	}
}

// A client disconnect must cancel the local request, not leave an idle SSE GET
// holding an upstream concurrency slot until the mount timeout.
func TestProxyClientDisconnectCancelsUpstream(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	dialAgent(t, server, "node-cancel", upstream.URL)
	proxy := startProxy(t, server, "node-cancel")

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/mcp", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request did not start")
	}
	cancel()

	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("client disconnect did not cancel the upstream request")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("proxied request did not return after cancellation")
	}
}

func TestProxyForwardsPostBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, r.Method+":"+string(body))
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	dialAgent(t, server, "node-post", upstream.URL)

	proxy := startProxy(t, server, "node-post")
	resp, err := http.Post(proxy.URL+"/echo", "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("proxy post: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "POST:payload" {
		t.Fatalf("body = %q, want POST:payload", body)
	}
}

func TestProxyNodeOffline(t *testing.T) {
	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	proxy := startProxy(t, server, "missing-node")
	resp, err := http.Get(proxy.URL + "/anything")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
}

func TestProxyForwardsPrefixHeader(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Prefix", r.Header.Get("X-Forwarded-Prefix"))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	dialAgent(t, server, "node-prefix", upstream.URL)

	proxy := startProxy(t, server, "node-prefix")
	resp, err := http.Get(proxy.URL + "/x")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("X-Seen-Prefix"); got != "/n/node-prefix" {
		t.Fatalf("upstream saw X-Forwarded-Prefix = %q, want /n/node-prefix", got)
	}
}

func TestProxyStripsNodeLocalAccessTokenHeader(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Access-Token", r.Header.Get("X-AICLI-Access-Token"))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	dialAgent(t, server, "node-access-token", upstream.URL)

	proxy := startProxy(t, server, "node-access-token")
	req, err := http.NewRequest(http.MethodGet, proxy.URL+"/x", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-AICLI-Access-Token", "caller-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("X-Seen-Access-Token"); got != "" {
		t.Fatalf("caller X-AICLI-Access-Token reached upstream: %q", got)
	}
}

func testRegisterFunc(nodeID string) func() wire.Register {
	return func() wire.Register {
		return wire.Register{NodeID: nodeID, Kind: "aicli", DeviceName: "laptop", Routes: []string{"/"}}
	}
}

func TestProxyRouteNotAllowed(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "should not reach")
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	tunnelHTTP := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(tunnelHTTP.Close)

	connector := testConnector("node-routes")
	connector.Register = func() wire.Register {
		return wire.Register{NodeID: "node-routes", Kind: "aicli", Routes: []string{"/web"}}
	}
	connector.Forward = agent.ForwardConfig{LocalBaseURL: upstream.URL}
	conn, err := connector.Dial(context.Background(), agent.Config{Enabled: true, URL: tunnelHTTP.URL, Token: "agw_x"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	waitFor(t, func() bool { _, ok := server.Registry().Get("node-routes"); return ok })

	proxy := startProxy(t, server, "node-routes")
	resp, err := http.Get(proxy.URL + "/api/runtime/secret")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

// ServeProxyPinned is for gateway-selected read-only views (the console
// connector aggregation). It must reach a fixed path even when the node did not
// advertise it, while the general ServeProxy path stays fail-closed.
func TestProxyPinnedBypassesRouteAllowlist(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/connectors" {
			t.Errorf("pinned target path = %q, want /api/connectors", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "pinned connector view")
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	tunnelHTTP := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(tunnelHTTP.Close)

	connector := testConnector("node-pinned")
	connector.Register = func() wire.Register {
		return wire.Register{NodeID: "node-pinned", Kind: "aicli", Routes: []string{"/web"}}
	}
	connector.Forward = agent.ForwardConfig{LocalBaseURL: upstream.URL}
	conn, err := connector.Dial(context.Background(), agent.Config{Enabled: true, URL: tunnelHTTP.URL, Token: "agw_x"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	waitFor(t, func() bool { _, ok := server.Registry().Get("node-pinned"); return ok })

	pinned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.ServeProxyPinned(w, r, "node-pinned", "/api/connectors")
	}))
	t.Cleanup(pinned.Close)
	resp, err := http.Get(pinned.URL + "/proxy-path-is-ignored")
	if err != nil {
		t.Fatalf("pinned get: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "pinned connector view" {
		t.Fatalf("pinned status/body = %d/%q", resp.StatusCode, body)
	}

	// POST with no body is used by connector handoff. A nil http.Request.Body
	// must be treated as empty instead of panicking in LimitedReader.Read.
	postReq, err := http.NewRequest(http.MethodPost, pinned.URL+"/proxy-path-is-ignored", nil)
	if err != nil {
		t.Fatalf("new post: %v", err)
	}
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatalf("pinned post: %v", err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("pinned post status = %d, want 200", postResp.StatusCode)
	}

	normal := startProxy(t, server, "node-pinned")
	resp2, err := http.Get(normal.URL + "/api/connectors")
	if err != nil {
		t.Fatalf("normal get: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("normal proxy status = %d, want 403 (allowlist remains fail-closed)", resp2.StatusCode)
	}
}

func TestProxyEmptyRoutesDenied(t *testing.T) {
	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	tunnelHTTP := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(tunnelHTTP.Close)

	connector := testConnector("node-noroute")
	connector.Register = func() wire.Register {
		return wire.Register{NodeID: "node-noroute", Kind: "aicli"}
	}
	conn, err := connector.Dial(context.Background(), agent.Config{Enabled: true, URL: tunnelHTTP.URL, Token: "agw_x"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	waitFor(t, func() bool { _, ok := server.Registry().Get("node-noroute"); return ok })

	proxy := startProxy(t, server, "node-noroute")
	resp, err := http.Get(proxy.URL + "/anything")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (empty allowlist is fail-closed)", resp.StatusCode)
	}
}

// An agent that never recorded a local Web origin resets the stream with
// no_local_base; the gateway surfaces an actionable message instead of the
// protocol-internal one (older agents can still answer this way).
func TestProxyNoLocalBaseMessage(t *testing.T) {
	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	dialAgent(t, server, "node-noweb", "")

	proxy := startProxy(t, server, "node-noweb")
	resp, err := http.Get(proxy.URL + "/web/")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "no local web service") {
		t.Fatalf("body = %q, want the translated no-local-web-service message", body)
	}
	if strings.Contains(string(body), "no local base url") {
		t.Fatalf("body = %q, must not leak the protocol-internal message", body)
	}
}

// TestProxyThroughControllerForward validates that the controller's
// ForwardProvider wiring (SetForward before dial) reaches the local service.
func TestProxyThroughControllerForward(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "via controller")
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	tunnelHTTP := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(tunnelHTTP.Close)

	controller := agent.NewController(agent.Config{Enabled: true, URL: tunnelHTTP.URL, Token: "agw_x"}, testRegisterFunc("node-ctl"))
	controller.SetForward(agent.ForwardConfig{LocalBaseURL: upstream.URL})
	if err := controller.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = controller.Disconnect(context.Background()) })
	waitFor(t, func() bool { _, ok := server.Registry().Get("node-ctl"); return ok })

	proxy := startProxy(t, server, "node-ctl")
	resp, err := http.Get(proxy.URL + "/x")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "via controller" {
		t.Fatalf("body = %q, want via controller", body)
	}
}

func TestSessionUpdateReconcile(t *testing.T) {
	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	tunnelHTTP := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(tunnelHTTP.Close)

	controller := agent.NewController(agent.Config{Enabled: true, URL: tunnelHTTP.URL, Token: "agw_x"}, testRegisterFunc("node-sess"))
	if err := controller.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = controller.Disconnect(context.Background()) })
	waitFor(t, func() bool { _, ok := server.Registry().Get("node-sess"); return ok })

	controller.UpdateSessions([]wire.SessionSummary{
		{SessionID: "s1", Title: "one"},
		{SessionID: "s2", Title: "two"},
	})
	waitFor(t, func() bool {
		node, ok := server.Registry().Get("node-sess")
		return ok && len(node.Sessions) == 2
	})
}

// TestProxyLargeResponse exercises response flow control: the body exceeds the
// per-stream window, so the agent must wait for WINDOW_UPDATE credit from the
// gateway as it drains the stream.
func TestProxyLargeResponse(t *testing.T) {
	const size = 2 << 20 // 2 MiB > the 1 MiB flow-control window
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		chunk := make([]byte, 64*1024)
		for i := range chunk {
			chunk[i] = byte(i)
		}
		written := 0
		for written < size {
			n := len(chunk)
			if size-written < n {
				n = size - written
			}
			if _, err := w.Write(chunk[:n]); err != nil {
				return
			}
			written += n
		}
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	dialAgent(t, server, "node-large", upstream.URL)

	proxy := startProxy(t, server, "node-large")
	resp, err := http.Get(proxy.URL + "/blob")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if len(body) != size {
		t.Fatalf("body length = %d, want %d", len(body), size)
	}
}

// TestProxyStreamSurvivesHeartbeatContention 锁定「同一 WebSocket 连接只有一个
// 写者」：多路限速大响应并行灌入同一条 agent 连接，把流帧（STREAM_OPEN /
// WINDOW_UPDATE）的写占空比推高，使 HEARTBEAT_ACK 与流写入并发。
// 修复前心跳 ACK 走裸 ws.WriteMessage（不持会话写锁），重叠时 gorilla 直接
// panic "concurrent write to websocket connection"，连接死亡、响应被截断——CI
// 上曾表现为 TestProxyLargeResponse 偶发 0.2s 级 body length 不匹配。
func TestProxyStreamSurvivesHeartbeatContention(t *testing.T) {
	const (
		size      = 4 << 20 // 4 MiB per stream
		chunk     = 16 << 10
		perChunk  = 3 * time.Millisecond
		streams   = 12
		rounds    = 5
		heartbeat = 500 * time.Millisecond
	)
	var active, overlappingAcks atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.Add(1)
		defer active.Add(-1)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		buf := make([]byte, chunk)
		for written := 0; written < size; written += chunk {
			if _, err := w.Write(buf); err != nil {
				return
			}
			time.Sleep(perChunk)
		}
	}))
	t.Cleanup(upstream.Close)

	server := tunnel.NewServer(tunnel.Config{ServerVersion: "test"})
	tunnelHTTP := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(tunnelHTTP.Close)

	connector := testConnector("node-hb-race")
	// 每轮传输至少覆盖一个心跳周期。直接检查重叠，不依赖 300ms 的
	// watchdog 在高负载下也能准时调度。
	connector.HeartbeatInterval = heartbeat
	connector.OnHeartbeatAck = func() {
		if active.Load() > 0 {
			overlappingAcks.Add(1)
		}
	}
	connector.Forward = agent.ForwardConfig{LocalBaseURL: upstream.URL}
	conn, err := connector.Dial(context.Background(), agent.Config{Enabled: true, URL: tunnelHTTP.URL, Token: "agw_x"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	waitFor(t, func() bool { _, ok := server.Registry().Get("node-hb-race"); return ok })

	proxy := startProxy(t, server, "node-hb-race")
	// 客户端超时把「连接死亡后挂起」变成快速失败，避免用 5 分钟级 stall 暴露问题。
	client := &http.Client{Timeout: 30 * time.Second}
	for round := 0; round < rounds; round++ {
		errs := make([]error, streams)
		var wg sync.WaitGroup
		for i := 0; i < streams; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				resp, err := client.Get(proxy.URL + "/blob")
				if err != nil {
					errs[i] = err
					return
				}
				n, err := io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					errs[i] = err
					return
				}
				if n != size {
					errs[i] = fmt.Errorf("body length = %d, want %d", n, size)
				}
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d stream %d: %v", round, i, err)
			}
		}
	}
	if overlappingAcks.Load() == 0 {
		t.Fatal("no heartbeat acknowledged during active transfers")
	}
}
