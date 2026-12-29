package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type staticGatewayResourceManager struct {
	selected *SelectedResource
}

func (m staticGatewayResourceManager) SelectResource(RetryInfo) (*SelectedResource, error) {
	return m.selected, nil
}

func (staticGatewayResourceManager) RecordResult(*SelectedResource, bool, error, int, int64) {}

func TestOpenCodexWebSocketResponseStreamsResponseEvents(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "codex-test-agent/1" {
			t.Fatalf("User-Agent = %q", got)
		}
		if got := r.Header.Get("OpenAI-Beta"); got != "responses_websockets=2026-02-06" {
			t.Fatalf("OpenAI-Beta = %q", got)
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		_, payload, err := conn.ReadMessage()
		if err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		var request map[string]interface{}
		if err := json.Unmarshal(payload, &request); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		if request["type"] != "response.create" {
			t.Errorf("request type = %#v", request["type"])
		}
		_ = conn.WriteJSON(map[string]interface{}{"type": "response.created"})
		_ = conn.WriteJSON(map[string]interface{}{"type": "response.output_text.delta", "delta": "hello"})
		_ = conn.WriteJSON(map[string]interface{}{"type": "response.completed"})
	}))
	defer server.Close()

	prefer := true
	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		APIKey:       "test-key",
		Headers:      map[string]string{"User-Agent": "codex-test-agent/1"},
		DefaultModel: "gpt-test",
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-test": {PreferWebsockets: &prefer},
		},
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	wrapper := provider.(*ProviderWrapper)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-test","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "codex-test-agent/1")
	response, err := wrapper.openCodexWebSocketResponse(req.Context(), req.URL.String(), []byte(`{"model":"gpt-test","stream":true}`), req.Header)
	if err != nil {
		t.Fatalf("openCodexWebSocketResponse: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "response.output_text.delta") || !strings.Contains(string(body), "response.completed") {
		t.Fatalf("unexpected SSE bridge body: %s", body)
	}
}

func TestWebsocketURLConvertsHTTPAndHTTPS(t *testing.T) {
	for raw, want := range map[string]string{
		"http://example.com/v1/responses":  "ws://example.com/v1/responses",
		"https://example.com/v1/responses": "wss://example.com/v1/responses",
	} {
		got, err := websocketURL(raw)
		if err != nil {
			t.Fatalf("websocketURL(%q): %v", raw, err)
		}
		if got != want {
			t.Fatalf("websocketURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestGatewayStreamingRequestUsesCodexWebSocketAndBetaHeader(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("OpenAI-Beta"); got != "responses_websockets=2026-02-06" {
			t.Errorf("OpenAI-Beta = %q", got)
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		_ = conn.WriteJSON(map[string]interface{}{"type": "response.completed"})
	}))
	defer server.Close()

	prefer := true
	selected := &SelectedResource{Provider: &ProviderResource{
		Type:    "codex",
		BaseURL: server.URL,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-test": {PreferWebsockets: &prefer},
		},
	}}
	gateway := &GatewayClient{defaultTimeout: time.Second}
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-test","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := gateway.doStreamingRequest(&http.Client{Timeout: time.Second}, req, []byte(`{"model":"gpt-test","stream":true}`), "gpt-test", selected)
	if err != nil {
		t.Fatalf("doStreamingRequest: %v", err)
	}
	defer response.Body.Close()
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatalf("read websocket response: %v", err)
	}
}

func TestGatewayStreamingRequestFallsBackToHTTPAfterWebSocketRejection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			w.WriteHeader(http.StatusUpgradeRequired)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	prefer := true
	selected := &SelectedResource{Provider: &ProviderResource{
		Type:    "codex",
		BaseURL: server.URL,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-test": {PreferWebsockets: &prefer},
		},
	}}
	gateway := &GatewayClient{defaultTimeout: time.Second}
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-test","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	var events []HTTPDebugEvent
	req = req.WithContext(WithHTTPDebugReporter(req.Context(), func(event HTTPDebugEvent) {
		events = append(events, event)
	}))
	response, err := gateway.doStreamingRequest(&http.Client{Timeout: time.Second}, req, []byte(`{"model":"gpt-test","stream":true}`), "gpt-test", selected)
	if err != nil {
		t.Fatalf("doStreamingRequest fallback: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("fallback status = %d", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read fallback response: %v", err)
	}
	if !strings.Contains(string(body), "[DONE]") {
		t.Fatalf("fallback body = %q", body)
	}
	require.Len(t, events, 3)
	require.Equal(t, "gateway_client", events[1].Source)
	require.Equal(t, "fallback", events[1].TransportEvent)
	require.Equal(t, http.StatusUpgradeRequired, events[1].ResponseStatusCode)
	require.Equal(t, "http", events[2].Transport)
	require.Equal(t, "selected", events[2].TransportEvent)
}

