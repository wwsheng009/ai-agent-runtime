package llm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	runtimehttpclient "github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
)

// shouldUseCodexWebSocket returns the per-model transport preference. Codex
// Responses WebSocket is stream-oriented, so ordinary non-stream requests stay
// on the HTTP endpoint.
func (p *ProviderWrapper) shouldUseCodexWebSocket(model string) bool {
	if p == nil || p.config == nil || !strings.EqualFold(strings.TrimSpace(p.config.Type), "codex") {
		return false
	}
	return CodexWebSocketEnabled(p.config.Codex, model, p.modelCapabilities(), false)
}

func shouldUseCodexWebSocketForModel(model string, capabilities map[string]agentconfig.ModelCapabilitySpec) bool {
	capability, ok := ResolveModelCapabilitySpec(model, capabilities)
	return ok && capability.PreferWebsockets != nil && *capability.PreferWebsockets
}

type codexWebSocketRoute struct {
	source, provider, model, endpoint string
	reuse                             bool
	config                            agentconfig.CodexWebSocketConfig
	idle                              time.Duration
	prewarm                           bool
	responsesLite                     bool
	stripInternal                     bool
	client                            *http.Client
	keyID                             string
	lease                             *codexLease
	attempt                           *historyguard.Attempt
	epoch                             int
	candidate                         *CodexContinuationSnapshot
	explicit, incremental             bool
	continuationReason, dialReason    string
	codexTurnRoute
}

func CodexWebSocketEnabled(config agentconfig.CodexConfig, model string, capabilities map[string]agentconfig.ModelCapabilitySpec, cli bool) bool {
	spec, _ := ResolveModelCapabilitySpec(model, capabilities)
	if config.SupportsWebsockets == nil {
		return !cli && shouldUseCodexWebSocketForModel(model, capabilities)
	}
	return *config.SupportsWebsockets && (spec.PreferWebsockets == nil || *spec.PreferWebsockets)
}

func (p *ProviderWrapper) doStreamingRequest(client *http.Client, req *http.Request, body []byte, model string) (*http.Response, error) {
	turn := codexRouteFor(req, p.config.Type, p.config.Name, model)
	if p.shouldUseCodexWebSocket(model) {
		route := codexWebSocketRoute{source: "provider_wrapper", provider: p.config.Name, model: model, client: client, idle: p.streamReadTimeout(), codexTurnRoute: turn}
		if response, err := route.tryWebSocket(req, body, p.config.Codex, p.config.Proxy, p.config.Timeout); response != nil || err != nil {
			return response, err
		}
	} else {
		RetireCodexSocket(req.Context())
	}
	response, err := p.doRequest(turn.client(client, req), req)
	return CodexHTTPResult(req.Context(), response, err)
}

func OpenChatCodexResponse(client *http.Client, req *http.Request, body []byte, name, model string, provider agentconfig.Provider) (*http.Response, error) {
	route := codexWebSocketRoute{source: "aicli", provider: name, model: model, client: client, codexTurnRoute: codexRouteFor(req, "codex", name, model)}
	return route.tryWebSocket(req, body, provider.Codex, provider.Proxy, provider.Timeout)
}

type codexDialKey struct{}

var codexWriteBuffers sync.Pool

func (route codexWebSocketRoute) tryWebSocket(req *http.Request, body []byte, config agentconfig.CodexConfig, proxy *agentconfig.ProxyConfig, timeout time.Duration) (*http.Response, error) {
	route.endpoint, route.config = req.URL.String(), config.Websocket
	route.stripInternal = !config.InternalReplayEnabled(route.endpoint, "")
	return route.execute(req, body, config, proxy, timeout)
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
	// The Lite switch is per response.create, not per connection. Keep the
	// original HTTP header intact in case the upgrade falls back to SSE.
	route.responsesLite = headers.Get(adapter.CodexResponsesLiteHeader) == "true"
	shared, status, err := route.borrow(ctx, headers, proxy, timeout)
	if err != nil {
		return nil, err
	}
	response, err := route.send(ctx, shared, status, body)
	if err != nil {
		shared.retire()
	}
	return response, err
}

