package agentconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/buildinfo"
)

func TestCodexWebSocketValidation(test *testing.T) {
	enabled, disabled := true, false
	for _, setting := range []CodexWebSocketConfig{
		{Reuse: &disabled, Startup: "connect"}, {Reuse: &disabled, Startup: "prewarm"},
		{Startup: "wrong"}, {Reuse: &disabled, Incremental: &enabled},
		{ConnectTimeout: -time.Second}, {StreamIdleTimeout: -time.Second},
	} {
		require.Error(test, (CodexConfig{Websocket: setting}).Validate("codex"))
	}
	for _, tc := range []struct {
		config             CodexWebSocketConfig
		reuse, incremental bool
		startup            string
	}{
		{CodexWebSocketConfig{}, true, true, "prewarm"},
		{CodexWebSocketConfig{Reuse: &disabled}, false, false, "off"},
		{CodexWebSocketConfig{Incremental: &disabled}, true, false, "prewarm"},
		{CodexWebSocketConfig{Startup: "off"}, true, true, "off"},
		{CodexWebSocketConfig{Startup: " CONNECT ", Incremental: &enabled}, true, true, "connect"},
	} {
		require.NoError(test, (CodexConfig{Websocket: tc.config}).Validate("codex"))
		require.Equal(test, tc.reuse, tc.config.ReuseEnabled())
		require.Equal(test, tc.incremental, tc.config.IncrementalEnabled())
		require.Equal(test, tc.startup, tc.config.StartupMode())
	}
	require.Error(test, (CodexConfig{Websocket: CodexWebSocketConfig{Reuse: &enabled}}).Validate("openai"))
	path := filepath.Join(test.TempDir(), "config.yaml")
	require.NoError(test, os.WriteFile(path, []byte("providers:\n  items:\n    p:\n      protocol: codex\n      codex:\n        identity_mode: headers\n"), 0600))
	settings := CodexWebSocketConfig{Reuse: &enabled, ConnectTimeout: time.Second, StreamIdleTimeout: time.Minute, Startup: "off"}
	saved, err := UpdateProviderConfig(path, ProviderConfigUpdate{Name: "p", CodexWebsocket: &settings})
	require.NoError(test, err)
	require.Equal(test, settings, saved.Codex.Websocket)
	require.Equal(test, "headers", saved.Codex.IdentityMode)
	settings = CodexWebSocketConfig{Incremental: &disabled}
	saved, err = UpdateProviderConfig(path, ProviderConfigUpdate{Name: "p", CodexWebsocket: &settings})
	require.NoError(test, err)
	require.Equal(test, settings, saved.Codex.Websocket)
	raw, err := os.ReadFile(path)
	require.NoError(test, err)
	require.NotContains(test, string(raw), "reuse:")
	require.NotContains(test, string(raw), "startup:")
	require.Contains(test, string(raw), "incremental: false")
}

func TestCodexInternalReplaySurvivesWebsocketUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := "providers:\n  items:\n    p:\n      protocol: codex\n      codex:\n        supports_internal_replay: false\n"
	require.NoError(t, os.WriteFile(path, []byte(data), 0600))
	saved, err := UpdateProviderConfig(path, ProviderConfigUpdate{Name: "p", CodexSupportsWebsockets: new(true)})
	require.NoError(t, err)
	require.NotNil(t, saved.Codex.SupportsInternalReplay)
	require.False(t, saved.Codex.InternalReplayEnabled("https://api.openai.com", "/v1/responses"))
	require.ErrorContains(t, saved.Codex.Validate("openai"), "supports_internal_replay")
}