func TestGatewayStreamUsesWebSocketForSelectedCodexModel(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "gateway-model-agent/1" {
			t.Errorf("User-Agent = %q", got)
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		_ = conn.WriteJSON(map[string]interface{}{"type": "response.output_text.delta", "delta": "gateway websocket"})
		_ = conn.WriteJSON(map[string]interface{}{"type": "response.completed"})
	}))
	defer server.Close()

	prefer := true
	selected := &SelectedResource{Model: "gpt-test", Provider: &ProviderResource{
		Type:    "codex",
		BaseURL: server.URL,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-test": {UserAgent: "gateway-model-agent/1", PreferWebsockets: &prefer},
		},
	}}
	gateway := NewGatewayClient(staticGatewayResourceManager{selected: selected}, "gpt-test")
	gateway.SetTimeout(time.Second)
	chunks, err := gateway.Stream(context.Background(), &LLMRequest{Model: "gpt-test", Messages: []types.Message{{Role: "user", Content: "hello"}}, Stream: true})
	if err != nil {
		t.Fatalf("GatewayClient.Stream: %v", err)
	}
	var content strings.Builder
	for chunk := range chunks {
		if chunk.Type == EventTypeText {
			content.WriteString(chunk.Content)
		}
		if chunk.Type == EventTypeError {
			t.Fatalf("stream error: %s", chunk.Error)
		}
	}
	if !strings.Contains(content.String(), "gateway websocket") {
		t.Fatalf("stream content = %q", content.String())
	}
}

func collectWebSocketTransportEvents(t *testing.T, frames ...string) []HTTPDebugEvent {
	t.Helper()
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		var request struct{ Type string }
		if err := conn.ReadJSON(&request); err != nil || request.Type != "response.create" {
			t.Errorf("read request: %v, type=%q", err, request.Type)
			return
		}
		for _, frame := range frames {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
				t.Errorf("write: %v", err)
				return
			}
		}
	}))
	defer server.Close()

	prefer := true
	provider, err := NewProvider(&ProviderConfig{
		Name:    "mdkj",
		Type:    "codex",
		BaseURL: server.URL,
		APIKey:  "test-key",
		Timeout: time.Second,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-6.1-sol": {PreferWebsockets: &prefer},
		},
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	var events []HTTPDebugEvent
	ctx := WithHTTPDebugReporter(context.Background(), func(event HTTPDebugEvent) {
		events = append(events, event)
	})
	ctx = withHTTPDebugRetryAttempt(ctx, 1, 2)
	const body = `{"model":"gpt-6.1-sol","stream":true,"input":"private-prompt"}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses?key=private-token", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer private-key")
	response, err := provider.(*ProviderWrapper).doStreamingRequest(server.Client(), req, []byte(body), "gpt-6.1-sol")
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(t, response.Body.Close())
	if err != nil {
		require.True(t, ReplayBlocked(err), "%v", err)
	}
	require.NotEmpty(t, events)
	require.NotEmpty(t, events[0].ProviderRequestID)
	encoded, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "private-")
	for _, event := range events {
		require.Equal(t, "websocket", event.Transport)
		require.Equal(t, "transport", event.Phase)
		require.Equal(t, "provider_wrapper", event.Source)
		require.Equal(t, "mdkj", event.Provider)
		require.Equal(t, "gpt-6.1-sol", event.Model)
		require.Equal(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", event.URL)
		require.Equal(t, events[0].ProviderRequestID, event.ProviderRequestID)
		require.Empty(t, event.RequestBodyRaw)
		require.Empty(t, event.ResponseBodyRaw)
	}
	return events
}

func TestProviderWebSocketReportsVerifiedTransportLifecycle(t *testing.T) {
	const created = `{"type":"response.created"}`
	const delta = `{"type":"response.output_text.delta","delta":"private-output"}`
	const completed = `{"type":"response.completed"}`
	events := collectWebSocketTransportEvents(t, created, delta, delta, completed)
	var sequence []string
	for _, event := range events {
		sequence = append(sequence, event.TransportEvent+":"+event.TransportEventName)
	}
	require.Equal(t, []string{
		"attempt:", "handshake_succeeded:", "write_succeeded:response.create",
		"read:response.created", "verified:response.created", "read:response.output_text.delta",
		"read:response.completed", "completed:response.completed",
	}, sequence)
	require.Equal(t, http.MethodGet, events[0].Method)
	require.Equal(t, http.StatusSwitchingProtocols, events[1].ResponseStatusCode)
	require.Equal(t, "text", events[2].TransportFrameType)
	require.Positive(t, events[2].TransportFrameBytes)
	require.True(t, events[4].TransportVerified)
	require.Equal(t, 1, events[4].TransportFrameCount)
	last := events[len(events)-1]
	require.True(t, last.TransportVerified)
	require.Equal(t, 4, last.TransportFrameCount)
	require.Equal(t, len(created)+2*len(delta)+len(completed), last.TransportReadBytes)
}

func TestProviderWebSocketRedactsCodexResponseID(t *testing.T) {
	completed := `{"type":"response.completed","response":{"id":"private-response","status":"completed","output":[]}}`
	events := collectWebSocketTransportEvents(t, completed)

	last := events[len(events)-1]
	require.Equal(t, "completed", last.TransportEvent)
	require.True(t, last.HasResponseID)
	encoded, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"provider_response_id"`)
}