func (route codexWebSocketRoute) dial(ctx context.Context, headers http.Header, proxy *agentconfig.ProxyConfig, timeout time.Duration) (*websocket.Conn, *http.Response, error) {
	outcome := AttemptOutcome{Stage: "handshake", Safety: ReplayTerminal, ProxyRoute: runtimehttpclient.ProxyUnknown}
	route.reportTransport(ctx, "attempt", HTTPDebugEvent{Method: http.MethodGet, TransportReason: route.dialReason})
	wsURL, err := websocketURL(route.endpoint)
	if err != nil {
		route.reportTransport(ctx, "fallback", HTTPDebugEvent{
			Error: "invalid WebSocket URL", FailureStage: outcome.Stage,
			ErrorCode: "websocket_invalid_url", ProxyRoute: outcome.ProxyRoute,
		})
		return nil, nil, outcome.failure(ctx, "invalid_url", err)
	}
	connect := route.config.ConnectTimeout
	if connect <= 0 {
		connect = 15 * time.Second
		if timeout > 0 {
			connect = min(timeout, connect)
		}
	}
	dialer, err := runtimehttpclient.ProviderWebSocketDialer(route.client, proxy, connect)
	if err != nil {
		route.reportTransport(ctx, "failed", HTTPDebugEvent{
			FailureStage: outcome.Stage, ErrorCode: "websocket_network_policy",
			ProxyRoute: outcome.ProxyRoute, Error: "WebSocket network policy rejected",
		})
		return nil, nil, outcome.failure(ctx, "network_policy", err)
	}
	if dial, ok := ctx.Value(codexDialKey{}).(func(context.Context, string, string) (net.Conn, error)); ok {
		dialer.NetDialContext = dial
	}
	dialer.EnableCompression = route.config.Compression != nil && *route.config.Compression
	dialer.WriteBufferSize = 1 << 20
	dialer.WriteBufferPool = &codexWriteBuffers
	handshakeHeaders := cloneHTTPHeaders(headers)
	// Applies to all handshakes, including speculative connect and prewarm.
	handshakeHeaders.Del(adapter.CodexResponsesLiteHeader)
	if token := route.token(); token != "" && !route.reuse {
		handshakeHeaders.Set(codexTurnHeader, token)
	}
	delete(handshakeHeaders, "Content-Length")
	delete(handshakeHeaders, "Content-Type")
	// Responses WebSocket v2 requires the beta protocol marker during the
	// upgrade. Keep this scoped to the handshake so ordinary HTTP requests do
	// not unexpectedly inherit an experimental header.
	handshakeHeaders.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	// Gorilla sets a deadline but does not interrupt a blocked Upgrade read
	// on early cancellation. Keep the provider dialer (including proxy policy)
	// and watch the outer context only while the handshake owns the socket.
	var stopClose func() bool
	if route.prewarm {
		dial := dialer.NetDialContext
		if dial == nil {
			dial = new(net.Dialer).DialContext
		}
		dialer.NetDialContext = func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			raw, err := dial(dialCtx, network, addr)
			if err == nil {
				stopClose = context.AfterFunc(ctx, func() { _ = raw.Close() })
			}
			return raw, err
		}
	}
	conn, response, trace, err := runtimehttpclient.DialWebSocketWithRoute(ctx, dialer, wsURL, handshakeHeaders)
	if stopClose != nil {
		stopClose()
	}
	outcome.ProxyRoute = trace.Route.Safe()
	if outcome.ProxyRoute == "" {
		outcome.ProxyRoute = runtimehttpclient.ProxyUnknown
	}
	if err != nil {
		// Do not log raw dial errors, status text from the peer or response
		// bodies: they can contain credentials, query strings or other data.
		event := HTTPDebugEvent{
			Method: http.MethodGet, Error: "WebSocket handshake failed",
			FailureStage: outcome.Stage, ProxyRoute: outcome.ProxyRoute,
		}
		if response != nil {
			outcome.Status = response.StatusCode
			now := route.now()
			if delay, ok := parseRetryAfterHeaderValue(response.Header.Get("Retry-After"), now); ok {
				outcome.RetryAfter = now.Add(delay)
			}
			event.ResponseStatusCode = response.StatusCode
			event.Error = fmt.Sprintf("WebSocket handshake returned HTTP %d %s", response.StatusCode, http.StatusText(response.StatusCode))
			if response.Body != nil {
				_ = response.Body.Close()
			}
		} else if ctx.Err() != nil {
			event.Error += ": " + ctx.Err().Error()
		}
		lifecycle := "failed"
		if outcome.Status == http.StatusUpgradeRequired {
			lifecycle = "fallback"
		}
		var verification *tls.CertificateVerificationError
		tlsFailed := errors.As(err, &verification)
		switch {
		case trace.ResolutionFailed:
			event.ErrorCode = "websocket_proxy_resolution_failed"
		case tlsFailed:
			event.ErrorCode = "websocket_tls_verification_failed"
		case outcome.Status == http.StatusForbidden:
			event.ErrorCode = "websocket_handshake_forbidden"
		case outcome.Status != 0:
			event.ErrorCode = "websocket_upgrade_rejected"
		default:
			event.ErrorCode = "websocket_dial_failed"
		}
		route.reportTransport(ctx, lifecycle, event)
		if tlsFailed {
			return nil, nil, outcome.failure(ctx, "tls_verification_failed", err)
		}
		if outcome.Status == http.StatusUpgradeRequired || retryableCodexUpgrade(outcome.Status) {
			outcome.Safety = ReplayAllowed
		}
		if outcome.Status == http.StatusUpgradeRequired {
			outcome.NextTransport = "http"
		}
		return nil, nil, outcome.failure(ctx, "upgrade_rejected", err)
	}
	// Gorilla returns a validated 101 response on a successful dial. Record
	// its real status before the SSE bridge maps it to 200 for the adapter.
	handshakeStatus := response.StatusCode
	route.reportTransport(ctx, "handshake_succeeded", HTTPDebugEvent{
		Method: http.MethodGet, ResponseStatusCode: handshakeStatus, ProxyRoute: outcome.ProxyRoute,
	})
	// The first response.create frame can already use the token returned
	// by the upgrade, even when the handshake request had no token yet.
	if !route.prewarm {
		route.captureToken(response.Header.Get(codexTurnHeader))
	}
	conn.SetReadLimit(maxCodexFrameBytes)
	return conn, response, nil
}

