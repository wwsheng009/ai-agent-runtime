package llm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const codexTurnHeader = "X-Codex-Turn-State"

// CodexTurnState belongs to one invocation of the tool loop, not the session
// or provider. Keep opaque routing tokens out of history, metadata and logs.
type CodexTurnState struct {
	tokens sync.Map // codexRouteKey -> first successful response's token
}

type codexTurnContextKey struct{}

func (s *CodexTurnState) WithContext(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, codexTurnContextKey{}, s)
}

type codexRouteKey struct {
	provider, model, endpoint string
	scope                     [sha256.Size]byte
	auth                      [sha256.Size]byte
}

type codexTurnRoute struct {
	state *CodexTurnState
	key   codexRouteKey
}

func codexRouteFor(req *http.Request, protocol, provider, model string) codexTurnRoute {
	state, _ := req.Context().Value(codexTurnContextKey{}).(*CodexTurnState)
	if state == nil || !strings.EqualFold(strings.TrimSpace(protocol), "codex") || req.Header.Get(codexTurnHeader) != "" {
		return codexTurnRoute{}
	}
	stable := req.Header.Clone()
	if stable.Get("Accept") == "text/event-stream" {
		stable.Del("Accept")
	}
	for _, key := range []string{"X-Codex-Turn-Metadata", "X-Client-Request-Id", "Traceparent", "Tracestate", "Content-Length", "Thread-Id", "X-Codex-Window-Id", "Originator", "X-Codex-Parent-Thread-Id", "X-Openai-Subagent"} {
		stable.Del(key)
	}
	sample, _ := req.Context().Value(codexSampleKey{}).(*codexSample)
	var owner string
	if sample != nil && sample.session.HasBusinessTurn() {
		owner = sample.session.ThreadID + "\x00" + sample.session.TurnID
		if sample.session.CompactStrategy != "" {
			owner += "\x00" + strconv.Itoa(sample.session.Epoch)
		}
	}
	var revision uint64
	if sample != nil && sample.host != nil && req.Context().Value(codexKeyID{}) == nil {
		revision = sample.host.revision(provider)
	}
	scope, _ := json.Marshal([]any{stable, owner, req.Context().Value(codexKeyID{}), revision})
	return codexTurnRoute{state, codexRouteKey{
		scope:    sha256.Sum256(scope),
		provider: provider, model: model, endpoint: req.URL.String(),
		auth: sha256.Sum256([]byte(req.Header.Get("Authorization"))),
	}}
}

func (r codexTurnRoute) token() string {
	if r.state != nil {
		if value, ok := r.state.tokens.Load(r.key); ok {
			return value.(string)
		}
	}
	return ""
}

func (r codexTurnRoute) capture(resp *http.Response) {
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return
	}
	r.captureToken(resp.Header.Get(codexTurnHeader))
}

func (r codexTurnRoute) captureToken(token string) {
	if r.state == nil || len(token) > 8*1024 || strings.TrimSpace(token) == "" {
		return
	}
	// Event metadata is JSON and has not gone through HTTP header parsing.
	for _, ch := range token {
		if ch < ' ' || ch > '~' {
			return
		}
	}
	r.state.tokens.LoadOrStore(r.key, token)
}

// CodexTurnHTTPClient adds turn routing only at the transport boundary. The
// caller's request, retry templates and redirect headers never contain the token.
func CodexTurnHTTPClient(client *http.Client, req *http.Request, protocol, provider, model string) *http.Client {
	return codexRouteFor(req, protocol, provider, model).client(client, req)
}

