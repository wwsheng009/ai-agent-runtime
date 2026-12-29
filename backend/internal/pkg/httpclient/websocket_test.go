package httpclient

import (
	"crypto/tls"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func TestProviderWebSocketNetworkPolicy(test *testing.T) {
	tlsConfig := &tls.Config{ServerName: "example.invalid", NextProtos: []string{"h2", "http/1.1"}}
	client := &http.Client{Transport: WithDefaultUserAgent(&http.Transport{TLSClientConfig: tlsConfig})}
	proxy := &agentconfig.ProxyConfig{Enabled: true, HTTP: "http://one.invalid:8080", HTTPS: "socks5://two.invalid:9999", NoProxy: "internal.invalid"}
	dialer, err := ProviderWebSocketDialer(client, proxy, time.Second)
	require.NoError(test, err)
	require.Equal(test, time.Second, dialer.HandshakeTimeout)
	require.Equal(test, "example.invalid", dialer.TLSClientConfig.ServerName)
	require.Equal(test, []string{"http/1.1"}, dialer.TLSClientConfig.NextProtos)
	require.Len(test, tlsConfig.NextProtos, 2)
	for endpoint, want := range map[string]string{"ws://service.invalid": "one.invalid", "wss://service.invalid": "two.invalid", "wss://internal.invalid": ""} {
		request, err := http.NewRequest("GET", endpoint, nil)
		require.NoError(test, err)
		resolved, err := dialer.Proxy(request)
		require.NoError(test, err)
		if want == "" {
			require.Nil(test, resolved)
		} else {
			require.Equal(test, want, resolved.Hostname())
		}
		require.Equal(test, endpoint, request.URL.String())
	}
}
