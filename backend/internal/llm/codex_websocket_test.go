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