func (r codexTurnRoute) client(client *http.Client, req *http.Request) *http.Client {
	client = budgetClient(client, req)
	sample, _ := req.Context().Value(codexSampleKey{}).(*codexSample)
	fallback := sample != nil && sample.httpOnly
	if r.state == nil && !fallback {
		return client
	}
	if client == nil {
		client = http.DefaultClient
	}
	scoped := *client
	if fallback {
		scoped.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	if r.state == nil {
		return &scoped
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	scoped.Transport = codexTurnTransport{base, r}
	return &scoped
}

type codexTurnTransport struct {
	base  http.RoundTripper
	route codexTurnRoute
}

func (t codexTurnTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Response != nil || req.URL.String() != t.route.key.endpoint ||
		req.Context().Value(codexTurnContextKey{}) != t.route.state ||
		sha256.Sum256([]byte(req.Header.Get("Authorization"))) != t.route.key.auth {
		return t.base.RoundTrip(req)
	}
	if token := t.route.token(); token != "" {
		req = req.Clone(req.Context())
		req.Header.Set(codexTurnHeader, token)
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil && resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		t.route.capture(resp)
		if resp.Body != nil && strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			resp.Body = &codexTurnSSE{Closer: resp.Body, reader: bufio.NewReader(resp.Body), route: t.route}
		}
	}
	return resp, err
}

// Some Responses gateways relay the WebSocket metadata event over SSE instead
// of returning the routing header on the HTTP response. Remove only that field
// before teeing the stream to HTTP diagnostics. Do not inspect tool arguments.
func (r codexTurnRoute) filterMetadata(kind string, payload []byte) []byte {
	if kind != "response.metadata" && kind != "codex.response.metadata" && kind != "codex.rate_limits" {
		return payload
	}
	var event, headers map[string]json.RawMessage
	if json.Unmarshal(payload, &event) != nil || json.Unmarshal(event["headers"], &headers) != nil {
		return payload
	}
	changed := false
	for name, raw := range headers {
		if strings.EqualFold(name, codexTurnHeader) {
			var token string
			if json.Unmarshal(raw, &token) == nil {
				r.captureToken(token)
			}
			delete(headers, name)
			changed = true
		}
	}
	if !changed {
		return payload
	}
	event["headers"], _ = json.Marshal(headers)
	filtered, _ := json.Marshal(event)
	return filtered
}

type codexTurnSSE struct {
	io.Closer
	reader      *bufio.Reader
	route       codexTurnRoute
	frame       []byte
	offset      int
	passthrough bool
	err         error
}

func (s *codexTurnSSE) Read(p []byte) (int, error) {
	if s.offset == len(s.frame) {
		if s.err != nil || len(p) == 0 {
			return 0, s.err
		}
		// Buffer only small control events. Large deltas and image frames pass
		// through in bounded chunks; the adapter owns their actual decoding.
		s.frame, s.offset = s.frame[:0], 0
		for {
			line, err := s.reader.ReadSlice('\n')
			s.frame = append(s.frame, line...)
			if err != bufio.ErrBufferFull && (err != nil || len(bytes.TrimRight(line, "\r\n")) == 0) {
				if !s.passthrough && bytes.Contains(s.frame, []byte("response.metadata")) {
					s.frame = s.route.filterSSEMetadata(s.frame)
				}
				s.passthrough, s.err = false, err
				break
			}
			if len(s.frame) >= 64*1024 {
				s.passthrough = true
				break
			}
		}
	}
	n := copy(p, s.frame[s.offset:])
	s.offset += n
	if n == 0 {
		return 0, s.err
	}
	return n, nil
}

func (r codexTurnRoute) filterSSEMetadata(frame []byte) []byte {
	var data, other [][]byte
	var kind string
	for _, line := range bytes.Split(frame, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(value, []byte(" ")))
		} else if len(line) > 0 {
			if value, ok := bytes.CutPrefix(line, []byte("event:")); ok {
				kind = strings.TrimSpace(string(value))
			}
			other = append(other, line)
		}
	}
	payload := bytes.Join(data, []byte("\n"))
	var event struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &event) != nil {
		return frame
	}
	if event.Type != "" {
		kind = event.Type
	}
	filtered := r.filterMetadata(kind, payload)
	if bytes.Equal(filtered, payload) {
		return frame
	}
	other = append(other, append([]byte("data: "), filtered...), nil, nil)
	return bytes.Join(other, []byte("\n"))
}