func (route codexWebSocketRoute) send(ctx context.Context, shared *codexSharedConnection, handshakeStatus int, body []byte) (*http.Response, error) {
	conn := shared.conn
	outcome := AttemptOutcome{Stage: "encode", Safety: ReplayTerminal}

	payload := make(map[string]interface{})
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		_ = conn.Close()
		route.reportTransport(ctx, "fallback", HTTPDebugEvent{ResponseStatusCode: handshakeStatus, Error: "decode WebSocket request failed"})
		return nil, outcome.failure(ctx, "invalid_request", err)
	}
	_, route.explicit = payload["previous_response_id"]
	route.explicit = route.explicit || route.prewarm
	if route.prewarm {
		route.continuationReason = "prewarm"
		route.candidate = buildCodexPrewarmSnapshot(body, route, shared)
	} else if !route.explicit {
		route.candidate = route.prepareContinuation(shared, payload)
		_, route.incremental = payload["previous_response_id"]
	} else {
		route.continuationReason = "explicit"
	}
	previousResponseID, _ := payload["previous_response_id"].(string)
	hasPreviousID := strings.TrimSpace(previousResponseID) != ""
	if route.incremental {
		route.reportTransport(ctx, "incremental", HTTPDebugEvent{HasPreviousID: hasPreviousID})
	}
	payload["type"] = "response.create"
	var token string
	if !route.prewarm {
		token = route.token()
	}
	if token != "" || route.responsesLite {
		metadata, _ := payload["client_metadata"].(map[string]interface{})
		if metadata == nil {
			metadata = make(map[string]interface{})
		}
		if token != "" {
			metadata["x-codex-turn-state"] = token
		}
		if route.responsesLite {
			metadata["ws_request_header_x_openai_internal_codex_responses_lite"] = "true"
		}
		payload["client_metadata"] = metadata
	}
	// The full projection has already been observed. A response.create
	// transport delta (or prewarm) must not replace that measurement.
	frame, err := marshalProtocolRequestBody(WithRequestPrefixObserver(ctx, nil), "codex", payload)
	if err != nil || ctx.Err() != nil {
		conn.Close()
		return nil, outcome.failure(ctx, "invalid_request", err)
	}
	if limit, parseErr := strconv.ParseUint(shared.limit, 10, 64); parseErr == nil && uint64(len(frame)) > limit {
		conn.Close()
		outcome.Safety = ReplayAllowed
		outcome.NextTransport = "http"
		return nil, outcome.failure(ctx, "message_too_large", nil)
	}
	if route.config.StreamIdleTimeout > 0 {
		route.idle = route.config.StreamIdleTimeout
	}
	if route.idle <= 0 {
		route.idle = 300 * time.Second
	}
	if err := route.lease.beginWrite(ctx, shared, route.prewarm); err != nil {
		return nil, err
	}
	inbox := shared.attach(route.idle)
	if inbox == nil {
		return nil, outcome.failure(ctx, "closed_before_write", nil)
	}
	route.attempt, err = budgetFrom(ctx).send(ctx, "ws", body, len(frame), route.prewarm)
	if err != nil {
		shared.retire()
		return nil, err
	}
	stop := context.AfterFunc(ctx, shared.retire)
	conn.SetWriteDeadline(time.Now().Add(route.idle))
	err = conn.WriteMessage(websocket.TextMessage, frame)
	stop()
	if err != nil {
		route.attempt.NoteIssue("ws_write", 0)
		_ = conn.Close()
		route.reportTransport(ctx, "failed", HTTPDebugEvent{ResponseStatusCode: handshakeStatus, Error: "send response.create failed"})
		return nil, (AttemptOutcome{Stage: "write"}).failure(ctx, "create_write_unknown", err)
	}
	if attempt, _ := ctx.Value(prefixAttemptKey{}).(*RequestPrefixAttempt); !route.prewarm && attempt != nil && attempt.current.Codex.Items > 0 {
		stats := &attempt.current.Codex
		stats.WebSocketBytes = len(frame)
		stats.WebSocketItems = len(decodeSliceOfMaps(payload["input"]))
		stats.Incremental = hasPreviousID
	}
	route.reportTransport(ctx, "write_succeeded", HTTPDebugEvent{
		TransportEventName: "response.create", TransportFrameType: "text", TransportFrameBytes: len(frame),
		HasPreviousID: hasPreviousID, TransportReason: route.continuationReason,
	})
	response := &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header)}
	response.Body = newCodexWebSocketStream(ctx, shared, inbox, route, handshakeStatus)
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
	event.TransportPrewarm = route.prewarm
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
	reader     *io.PipeReader
	shared     *codexSharedConnection
	inbox      *codexInbox
	lease      *codexLease
	stop       chan struct{}
	ready      chan struct{}
	drained    bool
	reuse      bool
	first      sync.Once
	done       chan struct{}
	closeOnce  sync.Once
	finalize   sync.Once
	ctx        context.Context
	outcome    AttemptOutcome
	err        error
	usage      []byte
	responseID string
	created    bool
	candidate  *CodexContinuationSnapshot
	explicit   bool
	prewarm    bool
}

