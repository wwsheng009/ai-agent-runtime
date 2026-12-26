package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimehttpclient "github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
)

// shouldUseCodexWebSocket returns the per-model transport preference. Codex
// Responses WebSocket is stream-oriented, so ordinary non-stream requests stay
// on the HTTP endpoint.
func (p *ProviderWrapper) shouldUseCodexWebSocket(model string) bool {
	if p == nil || p.config == nil || !strings.EqualFold(strings.TrimSpace(p.config.Type), "codex") {
		return false
	}
	return shouldUseCodexWebSocketForModel(model, p.modelCapabilities())
}

func shouldUseCodexWebSocketForModel(model string, capabilities map[string]agentconfig.ModelCapabilitySpec) bool {
	capability, ok := ResolveModelCapabilitySpec(model, capabilities)
	return ok && capability.PreferWebsockets != nil && *capability.PreferWebsockets
}

// doStreamingRequest tries a Codex Responses WebSocket when the selected model
// asks for it. A rejected handshake is treated as capability discovery and
// transparently falls back to the regular HTTP streaming request.
func (p *ProviderWrapper) doStreamingRequest(client *http.Client, req *http.Request, body []byte, model string) (*http.Response, error) {
	if p.shouldUseCodexWebSocket(model) {
		proxy := p.config.Proxy
		if response, err := openCodexWebSocketResponseWithTransport(req.Context(), req.URL.String(), body, req.Header, proxy, p.config.Timeout); err == nil {
			return response, nil
		}
	}
	return p.doRequest(client, req)
}

func (p *ProviderWrapper) openCodexWebSocketResponse(ctx context.Context, rawURL string, body []byte, headers http.Header) (*http.Response, error) {
	var proxy *agentconfig.ProxyConfig
	var timeout time.Duration
	if p != nil && p.config != nil {
		proxy = p.config.Proxy
		timeout = p.config.Timeout
	}
	return openCodexWebSocketResponseWithTransport(ctx, rawURL, body, headers, proxy, timeout)
}

func openCodexWebSocketResponseWithTransport(ctx context.Context, rawURL string, body []byte, headers http.Header, proxy *agentconfig.ProxyConfig, timeout time.Duration) (*http.Response, error) {
	wsURL, err := websocketURL(rawURL)
	if err != nil {
		return nil, err
	}
	dialConfig := &agentconfig.Config{}
	if proxy != nil {
		dialConfig.Providers.Proxy = *proxy
	}
	if timeout > 0 {
		dialConfig.Providers.HTTPTimeout.ResponseHeaderTimeout = timeout
	}
	dialer := runtimehttpclient.GetWebSocketDialerWithProvider(dialConfig, nil)
	handshakeHeaders := cloneHTTPHeaders(headers)
	delete(handshakeHeaders, "Content-Length")
	delete(handshakeHeaders, "Content-Type")
	// Responses WebSocket v2 requires the beta protocol marker during the
	// upgrade. Keep this scoped to the handshake so ordinary HTTP requests do
	// not unexpectedly inherit an experimental header.
	handshakeHeaders.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	conn, response, err := dialer.DialContext(ctx, wsURL, handshakeHeaders)
	if err != nil {
		if response != nil {
			return nil, fmt.Errorf("codex websocket handshake returned HTTP %s: %w", response.Status, err)
		}
		return nil, fmt.Errorf("codex websocket handshake failed: %w", err)
	}

	payload := make(map[string]interface{})
	if err := json.Unmarshal(body, &payload); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("decode codex websocket request: %w", err)
	}
	payload["type"] = "response.create"
	if err := conn.WriteJSON(payload); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("send codex websocket request: %w", err)
	}
	stream := newCodexWebSocketStream(ctx, conn)
	if response == nil {
		response = &http.Response{StatusCode: http.StatusSwitchingProtocols, Header: make(http.Header)}
	}
	response.StatusCode = http.StatusOK
	response.Body = stream
	return response, nil
}

func websocketURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported websocket URL scheme %q", parsed.Scheme)
	}
	return parsed.String(), nil
}

func cloneHTTPHeaders(headers http.Header) http.Header {
	if headers == nil {
		return make(http.Header)
	}
	return headers.Clone()
}

type codexWebSocketStream struct {
	reader    *io.PipeReader
	conn      *websocket.Conn
	done      chan struct{}
	closeOnce sync.Once
}

func newCodexWebSocketStream(ctx context.Context, conn *websocket.Conn) *codexWebSocketStream {
	reader, writer := io.Pipe()
	stream := &codexWebSocketStream{reader: reader, conn: conn, done: make(chan struct{})}
	go stream.pump(ctx, writer)
	return stream
}

func (s *codexWebSocketStream) pump(ctx context.Context, writer *io.PipeWriter) {
	defer writer.Close()
	defer s.finish()
	go func() {
		select {
		case <-ctx.Done():
			_ = s.conn.Close()
		case <-s.done:
		}
	}()
	for {
		messageType, payload, err := s.conn.ReadMessage()
		if err != nil {
			return
		}
		if messageType != websocket.TextMessage && messageType != websocket.BinaryMessage {
			continue
		}
		frame := codexWebSocketEventFrame(payload)
		if _, err := io.WriteString(writer, frame); err != nil {
			return
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(payload, &envelope) == nil {
			switch strings.ToLower(strings.TrimSpace(envelope.Type)) {
			case "response.completed", "response.failed", "response.incomplete", "error":
				return
			}
		}
	}
}

func codexWebSocketEventFrame(payload []byte) string {
	var envelope struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &envelope) == nil && strings.TrimSpace(envelope.Type) != "" {
		return fmt.Sprintf("event: %s\ndata: %s\n\n", envelope.Type, payload)
	}
	return fmt.Sprintf("data: %s\n\n", payload)
}

func (s *codexWebSocketStream) Read(p []byte) (int, error) { return s.reader.Read(p) }

func (s *codexWebSocketStream) Close() error {
	s.finish()
	_ = s.reader.CloseWithError(io.EOF)
	return nil
}

func (s *codexWebSocketStream) finish() {
	s.closeOnce.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}