func TestCodexIdentityEffectiveHeaders(t *testing.T) {
	t.Setenv(buildinfo.OriginatorOverrideEnv, "test-client")
	full := CodexConfig{IdentityMode: "full"}
	for _, name := range []string{"Originator", " X-Codex-Parent-Thread-Id ", "X-Codex-Window-Id", "x-codex-turn-metadata", "X-OpenAI-Subagent"} {
		headers := map[string]string{name: "not-the-projection"}
		err := full.Validate("codex", headers)
		require.ErrorContains(t, err, strings.TrimSpace(strings.ToLower(name)))
		require.NotContains(t, err.Error(), "not-the-projection")
		for _, mode := range []string{"", "legacy", "headers"} {
			require.NoError(t, (CodexConfig{IdentityMode: mode}).Validate("codex", headers))
		}
	}
	global := map[string]string{"Originator": "different-client"}
	for _, client := range []string{"test-client", HeaderTemplateClient} {
		require.NoError(t, full.Validate("codex", global, map[string]string{
			"ORIGINATOR": client, "X-Codex-Parent-Thread-Id": HeaderTemplateParentSessionID,
			"Thread-Id": "route", "Session-Id": "key", "X-Client-Request-Id": "request",
		}))
	}
	require.Error(t, full.Validate("codex", map[string]string{"Originator": "{provider}"}))
	require.Error(t, full.Validate("codex", map[string]string{"X-Codex-Window-Id": "{session_id}:0"}))
}

func TestCodexIdentityProviderUpdateChecksGlobalHeaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	before := []byte("providers:\n  headers:\n    X-Codex-Window-Id: fixed\n  items:\n    p:\n      protocol: codex\n")
	require.NoError(t, os.WriteFile(path, before, 0600))
	mode := "full"
	_, err := UpdateProviderConfig(path, ProviderConfigUpdate{Name: "p", CodexIdentityMode: &mode})
	require.ErrorContains(t, err, "x-codex-window-id")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestUpdateProviderConfig_CreatesProviderAndPreservesSections(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := strings.TrimSpace(`
server:
  name: test
custom_section:
  keep: true
`)
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	models := []string{"gpt-4.1-mini", "gpt-4.1-mini", "gpt-5"}
	updated, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name:               "alpha",
		SetDefaultProvider: true,
		Enabled:            boolPtr(true),
		Protocol:           stringPtr("openai"),
		BaseURL:            stringPtr("https://api.example.com"),
		APIPath:            stringPtr("/v1/chat/completions"),
		ForwardURL:         stringPtr("/v1/chat/completions"),
		APIKey:             stringPtr("sk-test"),
		APIKeyRef:          stringPtr("alpha-key"),
		SupportedModels:    &models,
		DefaultModel:       stringPtr("gpt-4.1-mini"),
		AuthMode:           stringPtr("api_key"),
		ModelsPath:         stringPtr("/v1/models"),
		ModelsVerifiedAt:   stringPtr("2026-05-02T00:00:00Z"),
		SupportTypes:       &[]string{"openai", "openai"},
		MaxTokensLimit:     intPtr(10000),
	})
	if err != nil {
		t.Fatalf("UpdateProviderConfig: %v", err)
	}
	if updated == nil || updated.Protocol != "openai" || updated.DefaultModel != "gpt-4.1-mini" || updated.APIPath != "/v1/chat/completions" || updated.ForwardURL != "/v1/chat/completions" || updated.MaxTokensLimit != 10000 {
		t.Fatalf("unexpected provider: %+v", updated)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(content)
	for _, expected := range []string{
		"server:",
		"custom_section:",
		"default_provider: alpha",
		"alpha:",
		"protocol: openai",
		"api_path: /v1/chat/completions",
		"forward_url: /v1/chat/completions",
		"api_key: sk-test",
		"api_key_ref: alpha-key",
		"supported_models:",
		"support_types:",
		"max_tokens_limit: 10000",
		"- gpt-4.1-mini",
		"- gpt-5",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in updated file:\n%s", expected, text)
		}
	}
}