func newCodexWebSocketStream(ctx context.Context, shared *codexSharedConnection, inbox *codexInbox, route codexWebSocketRoute, handshakeStatus int) *codexWebSocketStream {
	stream := &codexWebSocketStream{reader: inbox.reader, shared: shared, inbox: inbox, lease: route.lease, stop: make(chan struct{}), ready: make(chan struct{}), done: make(chan struct{}), ctx: ctx}
	stream.reuse = route.reuse
	stream.candidate, stream.explicit, stream.prewarm = route.candidate, route.explicit, route.prewarm
	go stream.pump(ctx, inbox.writer, route, handshakeStatus)
	return stream
}

func (s *codexWebSocketStream) pump(ctx context.Context, writer *io.PipeWriter, route codexWebSocketRoute, handshakeStatus int) {
	defer s.signalReady()
	defer close(s.done)
	defer writer.Close()
	if !s.reuse {
		defer s.shared.retire()
	}
	stop := context.AfterFunc(ctx, func() { s.reader.CloseWithError(ctx.Err()) })
	defer stop()
	if s.lease != nil {
		stopHost := context.AfterFunc(s.lease.thread.ctx, func() { s.reader.CloseWithError(context.Canceled) })
		defer stopHost()
	}
	timer := time.NewTimer(route.idle)
	defer timer.Stop()
	// Each reported event can produce a file. Count every message, but only
	// report the first read of each known kind, never a file per token.
	seen := make(map[string]bool)
	evidence := adapter.CodexOutputEvidence{StripInternal: route.stripInternal}
	stats := HTTPDebugEvent{ResponseStatusCode: handshakeStatus}
	for {
		payload, err := s.next(timer.C)
		if payload == nil && (ctx.Err() != nil || err == context.Canceled) {
			route.attempt.NoteIssue("cancelled", 0)
			s.cancel(route)
			return
		}
		if err != nil {
			s.outcome.Stage = "read"
			stats.Error = "WebSocket closed before terminal event"
			if ctx.Err() != nil {
				stats.Error = ctx.Err().Error()
			} else if closeErr, ok := err.(*websocket.CloseError); ok {
				s.outcome.CloseCode = closeErr.Code
				// The peer-supplied close text may contain sensitive data.
				stats.Error += fmt.Sprintf(" (code %d)", closeErr.Code)
			}
			route.attempt.NoteIssue("ws_close", s.outcome.CloseCode)
			route.reportTransport(ctx, "closed", stats)
			s.outcome = *s.outcome.failure(ctx, "closed_before_terminal", err)
			if s.outcome.CloseCode == websocket.CloseMessageTooBig && !s.outcome.TextReceived && ctx.Err() == nil && (!s.explicit || s.prewarm) {
				s.outcome.Safety = ReplayNotStartedOnly
				s.outcome.Code = "message_too_large"
				s.outcome.NextTransport = "http"
			}
			writer.CloseWithError(&s.outcome)
			return
		}
		frame, kind := route.webSocketEventFrame(payload)
		if kind == "" || !s.acceptEvent(payload, kind) {
			route.attempt.NoteIssue("ws_protocol", 0)
			s.outcome.Stage = "protocol"
			s.outcome = *s.outcome.failure(ctx, "invalid_event", nil)
			stats.Error = "invalid WebSocket event"
			route.reportTransport(ctx, "closed", stats)
			writer.CloseWithError(&s.outcome)
			return
		}
		stats.TransportFrameCount++
		if next := s.candidate; next != nil {
			next.ServerOutputItems, next.outputs = evidence.Observe(kind, payload, codexContinuationMaxBytes-next.Bytes)
		}
		if kind == "response.usage.updated" || bytes.Contains(payload, []byte(`"usage"`)) && adapter.CodexTerminalEvent(kind) {
			s.usage = []byte(frame)
		}
		stats.TransportReadBytes += len(payload)
		name, terminal := codexWebSocketDiagnosticEvent(kind)
		if terminal == "failed" {
			route.attempt.NoteIssue("ws_terminal", s.outcome.Status)
		}
		if !seen[name] {
			seen[name] = true
			event := stats
			event.TransportEventName = name
			event.HasResponseID = s.responseID != ""
			event.TransportFrameType = "text"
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
				s.outcome.Stage = "terminal"
				s.outcome.Terminal = kind
				event.TransportQueue = s.shared.queueStats(s.inbox)
				if kind == "response.completed" && s.candidate != nil && s.candidate.ServerOutputItems == nil {
					event.TransportReason = evidence.RejectionReason()
				}
				route.reportTransport(ctx, terminal, event)
			}
		}
		recoverable := s.outcome.Code == "websocket_connection_limit_reached" || route.incremental && s.outcome.Code == "previous_response_not_found"
		if stats.TransportFrameCount == 1 && recoverable && !s.explicit && s.responseID == "" && s.outcome.Status != 401 && s.outcome.Status != 403 && s.outcome.Status != 429 {
			s.outcome.Safety = ReplayNotStartedOnly
			s.outcome.NextTransport = "websocket"
			writer.CloseWithError(&s.outcome)
			return
		}
		s.signalReady()
		if _, err := io.WriteString(writer, frame); err != nil {
			if errors.Is(s.shared.readError(), errCodexQueueOverflow) {
				s.outcome.Stage = "read"
				s.outcome = *s.outcome.failure(ctx, "queue_overflow", errCodexQueueOverflow)
				stats.TransportReason = "queue_overflow"
				stats.TransportQueue = s.shared.queueStats(s.inbox)
				stats.Error = "WebSocket receive queue remained full"
				route.reportTransport(ctx, "closed", stats)
				return
			}
			if terminal == "" {
				stats.Error = "WebSocket stream reader closed"
				route.reportTransport(ctx, "closed", stats)
				s.cancel(route)
			}
			return
		}
		if terminal != "" {
			return
		}
		timer.Reset(route.idle)
	}
}

