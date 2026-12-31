package llm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
)

const responsesTestHost = "responses.invalid:443"

func responsesTunnel(test *testing.T, upstream string, connects *atomic.Int32) *httptest.Server {
	test.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodConnect || req.Host != responsesTestHost {
			writer.WriteHeader(http.StatusForbidden)
			return
		}
		remote, err := net.DialTimeout("tcp", upstream, 3*time.Second)
		if err != nil {
			writer.WriteHeader(http.StatusBadGateway)
			return
		}
		defer remote.Close()
		client, buffered, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		connects.Add(1)
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		go func() {
			io.Copy(remote, buffered.Reader)
			remote.Close()
		}()
		io.Copy(client, remote)
	}))
	test.Cleanup(proxy.Close)
	return proxy
}

func sendNetworkSample(ctx context.Context, host *CodexResponsesTransport, client *http.Client, proxy *agentconfig.ProxyConfig, thread string) error {
	policy := newRuntimeRetryPolicy(2, 0, RetryTuning{Schedule: []time.Duration{time.Millisecond}}, nil)
	ctx = host.sample(ctx, SessionContext{ThreadID: thread, TurnID: "turn"}, policy)
	body := []byte(`{"model":"gpt-test","stream":true,"input":[]}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+responsesTestHost+"/responses", bytes.NewReader(body))
	if err != nil {
		return err
	}
	provider := ProviderWrapper{config: &ProviderConfig{Name: "p", Type: "codex", Codex: fullResponsesConfig(), Proxy: proxy}}
	response, err := provider.doStreamingRequest(client, req, body, "gpt-test")
	if err != nil {
		return err
	}
	defer AbortCodexResponse(response)
	defer response.Body.Close()
	_, err = io.Copy(io.Discard, response.Body)
	return finishCodexAttempt(response, err)
}

func TestResponsesHandshakeForbidden(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 403 private-reason\r\nX-Detail: private-header\r\nConnection: close\r\n\r\nprivate-body API_KEY_EXPIRED")
	}))
	defer server.Close()
	var events []HTTPDebugEvent
	ctx := WithHTTPDebugReporter(t.Context(), func(event HTTPDebugEvent) { events = append(events, event) })
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/responses?q=private-query", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer private-key")
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := OpenChatCodexResponse(client, req, []byte(`{"input":"private-prompt"}`), "test", "test", agentconfig.Provider{})
	require.Nil(t, resp)
	var outcome *AttemptOutcome
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, "handshake", outcome.Stage)
	require.Equal(t, 403, outcome.Status)
	require.Equal(t, httpclient.ProxyDirect, outcome.ProxyRoute)
	require.True(t, ReplayBlocked(err))
	require.Empty(t, outcome.NextTransport)
	require.Equal(t, int32(1), requests.Load())
	require.Len(t, events, 2)
	failed := events[1]
	require.Equal(t, "failed", failed.TransportEvent)
	require.Equal(t, outcome.Stage, failed.FailureStage)
	require.Equal(t, outcome.ProxyRoute, failed.ProxyRoute)
	require.Equal(t, "websocket_handshake_forbidden", failed.ErrorCode)
	require.Equal(t, 403, failed.ResponseStatusCode)
	diagnostic := DiagnoseFailure(err)
	require.Equal(t, "PERMISSION_DENIED", diagnostic.ErrorCode)
	require.False(t, diagnostic.Retryable)
	require.Contains(t, diagnostic.NextAction, "direct")
	require.NotContains(t, diagnostic.NextAction, "expired")
	raw, marshalErr := json.Marshal(events)
	require.NoError(t, marshalErr)
	require.NotContains(t, string(raw)+err.Error()+diagnostic.NextAction, "private-")
}

func TestResponsesProxyResolutionFailure(t *testing.T) {
	var failed HTTPDebugEvent
	ctx := WithHTTPDebugReporter(t.Context(), func(event HTTPDebugEvent) { failed = event })
	route := codexWebSocketRoute{endpoint: "https://service.invalid?private-query"}
	proxy := &agentconfig.ProxyConfig{Enabled: true, HTTPS: "http://private-proxy.invalid:%zz"}
	_, _, err := route.dial(ctx, nil, proxy, time.Second)
	var outcome *AttemptOutcome
	require.ErrorAs(t, err, &outcome)
	require.Equal(t, httpclient.ProxyUnknown, outcome.ProxyRoute)
	require.Equal(t, outcome.ProxyRoute, failed.ProxyRoute)
	require.Equal(t, "handshake", failed.FailureStage)
	require.Equal(t, "websocket_proxy_resolution_failed", failed.ErrorCode)
	raw, marshalErr := json.Marshal(failed)
	require.NoError(t, marshalErr)
	require.NotContains(t, string(raw)+err.Error(), "private-")
}

func TestResponsesNetworkPolicy(test *testing.T) {
	for _, mode := range []string{"direct", "environment", "no_proxy", "explicit", "explicit_bypass", "tls_rejected"} {
		test.Run(mode, func(test *testing.T) {
			fixture := &llmtest.Responses{Handshake: func(index int, headers http.Header) int {
				if index == 2 {
					return http.StatusUpgradeRequired
				}
				return 0
			}}
			upstream := httptest.NewTLSServer(fixture)
			defer upstream.Close()
			defer fixture.Disconnect()
			address := upstream.Listener.Addr().String()
			serverName, port, err := net.SplitHostPort(address)
			require.NoError(test, err)
			var direct, connects atomic.Int32
			tunnel := responsesTunnel(test, address, &connects)
			for _, key := range []string{"https_proxy", "no_proxy", "HTTPS_PROXY", "NO_PROXY"} {
				test.Setenv(key, "")
			}
			var proxy *agentconfig.ProxyConfig
			switch mode {
			case "environment", "no_proxy":
				test.Setenv("HTTPS_PROXY", tunnel.URL)
				if mode == "no_proxy" {
					test.Setenv("NO_PROXY", "responses.invalid")
				}
			case "explicit", "explicit_bypass":
				proxy = &agentconfig.ProxyConfig{Enabled: true, HTTPS: tunnel.URL}
				if mode == "explicit_bypass" {
					proxy.NoProxy = "responses.invalid"
				}
			case "tls_rejected":
				serverName = "wrong.invalid"
			}
			transport := upstream.Client().Transport.(*http.Transport).Clone()
			transport.TLSClientConfig.ServerName = serverName
			transport.Proxy = httpclient.ProxyFunc(proxy)
			transport.DialContext = func(ctx context.Context, network, target string) (net.Conn, error) {
				switch target {
				case responsesTestHost:
					direct.Add(1)
					target = net.JoinHostPort("localhost", port)
				case tunnel.Listener.Addr().String():
				default:
					return nil, errors.New("unexpected dial target")
				}
				return new(net.Dialer).DialContext(ctx, network, target)
			}
			client := &http.Client{Transport: httpclient.WithDefaultUserAgent(transport)}
			defer client.CloseIdleConnections()
			host := new(CodexResponsesTransport)
			defer host.Close()
			ctx, cancel := context.WithTimeout(test.Context(), 10*time.Second)
			defer cancel()
			var upgrades []HTTPDebugEvent
			ctx = WithHTTPDebugReporter(ctx, func(event HTTPDebugEvent) {
				if event.Transport == "websocket" && (event.FailureStage == "handshake" || event.TransportEvent == "handshake_succeeded") {
					upgrades = append(upgrades, event)
				}
			})
			sample := func(thread string) error { return sendNetworkSample(ctx, host, client, proxy, thread) }
			err = sample("one")
			if mode == "tls_rejected" {
				require.Len(test, upgrades, 1)
				require.Equal(test, "websocket_tls_verification_failed", upgrades[0].ErrorCode)
				var failure *AttemptOutcome
				require.ErrorAs(test, err, &failure)
				require.Equal(test, "tls_verification_failed", failure.Code)
				var certificate *tls.CertificateVerificationError
				require.ErrorAs(test, err, &certificate)
				require.True(test, ReplayBlocked(err))
				require.Equal(test, int32(1), direct.Load())
				require.Zero(test, fixture.Counts())
				require.Zero(test, host.ActiveConnections())
				return
			}
			require.NoError(test, err)
			require.NoError(test, sample("one"))
			require.NoError(test, sample("two"))
			require.Equal(test, [3]int{2, 2, 1}, fixture.Counts())
			require.Len(test, upgrades, 2)
			require.Equal(test, 101, upgrades[0].ResponseStatusCode)
			require.Equal(test, 426, upgrades[1].ResponseStatusCode)
			require.Equal(test, "websocket_upgrade_rejected", upgrades[1].ErrorCode)
			want := mode
			if mode == "no_proxy" || mode == "explicit_bypass" {
				want = "bypass"
			}
			for _, event := range upgrades {
				require.Equal(test, want, string(event.ProxyRoute))
			}
			if mode == "environment" || mode == "explicit" {
				require.Equal(test, int32(3), connects.Load())
				require.Zero(test, direct.Load())
			} else {
				require.Zero(test, connects.Load())
				require.Equal(test, int32(3), direct.Load())
			}
		})
	}
}