func TestUpdateProviderConfig_WritesModelCapabilities(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := "providers:\n  items: {}\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	capabilities := map[string]ModelCapabilitySpec{
		"*": {
			InputModalities: []string{"text"},
			ReasoningModel:  true,
			ReasoningEfforts: []string{
				"low",
				"medium",
				"high",
				"xhigh",
				"none",
			},
			ReasoningEffortBudgets: map[string]int{
				"none": 0,
				"low":  0,
			},
		},
		"gpt-5.4": {
			MaxContextTokens:      270000,
			UserAgent:             "gpt-model-agent/1",
			PreferWebsockets:      boolPtr(false),
			AutoCompactMode:       CompactModeDeterministic,
			SupportsRemoteCompact: new(false),
			NativeTools: NativeToolCapabilities{WebSearch: &NativeWebSearchCapability{
				Supported: true, Enabled: boolPtr(false), Protocol: "responses",
			}},
		},
	}
	updated, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name:              "codex",
		ModelCapabilities: &capabilities,
	})
	if err != nil {
		t.Fatalf("UpdateProviderConfig: %v", err)
	}
	if len(updated.ModelCapabilities) != 2 || !updated.ModelCapabilities["*"].ReasoningModel {
		t.Fatalf("unexpected model capabilities: %+v", updated.ModelCapabilities)
	}
	if updated.ModelCapabilities["gpt-5.4"].UserAgent != "gpt-model-agent/1" || updated.ModelCapabilities["gpt-5.4"].PreferWebsockets == nil || *updated.ModelCapabilities["gpt-5.4"].PreferWebsockets {
		t.Fatalf("transport capabilities did not round-trip in memory: %+v", updated.ModelCapabilities["gpt-5.4"])
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(content)
	for _, expected := range []string{
		"model_capabilities:",
		"web_search:",
		"enabled: false",
		"protocol: responses",
		"reasoning_model: true",
		"reasoning_efforts:",
		"reasoning_effort_budgets:",
		"none: 0",
		"- xhigh",
		"- none",
		"max_context_tokens: 270000",
		"user_agent: gpt-model-agent/1",
		"prefer_websockets: false",
		"supports_remote_compact: false",
		"auto_compact_mode: deterministic",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in updated file:\n%s", expected, text)
		}
	}
}

func TestUpdateProviderConfig_AutoCompactRoundMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	caps := map[string]ModelCapabilitySpec{
		"legacy":    {AutoCompactRoundLimit: 8},
		"auto":      {AutoCompactMode: "auto"},
		"summary":   {AutoCompactMode: "summary"},
		"custom":    {AutoCompactMode: "custom", AutoCompactPrompt: "交接：\n保留文件路径", AutoCompactResumePrompt: "读取 {{file}} 继续"},
		"own-path":  {AutoCompactMode: "custom", AutoCompactPrompt: "  写入 notes/next.md\n", AutoCompactResumePrompt: "读取 notes/next.md 继续\n"},
		"opt-out":   {SupportsRemoteCompact: new(false)},
		"opt-in":    {SupportsRemoteCompact: new(true)},
		"mode-only": {AutoCompactRoundMode: "turn"},
		"*":         {AutoCompactRoundLimit: 12, AutoCompactRoundMode: "request", AutoCompactMode: "native"},
	}
	if _, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name: "round-test", ModelCapabilities: &caps,
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := InitGlobalConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded := cfg.Providers.Items["round-test"].ModelCapabilities
	for name, want := range caps {
		got, ok := loaded[name]
		if a, b := got.SupportsRemoteCompact, want.SupportsRemoteCompact; (a == nil) != (b == nil) || (a != nil && *a != *b) {
			t.Errorf("%s: supports_remote_compact changed on reload", name)
		}
		if !ok || got.AutoCompactRoundLimit != want.AutoCompactRoundLimit ||
			got.AutoCompactRoundMode != want.AutoCompactRoundMode || got.AutoCompactMode != want.AutoCompactMode ||
			got.AutoCompactPrompt != want.AutoCompactPrompt || got.AutoCompactResumePrompt != want.AutoCompactResumePrompt {
			t.Errorf("%s: reloaded capability = %+v, want %+v", name, got, want)
		}
	}
}

