package llm

import (
	"bytes"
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

type codexWebSocketRoute struct {
	source, provider, model, endpoint string
}

// doStreamingRequest tries a Codex Responses WebSocket when the selected model
// asks for it. A rejected handshake is treated as capability discovery and
// transparently falls back to the regular HTTP streaming request.
func (p *ProviderWrapper) doStreamingRequest(client *http.Client, req *http.Request, body []byte, model string) (*http.Response, error) {
	if p.shouldUseCodexWebSocket(model) {
		route := codexWebSocketRoute{source: "provider_wrapper", provider: p.config.Name, model: model}
		if response := route.tryWebSocket(req, body, p.config.Proxy, p.config.Timeout); response != nil {
			return response, nil
		}
	}
	return p.doRequest(client, req)
}

func (route codexWebSocketRoute) tryWebSocket(req *http.Request, body []byte, proxy *agentconfig.ProxyConfig, timeout time.Duration) *http.Response {
	route.endpoint = req.URL.String()
	response, err := route.openWebSocket(req.Context(), body, req.Header, proxy, timeout)
	if err != nil {
		route.reportTransport(req.Context(), "selected", HTTPDebugEvent{Transport: "http", Method: req.Method})
		return nil
	}
	return response
}

func (p *ProviderWrapper) openCodexWebSocketResponse(ctx context.Context, rawURL string, body []byte, headers http.Header) (*http.Response, error) {
	var proxy *agentconfig.ProxyConfig
	var timeout time.Duration
	if p != nil && p.config != nil {
		proxy = p.config.Proxy
		timeout = p.config.Timeout
	}
	route := codexWebSocketRoute{source: "provider_wrapper", endpoint: rawURL}
	return route.openWebSocket(ctx, body, headers, proxy, timeout)
}

func (route codexWebSocketRoute) openWebSocket(ctx context.Context, body []byte, headers http.Header, proxy *agentconfig.ProxyConfig, timeout time.Duration) (*http.Response, error) {
	route.reportTransport(ctx, "attempt", HTTPDebugEvent{Method: http.MethodGet})
	wsURL, err := websocketURL(route.endpoint)
	if err != nil {
		route.reportTransport(ctx, "fallback", HTTPDebugEvent{Error: "invalid WebSocket URL"})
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
		// Do not log raw dial errors, status text from the peer or response
		// bodies: they can contain credentials, query strings or other data.
		event := HTTPDebugEvent{Method: http.MethodGet, Error: "WebSocket handshake failed"}
		if response != nil {
			event.ResponseStatusCode = response.StatusCode
			event.Error = fmt.Sprintf("WebSocket handshake returned HTTP %d %s", response.StatusCode, http.StatusText(response.StatusCode))
			if response.Body != nil {
				_ = response.Body.Close()
			}
		} else if ctx.Err() != nil {
			event.Error += ": " + ctx.Err().Error()
		}
		route.reportTransport(ctx, "fallback", event)
		return nil, fmt.Errorf("codex %s: %w", event.Error, err)
	}
	// Gorilla returns a validated 101 response on a successful dial. Record
	// its real status before the SSE bridge maps it to 200 for the adapter.
	handshakeStatus := response.StatusCode
	route.reportTransport(ctx, "handshake_succeeded", HTTPDebugEvent{Method: http.MethodGet, ResponseStatusCode: handshakeStatus})
	response.StatusCode = http.StatusOK

	payload := make(map[string]interface{})
	if err := json.Unmarshal(body, &payload); err != nil {
		_ = conn.Close()
		route.reportTransport(ctx, "fallback", HTTPDebugEvent{ResponseStatusCode: handshakeStatus, Error: "decode WebSocket request failed"})
		return nil, fmt.Errorf("decode codex websocket request: %w", err)
	}
	payload["type"] = "response.create"
	// Keep WriteJSON's encoding, including its newline, and measure the
	// actual message sent rather than the original HTTP request body.
	var frame bytes.Buffer
	err = json.NewEncoder(&frame).Encode(payload)
	if err == nil {
		err = conn.WriteMessage(websocket.TextMessage, frame.Bytes())
	}
	if err != nil {
		_ = conn.Close()
		route.reportTransport(ctx, "fallback", HTTPDebugEvent{ResponseStatusCode: handshakeStatus, Error: "send response.create failed"})
		return nil, fmt.Errorf("send codex websocket request: %w", err)
	}
	route.reportTransport(ctx, "write_succeeded", HTTPDebugEvent{
		TransportEventName: "response.create", TransportFrameType: "text", TransportFrameBytes: frame.Len(),
	})
	response.Body = newCodexWebSocketStream(ctx, conn, route, handshakeStatus)
	return response, nil
}

// Transport events carry the same attempt IDs as request/response diagnostics,
// but never copy headers, query parameters or request/response bodies.
func (route codexWebSocketRoute) reportTransport(ctx context.Context, lifecycle string, event HTTPDebugEvent) {
	if !httpDebugActive(ctx) {
		return
	}
	event.Source = route.source
	event.Phase = "transport"
	event.Protocol = "codex"
	event.Provider = route.provider
	event.Model = route.model
	event.TransportEvent = lifecycle
	endpoint := route.endpoint
	if event.Transport == "" {
		event.Transport = "websocket"
		endpoint, _ = websocketURL(endpoint)
	}
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		event.URL = (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()
	}
	reportHTTPDebug(ctx, event)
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

func newCodexWebSocketStream(ctx context.Context, conn *websocket.Conn, route codexWebSocketRoute, handshakeStatus int) *codexWebSocketStream {
	reader, writer := io.Pipe()
	stream := &codexWebSocketStream{reader: reader, conn: conn, done: make(chan struct{})}
	go stream.pump(ctx, writer, route, handshakeStatus)
	return stream
}

func (s *codexWebSocketStream) pump(ctx context.Context, writer *io.PipeWriter, route codexWebSocketRoute, handshakeStatus int) {
	defer close(s.done)
	defer writer.Close()
	defer s.finish()
	go func() {
		select {
		case <-ctx.Done():
			s.finish()
		case <-s.done:
		}
	}()
	// Each reported event can produce a file. Count every message, but only
	// report the first read of each known kind, never a file per token.
	seen := make(map[string]bool)
	stats := HTTPDebugEvent{ResponseStatusCode: handshakeStatus}
	for {
		messageType, payload, err := s.conn.ReadMessage()
		if err != nil {
			stats.Error = "WebSocket closed before terminal event"
			if ctx.Err() != nil {
				stats.Error = ctx.Err().Error()
			} else if closeErr, ok := err.(*websocket.CloseError); ok {
				// The peer-supplied close text may contain sensitive data.
				stats.Error += fmt.Sprintf(" (code %d)", closeErr.Code)
			}
			route.reportTransport(ctx, "closed", stats)
			return
		}
		if messageType != websocket.TextMessage && messageType != websocket.BinaryMessage {
			continue
		}
		stats.TransportFrameCount++
		stats.TransportReadBytes += len(payload)
		frame, kind := codexWebSocketEventFrame(payload)
		name, terminal := codexWebSocketDiagnosticEvent(kind)
		if !seen[name] {
			seen[name] = true
			event := stats
			event.TransportEventName = name
			event.TransportFrameType = "text"
			if messageType == websocket.BinaryMessage {
				event.TransportFrameType = "binary"
			}
			event.TransportFrameBytes = len(payload)
			route.reportTransport(ctx, "read", event)
			// The pump starts only after response.create was sent. Neither
			// the upgrade, metadata nor an error alone verifies a response.
			if !stats.TransportVerified && name != "other" && terminal != "failed" {
				stats.TransportVerified = true
				event.TransportVerified = true
				route.reportTransport(ctx, "verified", event)
			}
			if terminal != "" {
				route.reportTransport(ctx, terminal, event)
			}
		}
		if _, err := io.WriteString(writer, frame); err != nil {
			if terminal == "" {
				stats.Error = "WebSocket stream reader closed"
				route.reportTransport(ctx, "closed", stats)
			}
			return
		}
		if terminal != "" {
			return
		}
	}
}

// Keep the set of logged names bounded and independent of arbitrary peer text.
// Unknown events still go through the SSE bridge unchanged.
func codexWebSocketDiagnosticEvent(kind string) (name, terminal string) {
	switch kind {
	case "response.created", "response.in_progress", "response.output_item.added",
		"response.output_text.delta", "response.function_call_arguments.delta",
		"response.reasoning_summary_text.delta":
		return kind, ""
	case "response.completed":
		return kind, "completed"
	case "response.failed", "response.incomplete", "error":
		return kind, "failed"
	default:
		return "other", ""
	}
}

func codexWebSocketEventFrame(payload []byte) (string, string) {
	var envelope struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &envelope) != nil || strings.TrimSpace(envelope.Type) == "" {
		return fmt.Sprintf("data: %s\n\n", payload), ""
	}
	kind := strings.ToLower(strings.TrimSpace(envelope.Type))
	return fmt.Sprintf("event: %s\ndata: %s\n\n", envelope.Type, payload), kind
}

func (s *codexWebSocketStream) Read(p []byte) (int, error) { return s.reader.Read(p) }

func (s *codexWebSocketStream) Close() error {
	s.finish()
	_ = s.reader.CloseWithError(io.EOF)
	// Do not race the caller's response reporter or the next attempt.
	<-s.done
	return nil
}

func (s *codexWebSocketStream) finish() {
	s.closeOnce.Do(func() {
		_ = s.conn.Close()
	})
}
