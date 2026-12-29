package runtimeserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	"github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestPrivacyStructuredSaveHotReloadWire(t *testing.T) {
	sent := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent <- string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	manager, err := bootstrap.NewManager(&bootstrap.Options{Config: cfg, ProviderConfigs: map[string]*llm.ProviderConfig{
		"alpha": {Type: "openai", DefaultModel: "sample", BaseURL: server.URL},
	}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("providers:\n  default_provider: alpha\n"), 0600))
	service := NewLocalConfigDocumentService(path)
	service.SetHotReloader(NewRuntimeConfigHotReloader(nil, nil, manager))
	rule := map[string]any{"kind": "regex", "pattern": "EMP-[0-9]+", "replacement": "safe"}
	model := map[string]any{"privacy_enabled": true}
	provider := map[string]any{
		"enabled": true, "protocol": "openai", "base_url": server.URL, "default_model": "sample",
		"privacy":            map[string]any{"inherit_rules": false, "rules": []any{rule}},
		"model_capabilities": map[string]any{"sample": model},
	}
	request := runtimeapi.ConfigDocumentSaveRequest{Mode: "structured", ChangedBy: "workspace_frontend", Parsed: map[string]any{
		"providers": map[string]any{"default_provider": "alpha", "items": map[string]any{"alpha": provider}},
	}}
	for _, enabled := range []bool{true, false, true} {
		model["privacy_enabled"] = enabled
		doc, err := service.SaveDocument(request)
		require.NoError(t, err)
		require.NotEmpty(t, doc.RuntimeImpact.AppliedPaths)
		_, err = manager.LLMRuntime().Call(t.Context(), &llm.LLMRequest{Provider: "alpha", Model: "sample", Messages: []types.Message{*types.NewUserMessage("EMP-29")}})
		require.NoError(t, err)
		raw := <-sent
		if enabled {
			require.NotContains(t, raw, "EMP-29")
			require.Contains(t, raw, "safe")
		} else {
			require.Contains(t, raw, "EMP-29")
		}
	}
	providers := request.Parsed.(map[string]any)["providers"].(map[string]any)
	global := map[string]any{"enabled": true, "rules": []any{rule}}
	providers["privacy"] = global
	provider["privacy"] = map[string]any{"inherit_rules": true}
	delete(provider, "model_capabilities")
	for _, enabled := range []bool{true, false} {
		global["enabled"] = enabled
		doc, saveErr := service.SaveDocument(request)
		require.NoError(t, saveErr)
		require.NotNil(t, doc.PrivacyDefaults)
		require.NotEmpty(t, doc.RuntimeImpact.AppliedPaths)
		_, callErr := manager.LLMRuntime().Call(t.Context(), &llm.LLMRequest{Provider: "alpha", Model: "sample", Messages: []types.Message{*types.NewUserMessage("EMP-29")}})
		require.NoError(t, callErr)
		wire := <-sent
		if enabled {
			require.NotContains(t, wire, "EMP-29")
			require.Contains(t, wire, "safe")
		} else {
			require.Contains(t, wire, "EMP-29")
		}
	}
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	rule["pattern"] = "private("
	_, err = service.SaveDocument(request)
	require.ErrorContains(t, err, "privacy.rules")
	require.NotContains(t, err.Error(), "private(")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestGlobalPrivacyPresetWire(t *testing.T) {
	const text = "Cookie: skey=sampleCookie; keep=yes\nAuthorization: Bearer " + "sampleToken.123\nend"
	const key = "example-auth"
	type capture struct{ auth, body string }
	sent := make(chan capture, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		sent <- capture{r.Header.Get("Authorization"), string(data)}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	manager, err := bootstrap.NewManager(&bootstrap.Options{Config: cfg, ProviderConfigs: map[string]*llm.ProviderConfig{
		"alpha": {Type: "openai", BaseURL: server.URL, DefaultModel: "ordinary"},
	}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("providers:\n  default_provider: alpha\n"), 0600))
	service := NewLocalConfigDocumentService(path)
	service.SetHotReloader(NewRuntimeConfigHotReloader(nil, nil, manager))
	provider := map[string]any{
		"protocol": "openai", "enabled": true, "api_key": key, "base_url": server.URL,
		"default_model": "ordinary", "privacy": map[string]any{"inherit_rules": true},
		"model_capabilities": map[string]any{
			"private": map[string]any{"privacy_enabled": true},
			"public":  map[string]any{"privacy_enabled": false},
		},
	}
	providers := map[string]any{"default_provider": "alpha", "items": map[string]any{"alpha": provider}}
	request := runtimeapi.ConfigDocumentSaveRequest{Mode: "structured", Parsed: map[string]any{"providers": providers}}
	check := func(model string, masked bool) {
		t.Helper()
		message := types.NewUserMessage(text)
		_, err := manager.LLMRuntime().Call(t.Context(), &llm.LLMRequest{
			Provider: "alpha", Model: model, Messages: []types.Message{*message},
		})
		require.NoError(t, err)
		got := <-sent
		require.Equal(t, "Bearer"+" "+key, got.auth)
		wire := got.body
		require.Contains(t, wire, "keep=yes")
		require.Contains(t, wire, "end")
		if masked {
			require.NotContains(t, wire, "sampleCookie")
			require.NotContains(t, wire, "sampleToken")
		} else {
			require.Contains(t, wire, "sampleCookie")
			require.Contains(t, wire, "sampleToken")
		}
	}
	doc, err := service.SaveDocument(request)
	require.NoError(t, err)
	require.NotNil(t, doc.PrivacyDefaults)
	require.False(t, doc.PrivacyDefaults.Enabled)
	check("ordinary", false)
	check("private", true)
	providers["privacy"] = map[string]any{"enabled": true, "rules": doc.PrivacyDefaults.Rules}
	_, err = service.SaveDocument(request)
	require.NoError(t, err)
	check("ordinary", true)
	check("public", false)
	providers["privacy"] = map[string]any{"enabled": true, "rules": []any{}}
	_, err = service.SaveDocument(request)
	require.NoError(t, err)
	check("private", false)
}