func TestCustomHandoffRequiresPrompts(t *testing.T) {
	for _, spec := range []ModelCapabilitySpec{
		{AutoCompactMode: "custom", AutoCompactResumePrompt: "read {{file}}"},
		{AutoCompactMode: " CUSTOM ", AutoCompactPrompt: "write a note", AutoCompactResumePrompt: " \n"},
	} {
		caps := map[string]ModelCapabilitySpec{"m": spec}
		cfg := Config{}
		cfg.Providers.Items = map[string]Provider{"p": {ModelCapabilities: caps}}
		if err := ValidateConfig(&cfg); err == nil || !strings.Contains(err.Error(), "providers.items.p.model_capabilities.m.auto_compact_") {
			t.Fatalf("missing model-scoped prompt validation: %v", err)
		}
	}
}

func TestInvalidAutoCompactModeRejectedBeforeSaveAndOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, mode := range []string{"local", "remote", "aggressive", "handoff"} {
		caps := map[string]ModelCapabilitySpec{"m": {AutoCompactMode: mode}}
		var cfg Config
		cfg.Providers.Items = map[string]Provider{"p": {ModelCapabilities: caps}}
		if err := ValidateConfig(&cfg); err == nil || !strings.Contains(err.Error(), "providers.items.p.model_capabilities.m.auto_compact_mode") {
			t.Errorf("validation for %q: %v", mode, err)
		}
		if _, err := UpdateProviderConfig(path, ProviderConfigUpdate{Name: "p", ModelCapabilities: &caps}); err == nil {
			t.Errorf("unexpectedly saved mode %q", mode)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("invalid update should not create config: %v", err)
	}
}

func TestUpdateProviderConfig_WritesAndClearsHeaders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := strings.TrimSpace(`
providers:
  items:
    alpha:
      enabled: true
      protocol: openai
      headers:
        x-opencode-session: "{session_id}"
        x-custom: "old"
`)
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	headers := map[string]string{
		"x-opencode-session": "{session_id}",
		"x-opencode-client":  "aicli",
		"X-Custom":           "new-value",
	}
	updated, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name:    "alpha",
		Headers: &headers,
	})
	if err != nil {
		t.Fatalf("UpdateProviderConfig: %v", err)
	}
	if len(updated.Headers) != 3 {
		t.Fatalf("unexpected headers: %+v", updated.Headers)
	}
	if updated.Headers["X-Custom"] != "new-value" || updated.Headers["x-opencode-client"] != "aicli" {
		t.Fatalf("headers mismatch: %+v", updated.Headers)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(content)
	for _, expected := range []string{
		"headers:",
		"x-opencode-client: aicli",
		"X-Custom: new-value",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in updated file:\n%s", expected, text)
		}
	}

	// 清空：非 nil 空 map 移除 headers 节点。
	empty := map[string]string{}
	updated, err = UpdateProviderConfig(path, ProviderConfigUpdate{Name: "alpha", Headers: &empty})
	if err != nil {
		t.Fatalf("UpdateProviderConfig clear: %v", err)
	}
	if len(updated.Headers) != 0 {
		t.Fatalf("headers not cleared: %+v", updated.Headers)
	}
	content, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if strings.Contains(string(content), "headers:") {
		t.Fatalf("headers node not removed:\n%s", content)
	}

	// nil 不修改。
	updated, err = UpdateProviderConfig(path, ProviderConfigUpdate{Name: "alpha"})
	if err != nil {
		t.Fatalf("UpdateProviderConfig nil headers: %v", err)
	}
	if len(updated.Headers) != 0 {
		t.Fatalf("nil headers must not modify: %+v", updated.Headers)
	}
}

func TestUpdateProviderConfig_EditsOnlyProvidedFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := strings.TrimSpace(`
providers:
  default_provider: alpha
  items:
    alpha:
      enabled: true
      protocol: openai
      base_url: https://old.example.com
      api_key: ${OPENAI_API_KEY}
      extra_field: keep-me
      supported_models:
        - old-model
      default_model: old-model
`)
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	models := []string{"new-model"}
	updated, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name:            "alpha",
		BaseURL:         stringPtr("https://new.example.com"),
		SupportedModels: &models,
		DefaultModel:    stringPtr("new-model"),
	})
	if err != nil {
		t.Fatalf("UpdateProviderConfig: %v", err)
	}
	if updated.BaseURL != "https://new.example.com" || updated.APIKey != "${OPENAI_API_KEY}" {
		t.Fatalf("unexpected provider after partial edit: %+v", updated)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(content)
	for _, expected := range []string{
		"base_url: https://new.example.com",
		"api_key: ${OPENAI_API_KEY}",
		"extra_field: keep-me",
		"- new-model",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in updated file:\n%s", expected, text)
		}
	}
}

