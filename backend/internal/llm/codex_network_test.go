package llm

import (
	"bytes"
	"context"
	"crypto/tls"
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
			sample := func(thread string) error { return sendNetworkSample(ctx, host, client, proxy, thread) }
			err = sample("one")
			if mode == "tls_rejected" {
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