// Keep the set of logged names bounded and independent of arbitrary peer text.
// Unknown events still go through the SSE bridge unchanged.
func codexWebSocketDiagnosticEvent(kind string) (name, terminal string) {
	if adapter.CodexTerminalEvent(kind) {
		if kind == "done" || kind == "response.done" || kind == "response.completed" {
			return kind, "completed"
		}
		return kind, "failed"
	}
	switch kind {
	case "response.created", "response.in_progress", "response.output_item.added",
		"response.output_text.delta", "response.function_call_arguments.delta",
		"response.reasoning_summary_text.delta":
		return kind, ""
	default:
		return "other", ""
	}
}

func (route codexTurnRoute) webSocketEventFrame(payload []byte) (string, string) {
	var envelope struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &envelope) != nil || strings.TrimSpace(envelope.Type) == "" || strings.ContainsAny(envelope.Type, "\r\n\x00") {
		return "", ""
	}
	kind := strings.ToLower(strings.TrimSpace(envelope.Type))
	payload = route.filterMetadata(kind, payload)
	var compact bytes.Buffer
	if json.Compact(&compact, payload) != nil {
		return "", ""
	}
	return fmt.Sprintf("event: %s\ndata: %s\n\n", kind, compact.Bytes()), kind
}

func (s *codexWebSocketStream) Read(p []byte) (int, error) { return s.reader.Read(p) }

func (s *codexWebSocketStream) Close() error {
	s.closeOnce.Do(func() { close(s.stop) })
	_ = s.reader.CloseWithError(io.EOF)
	// Do not race the caller's response reporter or the next attempt.
	<-s.done
	return nil
}