func TestUpdateProviderConfig_WritesSiteTypeAndAccount(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := "providers:\n  items: {}\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	remaining := 12.34
	used := 7.66
	limit := 20.0
	totalRequests := int64(128)
	scores := map[string]int{"sub2api": 12, "new-api": 0}
	account := &ProviderAccountSnapshot{
		Source:         "v1_usage",
		Mode:           "quota_limited",
		Currency:       "USD",
		QuotaRemaining: &remaining,
		QuotaUsed:      &used,
		QuotaLimit:     &limit,
		PlanName:       "pro",
		Usage: &ProviderAccountUsage{
			TotalRequests: &totalRequests,
			TotalCost:     &used,
		},
		FetchedAt: "2026-07-29T12:00:05Z",
	}
	updated, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name:               "my-sub2api",
		Protocol:           stringPtr("openai"),
		BaseURL:            stringPtr("https://example.com"),
		SiteType:           stringPtr("sub2api"),
		SiteTypeConfidence: stringPtr("high"),
		SiteTypeDetectedAt: stringPtr("2026-07-29T12:00:00Z"),
		SiteTypeScores:     &scores,
		Account:            account,
	})
	if err != nil {
		t.Fatalf("UpdateProviderConfig: %v", err)
	}
	if updated.SiteType != "sub2api" || updated.Account == nil || updated.Account.QuotaRemaining == nil || *updated.Account.QuotaRemaining != 12.34 {
		t.Fatalf("unexpected provider account fields: %+v", updated)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(content)
	for _, expected := range []string{
		"site_type: sub2api",
		"site_type_confidence: high",
		"site_type_scores:",
		"sub2api: 12",
		"account:",
		"source: v1_usage",
		"quota_remaining: 12.34",
		"total_requests: 128",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in updated file:\n%s", expected, text)
		}
	}
}

func TestUpdateProviderConfig_OAuthRemovesAPIKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := strings.TrimSpace(`
providers:
  items:
    codex:
      enabled: true
      protocol: codex
      base_url: https://chatgpt.com/backend-api/codex
      api_key: old-secret
`)
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	updated, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name:      "codex",
		APIKey:    stringPtr(""),
		APIKeyRef: stringPtr(""),
		AuthMode:  stringPtr("oauth"),
		AuthRef:   stringPtr("codex_default"),
	})
	if err != nil {
		t.Fatalf("UpdateProviderConfig: %v", err)
	}
	if updated.APIKey != "" || updated.AuthMode != "oauth" || updated.AuthRef != "codex_default" {
		t.Fatalf("unexpected oauth provider: %+v", updated)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if strings.Contains(string(content), "old-secret") || strings.Contains(string(content), "api_key:") {
		t.Fatalf("expected api_key to be removed:\n%s", string(content))
	}
}

func boolPtr(v bool) *bool {
	return &v
}

func intPtr(v int) *int {
	return &v
}

func TestCodexRequestProfile(t *testing.T) {
	for _, version := range []string{"", "v1", "v2"} {
		require.NoError(t, (CodexConfig{RemoteCompaction: version}).Validate("codex"))
	}
	require.ErrorContains(t, (CodexConfig{RemoteCompaction: "auto"}).Validate("codex"), "remote_compaction")
	require.ErrorContains(t, (CodexConfig{RemoteCompaction: "v2"}).Validate("openai"), "requires codex protocol")
	for _, profile := range []string{"", "legacy", "cli"} {
		require.NoError(t, (CodexConfig{RequestProfile: profile}).Validate("codex"))
	}
	require.ErrorContains(t, (CodexConfig{RequestProfile: "full"}).Validate("codex"), "request_profile")
	require.ErrorContains(t, (CodexConfig{RequestProfile: "cli"}).Validate("openai"), "requires codex protocol")
}