func TestProviderWebSocketReportsNoFalseSuccess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		frames   []string
		end      string
		verified bool
	}{
		{"no reply", nil, "closed", false},
		{"malformed", []string{`not-json`}, "closed", false},
		{"unknown", []string{`{"type":"private-name"}`, `{"type":"response.metadata"}`}, "closed", false},
		{"error only", []string{`{"type":"error","message":"private-error"}`}, "failed", false},
		{"failed after creation", []string{`{"type":"response.created"}`, `{"type":"response.failed"}`}, "failed", true},
		{"incomplete", []string{`{"type":"response.incomplete"}`}, "failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := collectWebSocketTransportEvents(t, tc.frames...)
			require.Equal(t, tc.end, events[len(events)-1].TransportEvent)
			require.Equal(t, tc.verified, events[len(events)-1].TransportVerified)
			for _, event := range events {
				require.NotEqual(t, "completed", event.TransportEvent)
				if !tc.verified {
					require.False(t, event.TransportVerified)
					require.NotEqual(t, "verified", event.TransportEvent)
				}
			}
		})
	}
}

func TestProviderWebSocketReportsFallbackAfterUpgradeRejection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			w.WriteHeader(http.StatusUpgradeRequired)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	prefer := true
	provider, err := NewProvider(&ProviderConfig{
		Name:    "mdkj",
		Type:    "codex",
		BaseURL: server.URL,
		Timeout: time.Second,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-6.1-sol": {PreferWebsockets: &prefer},
		},
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	var events []HTTPDebugEvent
	ctx := WithHTTPDebugReporter(context.Background(), func(event HTTPDebugEvent) {
		events = append(events, event)
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-6.1-sol","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.(*ProviderWrapper).doStreamingRequest(
		&http.Client{Timeout: time.Second},
		req,
		[]byte(`{"model":"gpt-6.1-sol","stream":true}`),
		"gpt-6.1-sol",
	)
	if err != nil {
		t.Fatalf("doStreamingRequest fallback: %v", err)
	}
	defer response.Body.Close()
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatalf("read fallback response: %v", err)
	}

	var sawFallback, sawHTTPSelected, sawVerified bool
	for _, event := range events {
		switch {
		case event.Transport == "websocket" && event.TransportEvent == "fallback":
			sawFallback = event.ResponseStatusCode == http.StatusUpgradeRequired &&
				strings.Contains(event.Error, "426")
		case event.Transport == "http" && event.TransportEvent == "selected":
			sawHTTPSelected = true
		case event.Transport == "websocket" && event.TransportVerified:
			sawVerified = true
		}
	}
	if !sawFallback || !sawHTTPSelected {
		t.Fatalf("missing fallback evidence: fallback=%t http_selected=%t events=%+v", sawFallback, sawHTTPSelected, events)
	}
	if sawVerified {
		t.Fatalf("HTTP fallback was incorrectly marked as verified WebSocket: %+v", events)
	}
}
