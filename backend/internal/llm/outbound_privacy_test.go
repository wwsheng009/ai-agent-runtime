package llm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestOutboundPrivacyWire(t *testing.T) {
	sent := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent <- string(b)
		if strings.HasSuffix(r.URL.Path, "/compact") {
			fmt.Fprint(w, `{"output":[{"type":"compaction","encrypted_content":"opaque"}]}`)
		} else if strings.Contains(string(b), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"ok"},"index":0}]}

data: {"choices":[{"delta":{},"finish_reason":"stop","index":0}]}

data: [DONE]

`)
		} else {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	policy := privacy.Config{Rules: []privacy.Rule{{Pattern: "secret", Replacement: "MASK"}}}
	cards := map[string]agentconfig.ModelCapabilitySpec{"private": {PrivacyEnabled: new(true)}, "public": {PrivacyEnabled: new(false)}}
	config := ProviderConfig{Type: "openai", APIKey: "key", BaseURL: server.URL, Timeout: 5 * time.Second, DefaultModel: "private",
		Privacy: policy, ModelCapabilities: cards, ModelMappings: map[string]string{"alias": "private"}}
	direct, err := NewProvider(&config)
	require.NoError(t, err)
	selected := &SelectedResource{Provider: &ProviderResource{Name: "sample", Type: "openai", BaseURL: server.URL,
		Config: &agentconfig.Provider{Privacy: privacy.ProviderConfig{InheritRules: new(false), Rules: policy.Rules},
			GlobalPrivacy: &policy, ModelCapabilities: cards, ModelMappings: config.ModelMappings}}, KeyValue: "key"}
	gateway := NewGatewayClient(&gatewayTestResourceManager{selected: selected}, "private")
	messages := []types.Message{*types.NewSystemMessage("secret policy"), *types.NewUserMessage("secret input")}
	check := func(masked bool) {
		t.Helper()
		body := <-sent
		if masked {
			require.NotContains(t, body, "secret")
			require.Contains(t, body, "MASK input")
			require.Contains(t, body, "MASK policy")
		} else {
			require.Contains(t, body, "secret input")
			require.NotContains(t, body, "MASK")
		}
		require.Equal(t, "secret input", messages[1].Content)
	}
	for _, p := range []Provider{direct, gateway} {
		for _, model := range []string{"private", "ordinary", "public", "alias"} {
			_, err := p.Call(ctx, &LLMRequest{Model: model, Messages: messages})
			require.NoError(t, err)
			check(model == "private" || model == "alias")
		}
		req := &LLMRequest{Model: "private", Messages: messages, Stream: true}
		_, err = p.Call(ctx, req)
		require.NoError(t, err)
		check(true)
		stream, err := p.Stream(ctx, req)
		require.NoError(t, err)
		for chunk := range stream {
			require.Empty(t, chunk.Error)
		}
		check(true)
	}
	config.Type = "codex"
	selected.Provider.Type = "codex"
	compact, err := NewProvider(&config)
	require.NoError(t, err)
	for _, p := range []RemoteCompactionProvider{compact.(RemoteCompactionProvider), gateway} {
		_, err := p.RemoteCompact(ctx, RemoteCompactRequest{Model: "private", History: messages})
		require.NoError(t, err)
		check(true)
	}
}

func TestPrivacyLocalPolicyPrecedence(t *testing.T) {
	cfg := privacy.Config{Enabled: true}
	cards := map[string]agentconfig.ModelCapabilitySpec{"alias": {PrivacyEnabled: new(false)}, "real": {PrivacyEnabled: new(true)}, "*": {PrivacyEnabled: new(false)}, "other": {MaxTokens: 1}}
	require.False(t, resolvePrivacy(cfg, "alias", "real", cards).Enabled)
	require.True(t, resolvePrivacy(cfg, "unknown", "real", cards).Enabled)
	require.False(t, resolvePrivacy(cfg, "other", "other", cards).Enabled)
	require.True(t, resolvePrivacy(cfg, "other", "other").Enabled)
	require.False(t, resolvePrivacy(privacy.Config{}, "other", "other").Enabled)
	global := privacy.Config{Enabled: true}
	selected := &SelectedResource{Provider: &ProviderResource{
		Config:            agentconfig.Provider{Privacy: privacy.ProviderConfig{}, GlobalPrivacy: &global, ModelCapabilities: cards},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"alias": {MaxTokens: 100}},
	}}
	require.False(t, gatewayMessagePrivacy(selected, "alias", "real").Enabled)
	require.True(t, gatewayMessagePrivacy(selected, "unknown", "real").Enabled)

	localGlobal := privacy.Config{Enabled: true, Rules: []privacy.Rule{{Pattern: "global", Replacement: "g"}}}
	localProvider := &ProviderResource{
		Config: agentconfig.Provider{
			Privacy:       privacy.ProviderConfig{InheritRules: new(false), Rules: []privacy.Rule{{Pattern: "local", Replacement: "l"}}},
			GlobalPrivacy: &localGlobal,
		},
	}
	localSelected := &SelectedResource{Provider: localProvider}
	localPolicy := gatewayMessagePrivacy(localSelected, "other", "other")
	require.True(t, localPolicy.Enabled, "global switch enables providers using local rules")
	require.Equal(t, localProvider.Config.(agentconfig.Provider).Privacy.Rules, localPolicy.Rules)
	localGlobal.Enabled = false
	require.False(t, gatewayMessagePrivacy(localSelected, "other", "other").Enabled)
}

func TestPrivacyGatewayWebSocketWire(t *testing.T) {
	frame := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Error(err)
			return
		}
		frame <- string(data)
		_ = conn.WriteJSON(map[string]any{"type": "response.output_text.delta", "delta": "ok"})
		_ = conn.WriteJSON(map[string]any{"type": "response.completed"})
	}))
	defer server.Close()
	selected := &SelectedResource{Model: "sample", Provider: &ProviderResource{
		Type: "codex", BaseURL: server.URL,
		Privacy:           privacy.Config{Enabled: true, Rules: []privacy.Rule{{Kind: "regex", Pattern: "EMP-[0-9]+"}}},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"sample": {PreferWebsockets: new(true)}},
	}}
	client := NewGatewayClient(staticGatewayResourceManager{selected: selected}, "sample")
	client.SetTimeout(5 * time.Second)
	stream, err := client.Stream(t.Context(), &LLMRequest{Model: "sample", Stream: true, Messages: []types.Message{*types.NewUserMessage("EMP-42")}})
	require.NoError(t, err)
	for chunk := range stream {
		require.Empty(t, chunk.Error)
	}
	wire := <-frame
	require.Contains(t, wire, "[PRIVATE_1]")
	require.NotContains(t, wire, "EMP-42")
}
