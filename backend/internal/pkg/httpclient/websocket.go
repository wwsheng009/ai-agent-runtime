package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	gorillaws "github.com/gorilla/websocket"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/dnscache"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

const defaultWebSocketHandshakeTimeout = 30 * time.Second

func ProviderWebSocketDialer(client *http.Client, proxy *agentconfig.ProxyConfig, timeout time.Duration) (*gorillaws.Dialer, error) {
	dialer := &gorillaws.Dialer{HandshakeTimeout: timeout, ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10}
	resolveProxy := ProxyFunc(proxy)
	if client != nil && client.Transport != nil {
		base := client.Transport
		if wrapped, ok := base.(*defaultUserAgentRoundTripper); ok {
			base = wrapped.base
		}
		transport, ok := base.(*http.Transport)
		if !ok || transport.DialTLS != nil || transport.DialTLSContext != nil || transport.Dial != nil || transport.GetProxyConnectHeader != nil || len(transport.ProxyConnectHeader) > 0 || transport.OnProxyConnectResponse != nil {
			return nil, errors.New("unsupported websocket network policy")
		}
		if transport.TLSClientConfig != nil {
			dialer.TLSClientConfig = transport.TLSClientConfig.Clone()
			dialer.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		if proxy == nil {
			resolveProxy = transport.Proxy
		}
		if GetProxyType(proxy) != ProxyTypeSOCKS5 {
			dialer.NetDialContext = transport.DialContext
		}
	}
	if resolveProxy != nil {
		dialer.Proxy = func(req *http.Request) (*url.URL, error) {
			clone := req.Clone(req.Context())
			switch clone.URL.Scheme {
			case "ws":
				clone.URL.Scheme = "http"
			case "wss":
				clone.URL.Scheme = "https"
			}
			return resolveProxy(clone)
		}
	}
	return dialer, nil
}

type WebSocketProxyTrace struct {
	Route            ProxyRoute
	ResolutionFailed bool
}

// DialWebSocketWithRoute observes Gorilla's one synchronous proxy lookup.
// Copy the dialer so concurrent attempts never share diagnostic state.
func DialWebSocketWithRoute(ctx context.Context, dialer *gorillaws.Dialer, endpoint string, headers http.Header) (*gorillaws.Conn, *http.Response, WebSocketProxyTrace, error) {
	trace := WebSocketProxyTrace{Route: ProxyUnknown}
	d := *dialer
	resolve := d.Proxy
	d.Proxy = func(req *http.Request) (*url.URL, error) {
		var selected *url.URL
		var err error
		if resolve != nil {
			req = req.WithContext(context.WithValue(req.Context(), proxyRouteKey{}, &trace.Route))
			selected, err = resolve(req)
		}
		switch {
		case err != nil:
			trace.Route, trace.ResolutionFailed = ProxyUnknown, true
		case selected != nil:
			if trace.Route != ProxyExplicit && trace.Route != ProxyEnvironment {
				trace.Route = ProxyInherited
			}
		case trace.Route != ProxyDirect && trace.Route != ProxyBypass:
			// A custom dial function may tunnel even when Proxy returns nil.
			trace.Route = ProxyUnknown
			if d.NetDialContext == nil && d.NetDial == nil && d.NetDialTLSContext == nil {
				trace.Route = ProxyDirect
			}
		}
		return selected, err
	}
	conn, resp, err := d.DialContext(ctx, endpoint, headers)
	return conn, resp, trace, err
}

// IsWebSocketUpgradeRequest 检测请求是否为 WebSocket 升级请求。
func IsWebSocketUpgradeRequest(req *http.Request) bool {
	if req == nil {
		return false
	}
	upgrade := strings.ToLower(strings.TrimSpace(req.Header.Get("Upgrade")))
	connection := strings.ToLower(req.Header.Get("Connection"))
	return upgrade == "websocket" && strings.Contains(connection, "upgrade")
}

// GetWebSocketDialerWithProvider 创建 WebSocket Dialer。
// 该实现不直接复用 http.Client，但会复用 HTTP client pool 中已经存在的
// proxy / DNS / dial timeout / keepalive 策略。
func GetWebSocketDialerWithProvider(cfg *agentconfig.Config, provider *agentconfig.Provider) *gorillaws.Dialer {
	if cfg == nil {
		return gorillaws.DefaultDialer
	}

	httpTimeout := cfg.Providers.HTTPTimeout

	proxyCfg := &cfg.Providers.Proxy
	hasProviderProxy := provider != nil && provider.Proxy != nil
	if hasProviderProxy {
		proxyCfg = cfg.Providers.Proxy.Merge(provider.Proxy)
	}

	proxyType := GetProxyType(proxyCfg)

	var smartDialerOpts []dnscache.SmartDialerOption
	if httpTimeout.DNSServer != "" {
		smartDialerOpts = append(smartDialerOpts, dnscache.WithSmartDialerDNSServer(httpTimeout.DNSServer))
	}

	var dialContextFunc func(ctx context.Context, network, addr string) (net.Conn, error)
	var proxyFunc func(*http.Request) (*url.URL, error)

	switch proxyType {
	case ProxyTypeSOCKS5:
		dialContextFunc = createSOCKS5DialContextWithDNS(&httpTimeout, proxyCfg)
		proxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
	case ProxyTypeHTTP, ProxyTypeHTTPS:
		dialContextFunc = createSmartDialerWithDNS(&httpTimeout, smartDialerOpts)
		proxyFunc = ProxyFunc(proxyCfg)
	default:
		dialContextFunc = createSmartDialerWithDNS(&httpTimeout, smartDialerOpts)
		proxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
	}

	handshakeTimeout := httpTimeout.ResponseHeaderTimeout
	if handshakeTimeout <= 0 {
		handshakeTimeout = httpTimeout.TLSHandshakeTimeout
	}
	if handshakeTimeout <= 0 {
		handshakeTimeout = defaultWebSocketHandshakeTimeout
	}

	if provider != nil {
		logger.Info("Initializing WebSocket dialer",
			logger.String("provider_protocol", provider.GetProtocol()),
			logger.String("proxy_type", proxyTypeToString(proxyType)),
			logger.String("proxy", proxyCfg.String()),
			logger.Duration("handshake_timeout", handshakeTimeout.Nanoseconds()),
		)
	}

	return &gorillaws.Dialer{
		Proxy:             proxyFunc,
		HandshakeTimeout:  handshakeTimeout,
		NetDialContext:    dialContextFunc,
		ReadBufferSize:    32 << 10,
		WriteBufferSize:   32 << 10,
		EnableCompression: false,
	}
}
