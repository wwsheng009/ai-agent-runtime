package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimebootstrap "github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// 配置管理端点（/web/api/config*）测试
// ---------------------------------------------------------------------------

const webConfigTestYAML = `providers:
  default_provider: alpha
  headers:
    user-agent: "global-ua/1.0"
  items:
    alpha:
      enabled: true
      protocol: openai
      base_url: https://api.example.com
      api_path: /v1/chat/completions
      api_key: test-secret-123
      api_key_ref: authref-alpha
      auth_mode: api_key
      auth_ref: oauth-alpha
      forward_url: https://fw.example.com/v1
      proxy:
        enabled: true
        http: http://127.0.0.1:7890
        https: http://127.0.0.1:7890
        no_proxy: localhost,127.0.0.1
      headers:
        x-opencode-session: "{session_id}"
        x-custom: "alpha-value"
      default_model: gpt-4o
      supported_models:
        - gpt-4o
        - gpt-4o-mini
      model_capabilities:
        gpt-4o:
          reasoning_model: true
          reasoning_efforts: [low, medium, high]
          default_reasoning_effort: medium
        gpt-4o-mini:
          reasoning_model: false
          reasoning_efforts: [low, medium]
    beta:
      enabled: false
      protocol: anthropic
      default_model: claude-3-5-sonnet
aicli:
  chat:
    default_provider: alpha
    default_model: gpt-4o
    reasoning_effort: medium
`

// withWebConfigTestSession 写临时配置文件并注册带 ConfigFilePath 的会话。
// home 与系统预设目录隔离到临时目录，避免真实 ~/.aicli/presets.yaml 的
// preset 合并污染快照断言。
func withWebConfigTestSession(t *testing.T, yamlContent string) string {
	t.Helper()
	isolateWebPresetEnv(t)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yamlContent), 0o644); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	session := newWebTestSession()
	session.RuntimeConfigPath = path
	session.Config = &agentconfig.Config{ConfigFilePath: path}
	withWebTestSession(t, session)
	return path
}

// isolateWebPresetEnv 把用户 home 与系统预设目录指向临时位置，使
// InitGlobalConfig 的 preset 合并（built-in + 系统目录 + ~/.aicli/presets.yaml）
// 在 web 配置测试中不参与。
func isolateWebPresetEnv(t *testing.T) {
	t.Helper()
	previous := agentconfig.UserHomeDirForTest()
	t.Cleanup(func() { agentconfig.SetUserHomeDirForTest(previous) })
	home := t.TempDir()
	agentconfig.SetUserHomeDirForTest(func() (string, error) { return home, nil })
	t.Setenv(agentconfig.SystemPresetDirEnv, filepath.Join(t.TempDir(), "absent-system-presets"))
}

func postConfigJSON(t *testing.T, handler http.HandlerFunc, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/web/api/config", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	handler(rec, req)
	return rec
}

func decodeConfigSnapshot(t *testing.T, body string) chatWebConfigSnapshot {
	t.Helper()
	var snap chatWebConfigSnapshot
	if err := json.Unmarshal([]byte(body), &snap); err != nil {
		t.Fatalf("decode config snapshot: %v", err)
	}
	return snap
}

func configProviderByName(t *testing.T, snap chatWebConfigSnapshot, name string) chatWebConfigProvider {
	t.Helper()
	for _, p := range snap.Providers {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("provider %q not found in snapshot", name)
	return chatWebConfigProvider{}
}

// TestHandleChatWebAPIConfig_NoSession 无会话时返回空快照而不是错误。
func TestHandleChatWebAPIConfig_NoSession(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/web/api/config", nil)
	HandleChatWebAPIConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	snap := decodeConfigSnapshot(t, rec.Body.String())
	if snap.CodexUserAgentContext.Architecture == "" || snap.CodexUserAgentContext.OS == "" {
		t.Fatalf("codex_user_agent_context missing host details: %+v", snap.CodexUserAgentContext)
	}
	if len(snap.Providers) != 0 {
		t.Fatalf("providers = %d, want 0", len(snap.Providers))
	}
}

// TestHandleChatWebAPIConfig_Snapshot 验证快照结构：provider 全量（含禁用）、
// 模型 capabilities、aicli.chat 默认偏好。
func TestHandleChatWebAPIConfig_Snapshot(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/web/api/config", nil)
	HandleChatWebAPIConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	snap := decodeConfigSnapshot(t, rec.Body.String())

	if snap.ConfigPath != path {
		t.Errorf("config_path = %q, want %q", snap.ConfigPath, path)
	}
	if snap.DefaultProvider != "alpha" {
		t.Errorf("default_provider = %q, want alpha", snap.DefaultProvider)
	}
	if len(snap.Providers) != 2 {
		t.Fatalf("providers = %d, want 2 (含禁用项)", len(snap.Providers))
	}
	if snap.Providers[0].Name != "alpha" || snap.Providers[1].Name != "beta" {
		t.Errorf("providers not sorted: %s, %s", snap.Providers[0].Name, snap.Providers[1].Name)
	}

	alpha := configProviderByName(t, snap, "alpha")
	if !alpha.Enabled {
		t.Error("alpha.enabled = false, want true")
	}
	if alpha.Protocol != "openai" || alpha.BaseURL != "https://api.example.com" || alpha.APIPath != "/v1/chat/completions" {
		t.Errorf("alpha connection fields mismatch: %+v", alpha)
	}
	if alpha.DefaultModel != "gpt-4o" {
		t.Errorf("alpha.default_model = %q, want gpt-4o", alpha.DefaultModel)
	}
	if len(alpha.SupportedModels) != 2 {
		t.Errorf("alpha.supported_models = %v, want len 2", alpha.SupportedModels)
	}
	if !alpha.APIKeySet {
		t.Error("alpha.api_key_set = false, want true（fixture 已写 api_key）")
	}
	if alpha.APIKeySource != "key_store" {
		t.Errorf("alpha.api_key_source = %q, want key_store（api_key_ref 存在时按解析链优先于内联）", alpha.APIKeySource)
	}
	if alpha.APIKeyMasked != "****" {
		t.Errorf("alpha.api_key_masked = %q, want ****（Key Store 来源不回传明文，只给通用掩码）", alpha.APIKeyMasked)
	}
	if alpha.APIKeyRef != "authref-alpha" || alpha.AuthMode != "api_key" || alpha.AuthRef != "oauth-alpha" {
		t.Errorf("alpha auth refs mismatch: %+v", alpha)
	}
	if strings.Contains(rec.Body.String(), "test-secret-123") {
		t.Error("快照泄露 API key 明文，只允许回传掩码")
	}
	if alpha.ForwardURL != "https://fw.example.com/v1" {
		t.Errorf("alpha.forward_url = %q", alpha.ForwardURL)
	}
	if alpha.Proxy == nil || !alpha.Proxy.Enabled || alpha.Proxy.HTTP != "http://127.0.0.1:7890" ||
		alpha.Proxy.HTTPS != "http://127.0.0.1:7890" || alpha.Proxy.NoProxy != "localhost,127.0.0.1" {
		t.Errorf("alpha.proxy mismatch: %+v", alpha.Proxy)
	}
	var gpt4o, gpt4omini *chatWebConfigModel
	for i := range alpha.Models {
		if alpha.Models[i].Name == "gpt-4o" {
			gpt4o = &alpha.Models[i]
		}
		if alpha.Models[i].Name == "gpt-4o-mini" {
			gpt4omini = &alpha.Models[i]
		}
	}
	if gpt4o == nil || gpt4omini == nil {
		t.Fatalf("alpha models missing capability entries: %+v", alpha.Models)
	}
	if !gpt4o.ReasoningModel {
		t.Error("gpt-4o.reasoning_model = false, want true")
	}
	if strings.Join(gpt4o.ReasoningEfforts, ",") != "low,medium,high" {
		t.Errorf("gpt-4o.reasoning_efforts = %v", gpt4o.ReasoningEfforts)
	}
	if gpt4o.DefaultReasoningEffort != "medium" {
		t.Errorf("gpt-4o.default_reasoning_effort = %q", gpt4o.DefaultReasoningEffort)
	}
	if gpt4omini.ReasoningModel {
		t.Error("gpt-4o-mini.reasoning_model = true, want false")
	}
	if strings.Join(gpt4omini.ReasoningEfforts, ",") != "low,medium" {
		t.Errorf("gpt-4o-mini.reasoning_efforts = %v", gpt4omini.ReasoningEfforts)
	}

	beta := configProviderByName(t, snap, "beta")
	if beta.Enabled {
		t.Error("beta.enabled = true, want false")
	}

	// Headers：快照返回 provider 生效值（用户配置）+ 与全局合并后的值。
	// EffectiveHeaders 的 key 是 canonical 形式（EffectiveProviderHeaders
	// 会 textproto.CanonicalMIMEHeaderKey）。
	if got := alpha.Headers["x-opencode-session"]; got != "{session_id}" {
		t.Errorf("alpha.headers[x-opencode-session] = %q, want {session_id}", got)
	}
	if got := alpha.Headers["x-custom"]; got != "alpha-value" {
		t.Errorf("alpha.headers[x-custom] = %q, want alpha-value", got)
	}
	if got := alpha.EffectiveHeaders["User-Agent"]; got != "global-ua/1.0" {
		t.Errorf("alpha.effective_headers[User-Agent] = %q, want global-ua/1.0（全局 providers.headers 合并）", got)
	}
	if got := alpha.EffectiveHeaders["X-Opencode-Session"]; got != "{session_id}" {
		t.Errorf("alpha.effective_headers[X-Opencode-Session] = %q, want {session_id}", got)
	}

	if snap.Chat.DefaultProvider != "alpha" || snap.Chat.DefaultModel != "gpt-4o" || snap.Chat.ReasoningEffort != "medium" {
		t.Errorf("chat defaults mismatch: %+v", snap.Chat)
	}
}

func TestHandleChatWebAPIConfigProviders_SessionTitle(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)
	read := func() agentconfig.SessionTitleConfig {
		t.Helper()
		rec := httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("config read: %d %s", rec.Code, rec.Body.String())
		}
		return configProviderByName(t, decodeConfigSnapshot(t, rec.Body.String()), "alpha").SessionTitle
	}
	if cfg := read(); cfg.Enabled != nil || cfg.Model != "" {
		t.Fatalf("unexpected override on legacy config: %+v", cfg)
	}
	for _, tc := range []struct {
		update  map[string]any
		enabled bool
		model   string
	}{
		{map[string]any{"session_title": map[string]any{"enabled": false, "model": " mini "}}, false, "mini"},
		{map[string]any{"timeout": "60s"}, false, "mini"},
		{map[string]any{"session_title": map[string]any{"enabled": true, "model": ""}}, true, ""},
	} {
		tc.update["name"] = "alpha"
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, tc.update)
		if rec.Code != http.StatusOK {
			t.Fatalf("config update: %d %s", rec.Code, rec.Body.String())
		}
		if cfg := read(); cfg.Enabled == nil || *cfg.Enabled != tc.enabled || cfg.Model != tc.model {
			t.Fatalf("unexpected session_title after %v: %+v", tc.update, cfg)
		}
	}
}

// TestHandleChatWebAPIConfigProviders_Upsert 验证新增 provider + reasoning
// capabilities + 设默认。事务性：仅提交模型列表内的 reasoning 配置。
func TestHandleChatWebAPIConfigProviders_Upsert(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":                 "gamma",
		"protocol":             "openai",
		"base_url":             "https://gamma.example.com",
		"enabled":              true,
		"default_model":        "g-1",
		"supported_models":     []string{"g-1", "g-2"},
		"set_default_provider": true,
		"reasoning": map[string]interface{}{
			"g-1": map[string]interface{}{
				"reasoning_model":          true,
				"reasoning_efforts":        []string{"low", "medium"},
				"default_reasoning_effort": "medium",
				"compact_reasoning_effort": "low",
			},
			"g-2": map[string]interface{}{
				"reasoning_model":   false,
				"reasoning_efforts": []string{},
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["status"] != "ok" {
		t.Fatalf("response status = %v, body: %s", resp["status"], rec.Body.String())
	}

	// 重新拉取快照验证落盘结果
	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())

	if snap.DefaultProvider != "gamma" {
		t.Errorf("default_provider = %q, want gamma", snap.DefaultProvider)
	}
	gamma := configProviderByName(t, snap, "gamma")
	if !gamma.Enabled || gamma.Protocol != "openai" || gamma.BaseURL != "https://gamma.example.com" {
		t.Errorf("gamma fields mismatch: %+v", gamma)
	}
	if len(gamma.SupportedModels) != 2 {
		t.Errorf("gamma.supported_models = %v", gamma.SupportedModels)
	}
	var g1, g2 *chatWebConfigModel
	for i := range gamma.Models {
		if gamma.Models[i].Name == "g-1" {
			g1 = &gamma.Models[i]
		}
		if gamma.Models[i].Name == "g-2" {
			g2 = &gamma.Models[i]
		}
	}
	if g1 == nil || g2 == nil {
		t.Fatalf("gamma models missing: %+v", gamma.Models)
	}
	if !g1.ReasoningModel || strings.Join(g1.ReasoningEfforts, ",") != "low,medium" ||
		g1.DefaultReasoningEffort != "medium" || g1.CompactReasoningEffort != "low" {
		t.Errorf("g-1 reasoning mismatch: %+v", g1)
	}
	if g2.ReasoningModel {
		t.Error("g-2.reasoning_model = true, want false")
	}
	if len(g2.ReasoningEfforts) != 0 {
		t.Errorf("g-2.reasoning_efforts = %v, want empty", g2.ReasoningEfforts)
	}

	// 未触碰的 alpha 仍完好
	alpha := configProviderByName(t, snap, "alpha")
	if !alpha.Enabled || alpha.DefaultModel != "gpt-4o" {
		t.Errorf("alpha unexpectedly changed: %+v", alpha)
	}
}

// TestHandleChatWebAPIConfigProviders_HeadersUpsert 验证 headers 整体写回：
// 保存目标为用户 config.yaml 的 providers.items.<name>.headers（而非
// presets.yaml），保存后快照与请求头立即反映新值。
func TestHandleChatWebAPIConfigProviders_HeadersUpsert(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name": "alpha",
		"headers": map[string]interface{}{
			"x-opencode-session":  "{session_id}",
			"x-opencode-client":   "aicli",
			"x-opencode-project":  "{project_id}",
			"x-opencode-request":  "{user_id}",
			"x-custom-overridden": "new",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	// 磁盘 config.yaml（用户配置）必须包含新 headers；presets.yaml 不动。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(raw)
	for _, expected := range []string{
		"x-opencode-session: '{session_id}'",
		"x-opencode-client: aicli",
		"x-custom-overridden: new",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in saved config:\n%s", expected, text)
		}
	}

	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	alpha := configProviderByName(t, snap, "alpha")
	if got := alpha.Headers["x-opencode-client"]; got != "aicli" {
		t.Errorf("alpha.headers[x-opencode-client] = %q, want aicli", got)
	}
	if got := alpha.Headers["x-opencode-session"]; got != "{session_id}" {
		t.Errorf("alpha.headers[x-opencode-session] = %q", got)
	}
	if got := alpha.EffectiveHeaders["User-Agent"]; got != "global-ua/1.0" {
		t.Errorf("effective User-Agent lost after save: %q", got)
	}
}

// TestHandleChatWebAPIConfigProviders_HeadersClear 验证提交空 headers 清空
// provider 的 headers 节点。
func TestHandleChatWebAPIConfigProviders_HeadersClear(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":    "alpha",
		"headers": map[string]interface{}{},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(raw)
	// alpha 的 headers 节点应被移除（全局 providers.headers 保留）。
	alphaSection := text[strings.Index(text, "alpha:"):]
	if strings.Contains(alphaSection, "x-opencode-session") {
		t.Fatalf("alpha headers node not removed:\n%s", alphaSection)
	}
}

// TestHandleChatWebAPIConfigProviders_UpsertMergePreservesOthers 验证按模型
// 合并：只改提交的模型，其余模型 capabilities 原样保留。
func TestHandleChatWebAPIConfigProviders_UpsertMergePreservesOthers(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name": "alpha",
		"reasoning": map[string]interface{}{
			"gpt-4o": map[string]interface{}{
				"default_reasoning_effort": "high",
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	alpha := configProviderByName(t, snap, "alpha")

	var gpt4o, gpt4omini *chatWebConfigModel
	for i := range alpha.Models {
		if alpha.Models[i].Name == "gpt-4o" {
			gpt4o = &alpha.Models[i]
		}
		if alpha.Models[i].Name == "gpt-4o-mini" {
			gpt4omini = &alpha.Models[i]
		}
	}
	if gpt4o == nil || gpt4omini == nil {
		t.Fatalf("alpha models missing: %+v", alpha.Models)
	}
	if gpt4o.DefaultReasoningEffort != "high" {
		t.Errorf("gpt-4o.default_reasoning_effort = %q, want high", gpt4o.DefaultReasoningEffort)
	}
	if !gpt4o.ReasoningModel || strings.Join(gpt4o.ReasoningEfforts, ",") != "low,medium,high" {
		t.Errorf("gpt-4o 原有字段被破坏: %+v", gpt4o)
	}
	if strings.Join(gpt4omini.ReasoningEfforts, ",") != "low,medium" || gpt4omini.DefaultReasoningEffort != "" {
		t.Errorf("gpt-4o-mini 未被触碰的字段被破坏: %+v", gpt4omini)
	}
}

func TestHandleChatWebAPIConfigProviders_NativeSearchPreference(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)
	for _, enabled := range []any{true, false, nil} {
		search := map[string]any{"supported": true, "protocol": "responses"}
		if enabled != nil {
			search["enabled"] = enabled
		}
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "alpha", "model_capabilities": map[string]any{
				"gpt-4o": map[string]any{"native_tools": map[string]any{"web_search": search}},
			},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("save preference %v: status %d", enabled, rec.Code)
		}
		rec = httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
		snap := decodeConfigSnapshot(t, rec.Body.String())
		var found bool
		for _, model := range configProviderByName(t, snap, "alpha").Models {
			if model.Name != "gpt-4o" {
				continue
			}
			found = true
			got := model.NativeTools.WebSearch
			if got == nil || !got.Supported || got.Protocol != "responses" || !model.ReasoningModel {
				t.Fatal("model capabilities lost on search preference update")
			}
			if (got.Enabled == nil) != (enabled == nil) || (got.Enabled != nil && *got.Enabled != enabled) {
				t.Fatalf("search preference %v did not round-trip", enabled)
			}
		}
		if !found {
			t.Fatal("missing updated model")
		}
	}
}

func webCodexConfigSaver(test *testing.T) func(map[string]any) agentconfig.CodexConfig {
	return func(patch map[string]any) agentconfig.CodexConfig {
		test.Helper()
		patch["name"] = "alpha"
		result := postConfigJSON(test, HandleChatWebAPIConfigProviders, patch)
		if result.Code != http.StatusOK {
			test.Fatalf("save: %d", result.Code)
		}
		recorder := httptest.NewRecorder()
		HandleChatWebAPIConfig(recorder, httptest.NewRequest(http.MethodGet, ChatWebAPIConfigPath, nil))
		return configProviderByName(test, decodeConfigSnapshot(test, recorder.Body.String()), "alpha").Codex
	}
}

func TestProviderCodexRemoteCompaction(test *testing.T) {
	path := withWebConfigTestSession(test, webConfigTestYAML)
	save := webCodexConfigSaver(test)
	save(map[string]any{"protocol": "codex", "codex": map[string]any{"supports_websockets": false}})
	for _, version := range []string{"v2", "v1", ""} {
		cfg := save(map[string]any{"codex": map[string]any{"remote_compaction": version}})
		if cfg.RemoteCompaction != version || cfg.SupportsWebsockets == nil || *cfg.SupportsWebsockets {
			test.Fatalf("incorrect protocol or changed transport after setting %q", version)
		}
		cfg = save(map[string]any{"codex": map[string]any{"websocket": map[string]any{"reuse": false}}})
		if cfg.RemoteCompaction != version {
			test.Fatal("transport edit lost the compaction protocol")
		}
	}
	before, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(before), "remote_compaction:") {
		test.Fatal("reset must remove the YAML override")
	}
	for _, invalid := range []map[string]any{
		{"name": "alpha", "codex": map[string]any{"remote_compaction": "v3"}},
		{"name": "alpha", "codex": map[string]any{"remote_compaction": true}},
		{"name": "alpha", "protocol": "openai", "codex": map[string]any{"remote_compaction": "v2"}},
	} {
		recorder := postConfigJSON(test, HandleChatWebAPIConfigProviders, invalid)
		after, err := os.ReadFile(path)
		if recorder.Code != http.StatusBadRequest || err != nil || string(after) != string(before) {
			test.Fatalf("invalid protocol must be rejected without writing: status %d", recorder.Code)
		}
	}
}

func TestProviderCodexWebSocketConfig(test *testing.T) {
	withWebConfigTestSession(test, webConfigTestYAML)
	save := webCodexConfigSaver(test)
	save(map[string]any{"protocol": "codex", "codex": map[string]any{"supports_websockets": true, "websocket": map[string]any{"reuse": true, "incremental": false, "startup": "off"}}})
	cfg := save(map[string]any{"default_model": "gpt-4o"})
	if cfg.SupportsWebsockets == nil || !*cfg.SupportsWebsockets || cfg.Websocket.Reuse == nil || !*cfg.Websocket.Reuse || cfg.Websocket.Incremental == nil || *cfg.Websocket.Incremental {
		test.Fatal("unrelated edit lost transport options")
	}
	cfg = save(map[string]any{"codex": map[string]any{"supports_websockets": false}})
	if cfg.SupportsWebsockets == nil || *cfg.SupportsWebsockets || cfg.Websocket.Reuse == nil {
		test.Fatal("disable must preserve child settings")
	}
	cfg = save(map[string]any{"codex": map[string]any{"supports_websockets": nil, "websocket": map[string]any{}}})
	if cfg.SupportsWebsockets != nil || cfg.Websocket.Reuse != nil {
		test.Fatal("clear did not restore defaults")
	}
	if !cfg.Websocket.ReuseEnabled() || !cfg.Websocket.IncrementalEnabled() || cfg.Websocket.StartupMode() != "prewarm" {
		test.Fatal("missing session defaults after reset")
	}
	cfg = save(map[string]any{"codex": map[string]any{"websocket": map[string]any{"incremental": true, "startup": "connect"}}})
	if cfg.Websocket.Reuse != nil || !cfg.Websocket.IncrementalEnabled() || cfg.Websocket.StartupMode() != "connect" {
		test.Fatal("explicit options must work with implicit reuse")
	}
	cfg = save(map[string]any{"codex": map[string]any{"websocket": map[string]any{"reuse": false}}})
	if cfg.Websocket.Incremental != nil || cfg.Websocket.Startup != "" || cfg.Websocket.IncrementalEnabled() || cfg.Websocket.StartupMode() != "off" {
		test.Fatal("single-use should suppress inherited defaults without persisting them")
	}
}

func TestHandleChatWebAPIConfigProviders_CodexResponsesLite(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)
	for _, value := range []any{true, false, nil} {
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "alpha", "model_capabilities": map[string]any{"gpt-4o": map[string]any{"use_responses_lite": value}},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("save %v: %d %s", value, rec.Code, rec.Body.String())
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if value == nil && strings.Contains(string(raw), "use_responses_lite:") ||
			value != nil && !strings.Contains(string(raw), fmt.Sprintf("use_responses_lite: %v", value)) {
			t.Fatalf("incorrect YAML for use_responses_lite=%v", value)
		}
		rec = httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, ChatWebAPIConfigPath, nil))
		snap := decodeConfigSnapshot(t, rec.Body.String())
		found := false
		for _, model := range configProviderByName(t, snap, "alpha").Models {
			if model.Name == "gpt-4o" {
				got := model.UseResponsesLite
				found = (got == nil && value == nil) || (got != nil && *got == value)
			}
		}
		if !found {
			t.Fatalf("missing use_responses_lite=%v in snapshot", value)
		}
	}
}

func TestHandleChatWebAPIConfigProviders_CodexWebSocket(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)
	saveAndCheck := func(patch map[string]any, want any) {
		t.Helper()
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "alpha", "model_capabilities": map[string]any{"gpt-4o": patch},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("save %v: status %d; %s", patch, rec.Code, rec.Body.String())
		}

		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if want == nil {
			if strings.Contains(string(raw), "prefer_websockets:") {
				t.Fatal("cleared WebSocket preference still present in YAML")
			}
		} else if !strings.Contains(string(raw), fmt.Sprintf("prefer_websockets: %v", want)) {
			t.Fatalf("after %v: missing prefer_websockets: %v in YAML", patch, want)
		}

		rec = httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, ChatWebAPIConfigPath, nil))
		snap := decodeConfigSnapshot(t, rec.Body.String())
		for _, model := range configProviderByName(t, snap, "alpha").Models {
			if model.Name != "gpt-4o" {
				continue
			}
			got := model.PreferWebsockets
			if !model.ReasoningModel || (got == nil) != (want == nil) || (got != nil && *got != want) {
				t.Fatalf("after %v: want WebSocket %v with reasoning intact, got %+v", patch, want, model)
			}
			return
		}
		t.Fatal("gpt-4o missing from config snapshot")
	}
	saveAndCheck(map[string]any{"prefer_websockets": nil}, nil)
	saveAndCheck(map[string]any{"prefer_websockets": true}, true)
	saveAndCheck(map[string]any{"max_tokens": 2048}, true)
	saveAndCheck(map[string]any{"prefer_websockets": false}, false)
	saveAndCheck(map[string]any{"max_tokens": 4096}, false)
	saveAndCheck(map[string]any{"prefer_websockets": nil}, nil)
	saveAndCheck(map[string]any{"max_tokens": 8192}, nil)
	saveAndCheck(map[string]any{"prefer_websockets": true}, true)
}

func TestHandleChatWebAPIConfigProviders_RejectsInvalidCodexWebSocket(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, settings := range []map[string]any{
		{"reuse": false, "incremental": true},
		{"reuse": false, "startup": "prewarm"},
		{"startup": "unsupported"},
	} {
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "alpha", "protocol": "codex", "codex": map[string]any{"websocket": settings},
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid settings %v: status %d", settings, rec.Code)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatalf("invalid settings %v changed the config file: %v", settings, err)
		}
	}
	for _, value := range []any{"true", 1, map[string]any{}, []any{false}} {
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "alpha",
			"model_capabilities": map[string]any{
				"gpt-4o": map[string]any{"prefer_websockets": value},
			},
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid preference %v: status %d; %s", value, rec.Code, rec.Body.String())
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			t.Fatalf("invalid preference %v changed the config file", value)
		}
	}
}

func TestWebCompactSessionStrategy(t *testing.T) {
	path := withWebConfigTestSession(t, `providers:
  items:
    test:
      protocol: codex
      enabled: true
      supported_models: [sample]
      model_capabilities:
        '*': {compact_session_strategy: new_session}
`)
	save := func(patch map[string]any, want, source string) {
		t.Helper()
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "test", "model_capabilities": map[string]any{"sample": patch},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("save: %d", rec.Code)
		}
		rec = httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
		provider := configProviderByName(t, decodeConfigSnapshot(t, rec.Body.String()), "test")
		for _, model := range provider.Models {
			if model.Name == "sample" && model.CompactSessionSource == source && model.EffectiveCompactSessionStrategy == want {
				return
			}
		}
		t.Fatalf("expected %s from %s", want, source)
	}
	save(map[string]any{"compact_session_strategy": "codex"}, "codex", "model")
	save(map[string]any{"auto_compact_mode": "summary"}, "codex", "model")
	save(map[string]any{"compact_session_strategy": ""}, "new_session", "wildcard")
	data, err := os.ReadFile(path)
	if err != nil || strings.Count(string(data), "compact_session_strategy:") != 1 {
		t.Fatal("explicit strategy was not removed")
	}
}

func TestWebCustomHandoffModelSettings(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)
	patch := map[string]any{"auto_compact_mode": "custom", "auto_compact_prompt": "  记录目标\n进度到 notes/next.md\n", "auto_compact_resume_prompt": "读取 notes/next.md"}
	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
		"name": "alpha", "model_capabilities": map[string]any{"gpt-4o": patch},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec.Body.String())
	for _, model := range configProviderByName(t, snap, "alpha").Models {
		if model.Name == "gpt-4o" && model.AutoCompactMode == "custom" && model.AutoCompactPrompt == patch["auto_compact_prompt"] && model.AutoCompactResumePrompt == patch["auto_compact_resume_prompt"] {
			return
		}
	}
	t.Fatal("missing custom handoff settings on gpt-4o")
}

func TestHandleChatWebAPIConfigProviders_AutoCompactRoundMode(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)
	saveAndCheck := func(patch map[string]any, wantMode string, wantLimit int) {
		t.Helper()
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "alpha", "model_capabilities": map[string]any{"gpt-4o": patch},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("save %v: status %d; %s", patch, rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
		snap := decodeConfigSnapshot(t, rec.Body.String())
		for _, model := range configProviderByName(t, snap, "alpha").Models {
			if model.Name != "gpt-4o" {
				continue
			}
			if model.AutoCompactRoundMode != wantMode || model.AutoCompactRoundLimit != wantLimit ||
				model.AutoCompactMode != "native" || !model.ReasoningModel {
				t.Fatalf("after %v: want round mode %q, limit %d with native and reasoning intact, got %+v", patch, wantMode, wantLimit, model)
			}
			return
		}
		t.Fatal("gpt-4o missing from config snapshot")
	}
	saveAndCheck(map[string]any{"auto_compact_mode": "native", "auto_compact_round_limit": 8}, "", 8)
	saveAndCheck(map[string]any{"auto_compact_round_mode": " REQUEST "}, "request", 8)
	saveAndCheck(map[string]any{"auto_compact_round_limit": 12}, "request", 12)
	saveAndCheck(map[string]any{"auto_compact_round_mode": "turn"}, "turn", 12)
	saveAndCheck(map[string]any{"auto_compact_round_mode": ""}, "", 12)
	saveAndCheck(map[string]any{"auto_compact_round_limit": 0}, "", 0)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "auto_compact_round_") {
		t.Fatal("cleared round settings must be removed from YAML")
	}
}

// TestHandleChatWebAPIConfigProviders_UpsertAPIKeyProxy 验证纯内联 provider
// （无 api_key_ref）写 api_key / forward_url / proxy：快照只回传
// api_key_set（不泄露明文），YAML 落盘。带 api_key_ref 的 provider 更新
// key 会走 Key Store 语义（见 APIKeyUpdateWritesKeyStore），这里用 beta
// 覆盖内联路径。
func TestHandleChatWebAPIConfigProviders_UpsertAPIKeyProxy(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":        "beta",
		"api_key":     "sk-web-new-key-999",
		"forward_url": "https://fw2.example.com",
		"proxy": map[string]interface{}{
			"enabled":  true,
			"http":     "http://127.0.0.1:1080",
			"https":    "http://127.0.0.1:1080",
			"no_proxy": "localhost",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"masked":"sk-web-...-999"`) {
		t.Errorf("保存响应缺少 masked 掩码回显: %s", rec.Body.String())
	}

	// YAML 落盘检查
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	for _, want := range []string{"sk-web-new-key-999", "https://fw2.example.com", "http://127.0.0.1:1080", "no_proxy: localhost"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("config yaml 缺少 %q", want)
		}
	}

	// 快照检查（masked）
	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	beta := configProviderByName(t, snap, "beta")
	if !beta.APIKeySet {
		t.Error("beta.api_key_set = false, want true")
	}
	if beta.APIKeyMasked != "sk-web-...-999" {
		t.Errorf("beta.api_key_masked = %q, want sk-web-...-999（内联来源回显真实掩码）", beta.APIKeyMasked)
	}
	if strings.Contains(rec2.Body.String(), "sk-web-new-key-999") {
		t.Error("快照泄露新 API key 明文")
	}
	if beta.ForwardURL != "https://fw2.example.com" {
		t.Errorf("beta.forward_url = %q", beta.ForwardURL)
	}
	if beta.Proxy == nil || !beta.Proxy.Enabled || beta.Proxy.HTTP != "http://127.0.0.1:1080" ||
		beta.Proxy.NoProxy != "localhost" {
		t.Errorf("beta.proxy mismatch: %+v", beta.Proxy)
	}
}

// TestHandleChatWebAPIConfigProviders_ClearAPIKeyProxy 验证显式清空语义：
// api_key / api_key_ref / auth_ref 空串与 api_keys 空数组移除全部凭据来源、
// forward_url 空串清空、clear_proxy 移除 proxy 节点。
func TestHandleChatWebAPIConfigProviders_ClearAPIKeyProxy(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":        "alpha",
		"api_key":     "",
		"api_key_ref": "",
		"auth_ref":    "",
		"api_keys":    []string{},
		"forward_url": "",
		"clear_proxy": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	alpha := configProviderByName(t, snap, "alpha")
	if alpha.APIKeySet {
		t.Error("alpha.api_key_set = true, want false（已清除）")
	}
	if alpha.APIKeySource != "" {
		t.Errorf("alpha.api_key_source = %q, want 空（全部凭据来源已清除）", alpha.APIKeySource)
	}
	if alpha.ForwardURL != "" {
		t.Errorf("alpha.forward_url = %q, want 空（已清除）", alpha.ForwardURL)
	}
	if alpha.Proxy != nil {
		t.Errorf("alpha.proxy = %+v, want nil（已移除节点）", alpha.Proxy)
	}
}

// TestHandleChatWebAPIConfigProviders_APIKeySources 验证快照凭据状态覆盖
// 全部来源：oauth（auth_mode+auth_ref）/ key_store（api_key_ref）/ pool
// （api_keys）/ inline（api_key）/ 无；api_key_source 与 GetAllAPIKeys 的
// 解析链顺序一致。
func TestHandleChatWebAPIConfigProviders_APIKeySources(t *testing.T) {
	const yaml = `providers:
  default_provider: none1
  items:
    oauth1:
      enabled: true
      protocol: openai
      auth_mode: oauth
      auth_ref: auth-oauth-1
    ks1:
      enabled: true
      protocol: openai
      api_key_ref: authref-ks1
    pool1:
      enabled: true
      protocol: openai
      api_keys:
        - sk-pool-a
        - sk-pool-b
    inline1:
      enabled: true
      protocol: openai
      api_key: sk-inline-1
    none1:
      enabled: true
      protocol: openai
`
	path := withWebConfigTestSession(t, yaml)

	rec := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	snap := decodeConfigSnapshot(t, rec.Body.String())
	got := map[string]chatWebConfigProvider{}
	for _, p := range snap.Providers {
		got[p.Name] = p
	}
	for _, c := range []struct {
		name string
		want string
	}{
		{"oauth1", "oauth"},
		{"ks1", "key_store"},
		{"pool1", "pool"},
		{"inline1", "inline"},
		{"none1", ""},
	} {
		p, ok := got[c.name]
		if !ok {
			t.Errorf("provider %s missing from snapshot", c.name)
			continue
		}
		if p.APIKeySource != c.want {
			t.Errorf("%s.api_key_source = %q, want %q", c.name, p.APIKeySource, c.want)
		}
		if p.APIKeySet != (c.want != "") {
			t.Errorf("%s.api_key_set = %v, want %v", c.name, p.APIKeySet, c.want != "")
		}
	}

	// 清除 pool1 的密钥池：空数组应移除 api_keys 节点，快照回到未配置。
	rec2 := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":     "pool1",
		"api_keys": []string{},
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("clear status = %d, want 200; body: %s", rec2.Code, rec2.Body.String())
	}
	rec3 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec3, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	pool1 := configProviderByName(t, decodeConfigSnapshot(t, rec3.Body.String()), "pool1")
	if pool1.APIKeySet || pool1.APIKeySource != "" {
		t.Errorf("pool1 after clear: api_key_set=%v api_key_source=%q, want false/空",
			pool1.APIKeySet, pool1.APIKeySource)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("re-read config: %v", err)
	}
	if strings.Contains(string(raw), "sk-pool-a") {
		t.Error("api_keys 池清除后 YAML 仍包含旧密钥")
	}
}

// TestHandleChatWebAPIConfigProviders_APIKeyMergePreserved 验证未提交
// api_key / auth 字段时保留原值（nil=不修改合并语义）。
func TestHandleChatWebAPIConfigProviders_APIKeyMergePreserved(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":    "alpha",
		"api_key": nil,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	alpha := configProviderByName(t, snap, "alpha")
	if !alpha.APIKeySet {
		t.Error("未提交 api_key 时原密钥被清除，合并语义错误")
	}
	if alpha.APIKeyRef != "authref-alpha" || alpha.AuthRef != "oauth-alpha" {
		t.Errorf("未提交 auth 字段时被改动: %+v", alpha)
	}
}

// TestHandleChatWebAPIConfigProviders_RefreshRuntimeOnlySession 复现真实
// 运行形态：会话只装配 RuntimeConfigPath（Config.ConfigFilePath 为空，
// 由 chat_setup 装配）。此时 web 写盘走 RuntimeConfigPath，但
// reloadChatConfigForModelCommand 因 ConfigFilePath 为空会跳过刷新——
// 若不补齐，内存仍保留旧 key，fetch-models 等读 session.Config 的端点
// 会继续用旧凭据（表现为“更新错误 key 后仍能获取模型列表”）。
// 带 api_key_ref 的 provider（alpha）更新 key 走 Key Store 语义：新 key 写
// 入 auth.json（HOME 隔离），config.yaml 内联 api_key 被清除，ref 保留。
func TestHandleChatWebAPIConfigProviders_RefreshRuntimeOnlySession(t *testing.T) {
	authDir := t.TempDir()
	t.Setenv("HOME", authDir)
	t.Setenv("USERPROFILE", authDir)

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(webConfigTestYAML), 0o644); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	session := newWebTestSession()
	session.RuntimeConfigPath = path
	loaded, err := agentconfig.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	loaded.ConfigFilePath = "" // 模拟 chat_setup：内存 Config 不回写文件路径字段
	session.Config = loaded
	withWebTestSession(t, session)

	oldKey := session.Config.Providers.Items["alpha"].APIKey
	if oldKey != "test-secret-123" {
		t.Fatalf("fixture alpha.api_key = %q, want test-secret-123", oldKey)
	}

	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":    "alpha",
		"api_key": "sk-web-new-key-999",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	// 内存必须与磁盘同步：fetch-models 等端点读 session.Config，若仍为旧 key
	// 就会拿旧凭据去验证（错误 key 更新后“看起来还能用”）。alpha 带
	// api_key_ref，新 key 写入 Key Store，内联 api_key 被清除，ref 保留——
	// 刷新后 GetAllAPIKeys（ref 优先读 store）必须返回新 key。
	alphaMem := session.Config.Providers.Items["alpha"]
	if strings.TrimSpace(alphaMem.APIKey) != "" {
		t.Errorf("session.Config 内存内联 key = %q, want 空（新 key 应写入 Key Store）", alphaMem.APIKey)
	}
	if keys := alphaMem.GetAllAPIKeys(); len(keys) != 1 || keys[0] != "sk-web-new-key-999" {
		t.Errorf("session.Config GetAllAPIKeys = %v, want [sk-web-new-key-999]（RuntimeConfigPath 会话未刷新）", keys)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("re-read config: %v", err)
	}
	if strings.Contains(string(raw), "sk-web-new-key-999") {
		t.Error("磁盘配置不应含内联新 key（Key Store 语义）")
	}
	if strings.Contains(string(raw), "test-secret-123") {
		t.Error("磁盘配置仍包含旧 key")
	}
	record, err := agentconfig.LoadProviderAuthFromPath(filepath.Join(authDir, ".aicli", "auth.json"), "authref-alpha")
	if err != nil {
		t.Fatalf("load auth record: %v", err)
	}
	if record == nil || record.APIKey != "sk-web-new-key-999" {
		t.Errorf("auth store api_key = %+v, want sk-web-new-key-999", record)
	}
}

// TestHandleChatWebAPIConfigProviders_FetchModelsRuntimeOnlySeesDisk 验证
// RuntimeConfigPath 会话（Config.ConfigFilePath 为空）的读路径：磁盘配置被
// 外部修改（CLI login / 其他进程写盘）后，fetch-models 与快照 GET 应立即
// 看到新凭据，而不是启动时的内存快照（内联 key 从内存读，刷新缺失时会
// 继续用旧 key 验证——表现为“改了 key 还能获取模型列表”）。
func TestHandleChatWebAPIConfigProviders_FetchModelsRuntimeOnlySeesDisk(t *testing.T) {
	var authHeader string
	srv := fetchModelsTestServer(t, &authHeader)
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "config.yaml")
	yaml := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	session := newWebTestSession()
	session.RuntimeConfigPath = path
	loaded, err := agentconfig.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	loaded.ConfigFilePath = "" // 模拟 chat_setup：内存 Config 不回写文件路径字段
	session.Config = loaded
	withWebTestSession(t, session)

	if got := session.Config.Providers.Items["alpha"].APIKey; got != "test-secret-123" {
		t.Fatalf("fixture alpha.api_key = %q, want test-secret-123", got)
	}

	// 外部直接修改磁盘（模拟 CLI login / 其他进程写配置）。
	externalYAML := strings.Replace(yaml, "test-secret-123", "test-external-456", 1)
	if err := os.WriteFile(path, []byte(externalYAML), 0o644); err != nil {
		t.Fatalf("overwrite config file: %v", err)
	}

	// fetch-models 不带内联 key：应使用磁盘最新内联 key 去验证。
	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(authHeader, "test-external-456") {
		t.Errorf("Authorization = %q, want Bearer test-external-456（读路径未按磁盘刷新内存 key）", authHeader)
	}
	if strings.Contains(authHeader, "test-secret-123") {
		t.Errorf("Authorization = %q, still using stale startup key", authHeader)
	}

	// 快照 GET 也应看到磁盘最新状态（内存已同步；fixture alpha 同时带
	// api_key_ref，source 显示 key_store，但 api_key_set 必须为 true，
	// 不能出现“未配置”的旧状态）。
	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	alpha := configProviderByName(t, snap, "alpha")
	if !alpha.APIKeySet {
		t.Errorf("alpha key status after external write = set=%v, want true（读路径未按磁盘刷新内存）", alpha.APIKeySet)
	}
}

// TestHandleChatWebAPIConfigProviders_APIKeyUpdateWritesKeyStore 复现页面
// “输入新 key 保存”的真实语义问题：provider 已配置 api_key_ref（Key Store
// 模式）时，页面提交的纯 key 更新必须写入 Key Store（auth.json）并清除
// config.yaml 内联 api_key，而不是写成内联字段——否则运行时
// （GetAllAPIKeys 优先读 ref）永远用 store 旧凭据，页面保存的 key 不生效，
// 且 web 校验（内联优先）与运行时（ref 优先）双源分裂。
func TestHandleChatWebAPIConfigProviders_APIKeyUpdateWritesKeyStore(t *testing.T) {
	authDir := t.TempDir()
	t.Setenv("HOME", authDir)
	t.Setenv("USERPROFILE", authDir)

	var authHeader string
	srv := fetchModelsTestServer(t, &authHeader)
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "config.yaml")
	yaml := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	session := newWebTestSession()
	session.RuntimeConfigPath = path
	loaded, err := agentconfig.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	loaded.ConfigFilePath = "" // 模拟 chat_setup：内存 Config 不回写文件路径字段
	session.Config = loaded
	withWebTestSession(t, session)

	// 预置 Key Store：模拟 login 命令此前写入的旧凭据（与页面输入不同）。
	authPath := filepath.Join(authDir, ".aicli", "auth.json")
	if err := agentconfig.SaveProviderAuthToPath(authPath, "authref-alpha", agentconfig.ProviderAuthRecord{
		KeyType:  agentconfig.AuthKeyTypeAPIKey,
		AuthMode: agentconfig.AuthKeyTypeAPIKey,
		APIKey:   "sk-old-store-111",
	}); err != nil {
		t.Fatalf("seed auth store: %v", err)
	}

	// 页面输入新 key 保存（纯 key 更新：只带 name + api_key）。
	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]interface{}{
		"name":    "alpha",
		"api_key": "test-page-new-555",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	// 1) 新 key 必须写入 Key Store（auth.json），而不是只写内联。
	record, err := agentconfig.LoadProviderAuthFromPath(authPath, "authref-alpha")
	if err != nil {
		t.Fatalf("load auth record: %v", err)
	}
	if record == nil || record.APIKey != "test-page-new-555" {
		t.Fatalf("auth store api_key = %+v, want test-page-new-555", record)
	}

	// 2) config.yaml 内联 api_key 必须被清除（避免双源分裂），ref 保留。
	reloaded, err := agentconfig.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	alpha := reloaded.Providers.Items["alpha"]
	if strings.TrimSpace(alpha.APIKey) != "" {
		t.Errorf("alpha inline api_key = %q, want cleared (store is authoritative)", alpha.APIKey)
	}
	if strings.TrimSpace(alpha.APIKeyRef) != "authref-alpha" {
		t.Errorf("alpha api_key_ref = %q, want authref-alpha", alpha.APIKeyRef)
	}

	// 3) 运行时取 key：ref（store）优先 → 新 key。
	alphaMem := session.Config.Providers.Items["alpha"]
	keys := alphaMem.GetAllAPIKeys()
	if len(keys) != 1 || keys[0] != "test-page-new-555" {
		t.Errorf("GetAllAPIKeys = %v, want [test-page-new-555]（运行时仍用 store 旧凭据）", keys)
	}

	// 4) web fetch-models 读路径与运行时一致：都使用新 key。
	rec2 := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"skip_model_probe": true,
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("fetch-models status = %d, want 200; body: %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(authHeader, "test-page-new-555") {
		t.Errorf("Authorization = %q, want Bearer test-page-new-555", authHeader)
	}
	if strings.Contains(authHeader, "sk-old-store-111") || strings.Contains(authHeader, "test-secret-123") {
		t.Errorf("Authorization = %q, still using stale key", authHeader)
	}

	// 5) 保存响应回传真实掩码（Key Store 模式也立即回显，不再只给 ****）。
	if !strings.Contains(rec.Body.String(), `"masked":"test-page...-555"`) {
		t.Errorf("保存响应缺少 masked 回显: %s", rec.Body.String())
	}

	// 6) 快照基于 Key Store 明文回传真实掩码，供重新打开编辑弹窗时识别。
	rec3 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec3, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec3.Body.String())
	alphaSnap := configProviderByName(t, snap, "alpha")
	if alphaSnap.APIKeySource != "key_store" {
		t.Errorf("alpha.api_key_source = %q, want key_store", alphaSnap.APIKeySource)
	}
	if alphaSnap.APIKeyMasked != "test-page...-555" {
		t.Errorf("alpha.api_key_masked = %q, want test-page...-555（Key Store 明文掩码，不再固定 ****）", alphaSnap.APIKeyMasked)
	}
	if strings.Contains(rec3.Body.String(), "test-page-new-555") {
		t.Error("快照泄露 Key Store API key 明文")
	}
}

// TestChatWebInvalidateRuntimeProvider_NilGuards 验证 runtime provider 注销
// 辅助在无会话 / 无 LocalRuntimeHost（web 测试会话形态）时安全跳过，不
// panic；真实运行会话装配 Bootstrap 后，写端点会在保存成功时调用它使
// 缓存 provider 失效，确保下次请求按最新 key 重建。
func TestChatWebInvalidateRuntimeProvider_NilGuards(t *testing.T) {
	chatWebInvalidateRuntimeProvider("alpha") // 无会话
	withWebConfigTestSession(t, webConfigTestYAML)
	chatWebInvalidateRuntimeProvider("alpha") // 有会话、无 LocalRuntimeHost
	chatWebInvalidateRuntimeProvider("")      // 空名同样安全
}

// webConfigInlineProviderTestYAML 是 inline api_key 形态的最小配置，避免
// Key Store 依赖，便于断言“保存新 key 后内存 provider 对象与 runtime
// 注册表同步重建”。
const webConfigInlineProviderTestYAML = `providers:
  default_provider: alpha
  items:
    alpha:
      enabled: true
      protocol: openai
      base_url: https://api.example.com
      api_path: /v1/chat/completions
      api_key: test-secret-123
      default_model: gpt-4o
      supported_models:
        - gpt-4o
aicli:
  chat:
    default_provider: alpha
    default_model: gpt-4o
`

// webConfigEmptyProviderTestYAML 用于删除场景：配置中不再存在 alpha。
const webConfigEmptyProviderTestYAML = `providers:
  default_provider: alpha
  items: {}
aicli:
  chat:
    default_provider: alpha
    default_model: gpt-4o
`

// TestChatWebInvalidateRuntimeProviderRebuildsActiveProvider 回归“更新
// api-key 后继续对话报 provider not found、切换 provider 后才正常”：
// 保存路径先刷新 session.Config（含新 key），再调用
// chatWebInvalidateRuntimeProvider。注销后必须立即按最新配置重建 runtime
// 注册表，并且同步刷新 session.Provider（否则重建仍携带旧 key）。
func TestChatWebInvalidateRuntimeProviderRebuildsActiveProvider(t *testing.T) {
	bootstrapManager, err := runtimebootstrap.NewManager(&runtimebootstrap.Options{
		Config: runtimecfg.DefaultRuntimeConfig(),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer bootstrapManager.Stop()
	rt := bootstrapManager.LLMRuntime()

	path := withWebConfigTestSession(t, webConfigInlineProviderTestYAML)
	session := chatWebSession()
	if session == nil {
		t.Fatal("no web session registered")
	}
	session.LocalRuntimeHost = &localChatRuntimeHost{Bootstrap: bootstrapManager}
	session.ProviderName = "alpha"

	// 装配与真实运行一致的初始状态：会话当前使用旧 key 的 provider，
	// 且已注册进 runtime 注册表。
	chatWebRefreshSessionConfig()
	current, ok := session.Config.Providers.Items["alpha"]
	if !ok {
		t.Fatal("alpha not found in session config")
	}
	session.Provider = current
	if err := ensureLocalRuntimeProvider(rt, session); err != nil {
		t.Fatalf("ensureLocalRuntimeProvider: %v", err)
	}
	if _, err := rt.GetProvider("alpha"); err != nil {
		t.Fatalf("precondition: provider should be registered: %v", err)
	}

	// 保存新 api-key：写盘 + 刷新内存配置（与 HandleChatWebAPIConfigProviders
	// 的更新链路一致）。
	newYAML := strings.Replace(webConfigInlineProviderTestYAML, "test-secret-123", "sk-new-999", 1)
	if err := os.WriteFile(path, []byte(newYAML), 0o644); err != nil {
		t.Fatalf("write updated config: %v", err)
	}
	chatWebRefreshSessionConfig()
	if got := session.Provider.APIKey; got != "test-secret-123" {
		t.Fatalf("precondition: session.Provider should still hold old key before invalidate, got %q", got)
	}

	chatWebInvalidateRuntimeProvider("alpha")

	// 修复点 1：注销后立即重建，保存后的下一轮对话不再 provider not found。
	if _, err := rt.GetProvider("alpha"); err != nil {
		t.Fatalf("保存 api-key 后 runtime provider 应立即可用（provider not found 回归）: %v", err)
	}
	// 修复点 2：内存 provider 对象随保存刷新，重建不再携带旧 key。
	if got := session.Provider.APIKey; got != "sk-new-999" {
		t.Fatalf("session.Provider.APIKey = %q, want sk-new-999（内存 provider 对象应随保存刷新）", got)
	}

	// 删除场景保持原行为：provider 不再存在于配置时注销后不重建，
	// 下一次使用仍报 provider not found（由模型选择路径按需重建）。
	if err := os.WriteFile(path, []byte(webConfigEmptyProviderTestYAML), 0o644); err != nil {
		t.Fatalf("write deleted config: %v", err)
	}
	chatWebRefreshSessionConfig()
	chatWebInvalidateRuntimeProvider("alpha")
	if _, err := rt.GetProvider("alpha"); err == nil {
		t.Fatal("已删除的 provider 注销后不应重建，GetProvider 应继续报错")
	}
}

// TestHandleChatWebAPIConfigProviders_Delete 验证删除 provider。
func TestHandleChatWebAPIConfigProviders_Delete(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersDelete, map[string]interface{}{
		"names": []string{"alpha"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	if len(snap.Providers) != 1 || snap.Providers[0].Name != "beta" {
		t.Fatalf("providers after delete = %+v, want only beta", snap.Providers)
	}
}

// TestHandleChatWebAPIConfigProviders_DeleteEmptyNames 空名称列表返回 400。
func TestHandleChatWebAPIConfigProviders_DeleteEmptyNames(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersDelete, map[string]interface{}{
		"names": []string{},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// TestHandleChatWebAPIConfigProviders_Enabled 验证批量启用/禁用。
func TestHandleChatWebAPIConfigProviders_Enabled(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersEnabled, map[string]interface{}{
		"names":   []string{"alpha"},
		"enabled": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	if alpha := configProviderByName(t, snap, "alpha"); alpha.Enabled {
		t.Error("alpha.enabled = true, want false after disable")
	}
}

// TestHandleChatWebAPIConfigChat 验证 aicli.chat 默认偏好更新。
func TestHandleChatWebAPIConfigChat(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigChat, map[string]interface{}{
		"default_provider": "beta",
		"default_model":    "claude-3-5-sonnet",
		"reasoning_effort": "high",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec2, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	snap := decodeConfigSnapshot(t, rec2.Body.String())
	if snap.Chat.DefaultProvider != "beta" || snap.Chat.DefaultModel != "claude-3-5-sonnet" || snap.Chat.ReasoningEffort != "high" {
		t.Errorf("chat defaults after update = %+v", snap.Chat)
	}
}

// TestHandleChatWebAPIConfigProviders_MethodNotAllowed 非 POST 请求返回 405。
func TestHandleChatWebAPIConfigProviders_MethodNotAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/web/api/config/providers", nil)
	HandleChatWebAPIConfigProviders(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["status"] != "rejected" {
		t.Errorf("status = %q, want rejected", resp["status"])
	}
}

// fetchModelsMixedProtocolsServer 返回混合协议模型列表的 mock：模拟
// new-api 类聚合网关的 /models 同时列出 openai（gpt-4o/gpt-4o-mini/o3、
// 未匹配卡片的 gpt-5.6 视为当前协议）、codex 卡片模型（gpt-5.6）、
// anthropic（claude-sonnet-4-5）与 gemini（gemini-2.5-pro）模型。
func fetchModelsMixedProtocolsServer(t *testing.T, authHeader *string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("Authorization"); v != "" {
			*authHeader = v
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[` +
			`{"id":"gpt-4o"},{"id":"gpt-4o-mini"},{"id":"o3"},` +
			`{"id":"gpt-5.6"},{"id":"claude-sonnet-4-5"},{"id":"gemini-2.5-pro"}]}`))
	})
	return httptest.NewServer(mux)
}

type fetchModelsGroupResponse struct {
	Protocol         string   `json:"protocol"`
	LoginProtocol    string   `json:"login_protocol"`
	ProviderTemplate string   `json:"provider_template"`
	HasTemplate      bool     `json:"has_template"`
	Primary          bool     `json:"primary"`
	Models           []string `json:"models"`
	// OtherModels 是该组中不属于主组的模型（跨组去重）：多协议卡模型可能
	// 同时出现在主组和其他组，不应重复计入“被过滤”数量。
	OtherModels []string `json:"other_models"`
}

type fetchModelsClassifiedResponse struct {
	Status         string                              `json:"status"`
	Endpoint       string                              `json:"endpoint"`
	Models         []string                            `json:"models"`
	ModelsTotal    int                                 `json:"models_total"`
	Protocol       string                              `json:"protocol"`
	LoginProtocol  string                              `json:"login_protocol"`
	OtherModelsCnt int                                 `json:"other_models_count"`
	VerifiedCnt    int                                 `json:"verified_models_count"`
	AssumedCnt     int                                 `json:"assumed_models_count"`
	AssumedModels  []string                            `json:"assumed_models"`
	Groups         []fetchModelsGroupResponse          `json:"groups"`
	AuthNotice     string                              `json:"auth_notice"`
	ModelMetadata  map[string]fetchModelsMetadataEntry `json:"model_metadata"`
}

// fetchModelsMetadataEntry 对应后端 model_metadata 的单个模型视图，字段
// 与前端 reasoning 编辑器回显一致（chatWebConfigModel 的 JSON 子集）。
type fetchModelsMetadataEntry struct {
	ReasoningModel         bool     `json:"reasoning_model"`
	ReasoningEfforts       []string `json:"reasoning_efforts"`
	DefaultReasoningEffort string   `json:"default_reasoning_effort"`
	CompactReasoningEffort string   `json:"compact_reasoning_effort"`
	MaxContextTokens       int      `json:"max_context_tokens"`
}

func fetchModelsGroupByProtocol(t *testing.T, groups []fetchModelsGroupResponse, protocol string) *fetchModelsGroupResponse {
	t.Helper()
	for i := range groups {
		if strings.EqualFold(groups[i].Protocol, protocol) {
			return &groups[i]
		}
	}
	return nil
}

func fetchModelsContains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// fetchModelsProbeFirstServer 模拟一个网关：/models 列出混合模型，真实补全
// 探测结果与模型卡提示故意不同（例如 gpt-6-astra 有 codex 卡但只支持 chat）。
func fetchModelsProbeFirstServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"gpthelp/gpt-6-astra"},
			{"id":"gpthelp/gpt-6.1-sol"},
			{"id":"gpthelp/gpt-6.2-astra"},
			{"id":"gpthelp/gpt-image-2"},
			{"id":"claude-sonnet-4-6"}
		]}`))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "gpthelp/gpt-6-astra" || model == "gpthelp/gpt-6.1-sol" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}]}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"model is not supported for this format"}}`))
	})
	mux.HandleFunc("/v1/responses", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "gpthelp/gpt-6.1-sol" || model == "gpthelp/gpt-6.2-astra" {
			_, _ = w.Write([]byte(`{"object":"response","id":"resp_1","output":[]}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"model is not supported for this format"}}`))
	})
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "claude-sonnet-4-6" {
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"hi"}]}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"model is not supported for this format"}}`))
	})
	return httptest.NewServer(mux)
}

func TestHandleChatWebAPIConfigProvidersFetchModels_UsesProbeAsPrimary(t *testing.T) {
	srv := fetchModelsProbeFirstServer(t)
	defer srv.Close()

	withWebConfigTestSession(t, webConfigTestYAML)

	for _, tc := range []struct {
		name           string
		protocol       string
		wantModels     []string
		wantExcluded   []string
		wantCodexGroup []string
	}{
		{
			name:           "openai",
			protocol:       "openai",
			wantModels:     []string{"gpthelp/gpt-6-astra", "gpthelp/gpt-6.1-sol"},
			wantExcluded:   []string{"gpthelp/gpt-6.2-astra", "gpthelp/gpt-image-2", "claude-sonnet-4-6"},
			wantCodexGroup: []string{"gpthelp/gpt-6.1-sol", "gpthelp/gpt-6.2-astra"},
		},
		{
			name:         "codex",
			protocol:     "codex",
			wantModels:   []string{"gpthelp/gpt-6.1-sol", "gpthelp/gpt-6.2-astra"},
			wantExcluded: []string{"gpthelp/gpt-6-astra", "gpthelp/gpt-image-2", "claude-sonnet-4-6"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
				"protocol": tc.protocol,
				"base_url": srv.URL,
				"api_key":  "sk-probe-first",
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
			}
			var resp fetchModelsClassifiedResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.Protocol != tc.protocol {
				t.Fatalf("protocol = %q, want %q", resp.Protocol, tc.protocol)
			}
			if strings.Join(resp.Models, ",") != strings.Join(tc.wantModels, ",") {
				t.Fatalf("models = %v, want %v", resp.Models, tc.wantModels)
			}
			for _, leak := range tc.wantExcluded {
				if fetchModelsContains(resp.Models, leak) {
					t.Errorf("models 混入了不应支持的模型 %q: %v", leak, resp.Models)
				}
			}
			if resp.VerifiedCnt != len(tc.wantModels) || resp.AssumedCnt != 0 {
				t.Errorf("verified/assumed = %d/%d, want %d/0", resp.VerifiedCnt, resp.AssumedCnt, len(tc.wantModels))
			}
			// gpt-6-astra 虽然卡片推荐 codex，但实测只支持 openai：不能出现在 codex 组。
			codexGroup := fetchModelsGroupByProtocol(t, resp.Groups, "codex")
			if codexGroup == nil {
				t.Fatalf("missing codex group: %+v", resp.Groups)
			}
			if tc.wantCodexGroup != nil && strings.Join(codexGroup.Models, ",") != strings.Join(tc.wantCodexGroup, ",") {
				t.Fatalf("codex group = %v, want %v", codexGroup.Models, tc.wantCodexGroup)
			}
			if fetchModelsContains(codexGroup.Models, "gpthelp/gpt-6-astra") {
				t.Fatalf("codex group must follow actual probe, not card hint: %v", codexGroup.Models)
			}
			// 图片模型不走补全探测，仍由 openai.images 卡片归类。
			imageGroup := fetchModelsGroupByProtocol(t, resp.Groups, "openai_image")
			if imageGroup == nil || !fetchModelsContains(imageGroup.Models, "gpthelp/gpt-image-2") {
				t.Fatalf("missing image group: %+v", resp.Groups)
			}
			// 模型卡仍补充能力信息。
			meta, ok := resp.ModelMetadata["gpthelp/gpt-6.1-sol"]
			if !ok || meta.MaxContextTokens != 1000000 || !meta.ReasoningModel {
				t.Fatalf("model card info supplement missing: %+v", resp.ModelMetadata)
			}
		})
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_FiltersOtherProtocols 验证
// 聚合网关混合协议列表的按协议过滤：openai provider 的 fetch-models 只返回
// openai 组模型，claude-*/gemini-*/codex 卡片模型归入其他协议组。
func TestHandleChatWebAPIConfigProvidersFetchModels_FiltersOtherProtocols(t *testing.T) {
	var authHeader string
	srv := fetchModelsMixedProtocolsServer(t, &authHeader)
	defer srv.Close()

	yaml := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	withWebConfigTestSession(t, yaml)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"protocol":         "openai",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp fetchModelsClassifiedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" {
		t.Fatalf("status = %q, want ok", resp.Status)
	}
	// 主组：openai 组模型（含未匹配卡片的 gpt-4o/gpt-4o-mini/o3，与 login
	// 语义一致：未匹配模型跟随当前 provider 协议）。
	for _, want := range []string{"gpt-4o", "gpt-4o-mini", "o3"} {
		if !fetchModelsContains(resp.Models, want) {
			t.Errorf("models 缺少 openai 组模型 %q: %v", want, resp.Models)
		}
	}
	// 其他协议模型不得混入 openai provider 的 supported models。
	for _, leak := range []string{"claude-sonnet-4-5", "gemini-2.5-pro", "gpt-5.6"} {
		if fetchModelsContains(resp.Models, leak) {
			t.Errorf("models 混入了其他协议模型 %q: %v", leak, resp.Models)
		}
	}
	if resp.Protocol != "openai" {
		t.Errorf("protocol = %q, want openai", resp.Protocol)
	}
	if resp.ModelsTotal != 6 {
		t.Errorf("models_total = %d, want 6", resp.ModelsTotal)
	}
	if resp.OtherModelsCnt != 3 {
		t.Errorf("other_models_count = %d, want 3 (gpt-5.6/claude/gemini)", resp.OtherModelsCnt)
	}
	anthropicGroup := fetchModelsGroupByProtocol(t, resp.Groups, "anthropic")
	if anthropicGroup == nil || !fetchModelsContains(anthropicGroup.Models, "claude-sonnet-4-5") {
		t.Errorf("groups 缺少 anthropic 组的 claude-sonnet-4-5: %+v", resp.Groups)
	}
	geminiGroup := fetchModelsGroupByProtocol(t, resp.Groups, "gemini")
	if geminiGroup == nil || !fetchModelsContains(geminiGroup.Models, "gemini-2.5-pro") {
		t.Errorf("groups 缺少 gemini 组的 gemini-2.5-pro: %+v", resp.Groups)
	}
	codexGroup := fetchModelsGroupByProtocol(t, resp.Groups, "codex")
	if codexGroup == nil || !fetchModelsContains(codexGroup.Models, "gpt-5.6") {
		t.Errorf("groups 缺少 codex 组的 gpt-5.6: %+v", resp.Groups)
	}
	primaryCount := 0
	for _, group := range resp.Groups {
		if group.Primary {
			primaryCount++
			if !strings.EqualFold(group.Protocol, "openai") {
				t.Errorf("primary 组协议 = %q, want openai", group.Protocol)
			}
		}
	}
	if primaryCount != 1 {
		t.Errorf("primary 组数量 = %d, want 1; groups: %+v", primaryCount, resp.Groups)
	}
	// openai 协议下未匹配卡片的模型按当前协议假定可用（/v1/models 是
	// OpenAI 风格端点），照旧合并进 models：verified=0、assumed=3。
	if resp.VerifiedCnt != 0 || resp.AssumedCnt != 3 {
		t.Errorf("verified/assumed = %d/%d, want 0/3", resp.VerifiedCnt, resp.AssumedCnt)
	}
	if len(resp.AssumedModels) != 0 {
		t.Errorf("openai 协议不应剔除 assumed 模型, got %v", resp.AssumedModels)
	}
	// 各组 other_models 之和必须等于 other_models_count（跨组去重口径）。
	otherSum := 0
	for _, group := range resp.Groups {
		otherSum += len(group.OtherModels)
	}
	if otherSum != resp.OtherModelsCnt {
		t.Errorf("groups other_models 之和 = %d, want other_models_count %d", otherSum, resp.OtherModelsCnt)
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_FiltersForAnthropicProvider
// 反向验证：anthropic provider 拉取同一混合列表时，gemini/codex 卡片模型被
// 过滤到其他协议组，anthropic 卡片模型保留。
func TestHandleChatWebAPIConfigProvidersFetchModels_FiltersForAnthropicProvider(t *testing.T) {
	var authHeader string
	srv := fetchModelsMixedProtocolsServer(t, &authHeader)
	defer srv.Close()

	yaml := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	yaml = strings.Replace(yaml, "protocol: openai", "protocol: anthropic", 1)
	yaml = strings.Replace(yaml, "api_path: /v1/chat/completions", "api_path: /v1/messages", 1)
	withWebConfigTestSession(t, yaml)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"protocol":         "anthropic",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp fetchModelsClassifiedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" {
		t.Fatalf("status = %q, want ok", resp.Status)
	}
	if !fetchModelsContains(resp.Models, "claude-sonnet-4-5") {
		t.Errorf("models 缺少 anthropic 组模型 claude-sonnet-4-5: %v", resp.Models)
	}
	for _, leak := range []string{"gemini-2.5-pro", "gpt-5.6"} {
		if fetchModelsContains(resp.Models, leak) {
			t.Errorf("models 混入了其他协议模型 %q: %v", leak, resp.Models)
		}
	}
	// anthropic 协议不做“无卡数据即假定可用”的合并：未匹配卡片的
	// gpt-4o/gpt-4o-mini/o3 仅因 fallback 归入 anthropic 组（assumed），
	// 不得并入 supported_models，应单独放入 assumed_models。
	if len(resp.Models) != 1 || resp.Models[0] != "claude-sonnet-4-5" {
		t.Errorf("models = %v, want 仅 claude-sonnet-4-5", resp.Models)
	}
	if resp.VerifiedCnt != 1 || resp.AssumedCnt != 3 {
		t.Errorf("verified/assumed = %d/%d, want 1/3", resp.VerifiedCnt, resp.AssumedCnt)
	}
	for _, want := range []string{"gpt-4o", "gpt-4o-mini", "o3"} {
		if !fetchModelsContains(resp.AssumedModels, want) {
			t.Errorf("assumed_models 缺少 %q: %v", want, resp.AssumedModels)
		}
	}
	if resp.Protocol != "anthropic" {
		t.Errorf("protocol = %q, want anthropic", resp.Protocol)
	}
	if resp.OtherModelsCnt < 2 {
		t.Errorf("other_models_count = %d, want >= 2 (gemini/codex 组)", resp.OtherModelsCnt)
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_NewProviderClassified 验证
// 新增前探测流程同样按协议过滤：显式 openai 协议探测混合列表只返回 openai
// 组模型。
func TestHandleChatWebAPIConfigProvidersFetchModels_NewProviderClassified(t *testing.T) {
	var authHeader string
	srv := fetchModelsMixedProtocolsServer(t, &authHeader)
	defer srv.Close()

	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"protocol":         "openai",
		"base_url":         srv.URL,
		"api_key":          "test-temp-probe-777",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp fetchModelsClassifiedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" || len(resp.Models) == 0 {
		t.Fatalf("resp = %+v, want openai 组模型", resp)
	}
	for _, leak := range []string{"claude-sonnet-4-5", "gemini-2.5-pro", "gpt-5.6"} {
		if fetchModelsContains(resp.Models, leak) {
			t.Errorf("models 混入了其他协议模型 %q: %v", leak, resp.Models)
		}
	}
	if !fetchModelsContains(resp.Models, "gpt-4o") {
		t.Errorf("models 缺少 openai 组模型 gpt-4o: %v", resp.Models)
	}
	if authHeader != "Bearer test-temp-probe-777" {
		t.Errorf("Authorization = %q, want 请求内联 key", authHeader)
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_CodexProviderExcludesAssumed
// 复刻 opencode.ai 网关实测场景：codex provider 拉取混合列表时，未匹配
// 卡片的模型（gpt-4o 等）仅因“跟随当前协议 fallback”归入 codex 组，但
// 网关会明确拒绝它们走 /v1/responses（“Model X is not supported for
// format openai”）。这些 assumed 模型不得并入 supported_models，应单独
// 放入 assumed_models；只有有卡数据支持的 codex 模型（gpt-5.6）保留。
func TestHandleChatWebAPIConfigProvidersFetchModels_CodexProviderExcludesAssumed(t *testing.T) {
	var authHeader string
	srv := fetchModelsMixedProtocolsServer(t, &authHeader)
	defer srv.Close()

	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"protocol":         "codex",
		"base_url":         srv.URL,
		"api_key":          "sk-temp-probe-778",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp fetchModelsClassifiedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" {
		t.Fatalf("status = %q, want ok", resp.Status)
	}
	if resp.Protocol != "codex" {
		t.Errorf("protocol = %q, want codex", resp.Protocol)
	}
	if resp.ModelsTotal != 6 {
		t.Errorf("models_total = %d, want 6", resp.ModelsTotal)
	}
	if len(resp.Models) != 1 || resp.Models[0] != "gpt-5.6" {
		t.Errorf("models = %v, want 仅卡数据支持的 gpt-5.6", resp.Models)
	}
	if resp.VerifiedCnt != 1 || resp.AssumedCnt != 3 {
		t.Errorf("verified/assumed = %d/%d, want 1/3", resp.VerifiedCnt, resp.AssumedCnt)
	}
	for _, want := range []string{"gpt-4o", "gpt-4o-mini", "o3"} {
		if !fetchModelsContains(resp.AssumedModels, want) {
			t.Errorf("assumed_models 缺少 %q: %v", want, resp.AssumedModels)
		}
	}
	if resp.OtherModelsCnt != 2 {
		t.Errorf("other_models_count = %d, want 2 (claude/gemini)", resp.OtherModelsCnt)
	}
	otherSum := 0
	for _, group := range resp.Groups {
		otherSum += len(group.OtherModels)
		if group.Primary && !strings.EqualFold(group.Protocol, "codex") {
			t.Errorf("primary 组协议 = %q, want codex", group.Protocol)
		}
	}
	if otherSum != resp.OtherModelsCnt {
		t.Errorf("groups other_models 之和 = %d, want other_models_count %d", otherSum, resp.OtherModelsCnt)
	}
	anthropicGroup := fetchModelsGroupByProtocol(t, resp.Groups, "anthropic")
	if anthropicGroup == nil || !fetchModelsContains(anthropicGroup.OtherModels, "claude-sonnet-4-5") {
		t.Errorf("anthropic 组 other_models 缺少 claude-sonnet-4-5: %+v", resp.Groups)
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_ModelMetadataOverridesSavedReasoning
// 验证「获取模型列表」的覆盖语义：返回的 model_metadata 必须来自本次模型
// 元数据重匹配（/models 元数据 → model card → 协议默认值），而不是已保存的
// provider.model_capabilities——否则前端重建 reasoning 编辑行时会回显过期
// 配置，用户“获取模型列表”后仍会保存旧 reasoning。
func TestHandleChatWebAPIConfigProvidersFetchModels_ModelMetadataOverridesSavedReasoning(t *testing.T) {
	var authHeader string
	const modelID = "meta-override-model-v1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("Authorization"); v != "" {
			authHeader = v
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"` + modelID + `"}]}`))
	}))
	defer srv.Close()

	// 用户级模型卡给出 reasoning 元数据（minimal/high、400k context）。
	cardsPath := filepath.Join(t.TempDir(), "model_cards.yaml")
	cardsYAML := `version: 1
cards:
  - id: test.meta-override
    title: Meta Override
    priority: 100
    provider_template: openai.chat
    match:
      model_ids:
        - meta-override-model-v1
    capability:
      reasoning_model: true
      reasoning_efforts: [minimal, high]
      default_reasoning_effort: high
      max_context_tokens: 400000
`
	if err := os.WriteFile(cardsPath, []byte(cardsYAML), 0o644); err != nil {
		t.Fatalf("write model cards: %v", err)
	}

	yamlContent := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	yamlContent = strings.Replace(yamlContent,
		"aicli:\n",
		"aicli:\n  model_cards:\n    user_path: "+filepath.ToSlash(cardsPath)+"\n",
		1,
	)
	// 已保存配置与卡片冲突（low/low）：覆盖语义要求冲突时以本次元数据为准，
	// 旧 model_capabilities 不得作为合并基底遮蔽匹配结果。
	yamlContent = strings.Replace(yamlContent,
		"      model_capabilities:\n        gpt-4o:",
		"      model_capabilities:\n        "+modelID+":\n"+
			"          reasoning_model: true\n"+
			"          reasoning_efforts: [low]\n"+
			"          default_reasoning_effort: low\n"+
			"        gpt-4o:",
		1,
	)
	withWebConfigTestSession(t, yamlContent)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp fetchModelsClassifiedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if authHeader == "" {
		t.Fatalf("mock 未收到 Authorization 头")
	}
	if !fetchModelsContains(resp.Models, modelID) {
		t.Fatalf("models 缺少 %q: %v", modelID, resp.Models)
	}
	meta, ok := resp.ModelMetadata[modelID]
	if !ok {
		t.Fatalf("model_metadata 缺少 %q（前端无法重建 reasoning 编辑行）: %+v", modelID, resp.ModelMetadata)
	}
	if !meta.ReasoningModel || strings.Join(meta.ReasoningEfforts, ",") != "minimal,high" || meta.DefaultReasoningEffort != "high" {
		t.Errorf("model_metadata[%s] = %+v, want 卡片元数据 minimal,high/high（非已保存的 low/low）", modelID, meta)
	}
	if meta.MaxContextTokens != 400000 {
		t.Errorf("model_metadata[%s].max_context_tokens = %d, want 400000", modelID, meta.MaxContextTokens)
	}
}

// fetchModelsTestServer 起一个 mock 的 OpenAI 风格 /v1/models 端点，
// 记录收到的 Authorization 头以便断言内联/已保存 key 的传递。
func fetchModelsTestServer(t *testing.T, authHeader *string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		// 只记录带鉴权的请求：fetch-models 现在会附带一次匿名探测请求
		// （判定端点是否校验 key），匿名请求不得覆盖已保存 key 的记录。
		if v := r.Header.Get("Authorization"); v != "" {
			*authHeader = v
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"},{"id":"o3"}]}`))
	})
	return httptest.NewServer(mux)
}

// fetchModelsAuthRequiredServer 是校验 key 的 mock：匿名请求返回 401，
// 带 Authorization 才返回模型列表——模拟正常鉴权网关的行为。
func fetchModelsAuthRequiredServer(t *testing.T, authHeader *string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("Authorization"); v != "" {
			*authHeader = v
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"},{"id":"o3"}]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"missing api key"}}`))
	})
	return httptest.NewServer(mux)
}

// TestHandleChatWebAPIConfigProvidersFetchModels_SavedProvider 验证以磁盘
// 已保存 provider 为基底拉取模型列表（api key 用已保存的）。
func TestHandleChatWebAPIConfigProvidersFetchModels_SavedProvider(t *testing.T) {
	var authHeader string
	srv := fetchModelsTestServer(t, &authHeader)
	defer srv.Close()

	yaml := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	withWebConfigTestSession(t, yaml)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status   string   `json:"status"`
		Endpoint string   `json:"endpoint"`
		Models   []string `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" || len(resp.Models) != 3 {
		t.Fatalf("resp = %+v, want 3 models", resp)
	}
	if resp.Endpoint != srv.URL+"/v1/models" {
		t.Errorf("endpoint = %q, want %q", resp.Endpoint, srv.URL+"/v1/models")
	}
	if authHeader != "Bearer test-secret-123" {
		t.Errorf("Authorization = %q, want 已保存 key", authHeader)
	}
	for _, want := range []string{"gpt-4o", "o3"} {
		found := false
		for _, m := range resp.Models {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("models 缺少 %q: %v", want, resp.Models)
		}
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_NewProvider 验证新增流程：
// name 尚未保存（可缺省）时用请求里的 base_url / api_key 临时探测，
// 内联 key 优先于磁盘保存的 key。
func TestHandleChatWebAPIConfigProvidersFetchModels_NewProvider(t *testing.T) {
	var authHeader string
	srv := fetchModelsTestServer(t, &authHeader)
	defer srv.Close()

	withWebConfigTestSession(t, webConfigTestYAML)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"protocol":         "openai",
		"base_url":         srv.URL,
		"api_key":          "test-temp-probe-777",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status string   `json:"status"`
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" || len(resp.Models) != 3 {
		t.Fatalf("resp = %+v, want 3 models", resp)
	}
	if authHeader != "Bearer test-temp-probe-777" {
		t.Errorf("Authorization = %q, want 请求内联 key", authHeader)
	}
}

// TestHandleChatWebAPIConfigProvidersProbeModels_WriteBack 验证 probe-models
// 端到端：supported 结论写回用户级 model_cards.yaml（路径隔离到临时目录），
// unknown / unsupported 不落卡；重复探测幂等，不重复写卡、不改写文件。
func TestHandleChatWebAPIConfigProvidersProbeModels_WriteBack(t *testing.T) {
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"no such endpoint"}}`))
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch body.Model {
		case "m-good":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		case "m-bad":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Model m-bad is not supported for protocol openai"}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
		}
	}))
	defer probeSrv.Close()

	cardsPath := filepath.Join(t.TempDir(), "model_cards.yaml")
	// model_cards.user_path 必须写进磁盘 YAML：probe-models 经
	// chatWebConfigPath → reloadChatConfigForModelCommand 会用磁盘配置整体
	// 替换 session.Config，内存里手工设置的 AICLI 段会被冲掉。
	yamlContent := strings.Replace(
		webConfigTestYAML,
		"aicli:\n",
		"aicli:\n  model_cards:\n    user_path: "+filepath.ToSlash(cardsPath)+"\n",
		1,
	)
	withWebConfigTestSession(t, yamlContent)

	post := func() *httptest.ResponseRecorder {
		return postConfigJSON(t, HandleChatWebAPIConfigProvidersProbeModels, map[string]interface{}{
			"base_url":  probeSrv.URL,
			"api_key":   "sk-probe-test",
			"models":    []string{"m-good", "m-bad", "m-auth"},
			"protocols": []string{"openai"},
		})
	}

	rec := post()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status           string                     `json:"status"`
		Results          []providerModelProbeResult `json:"results"`
		SupportedModels  []string                   `json:"supported_models"`
		WrittenCards     []string                   `json:"written_cards"`
		UserCardsPath    string                     `json:"user_cards_path"`
		WriteBackError   string                     `json:"write_back_error"`
		WriteBackEnabled bool                       `json:"write_back_enabled"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" || !resp.WriteBackEnabled {
		t.Fatalf("status/write_back = %q/%v, want ok/true", resp.Status, resp.WriteBackEnabled)
	}
	verdictOf := func(model string) providerModelSingleProbe {
		for _, result := range resp.Results {
			if result.Model != model || len(result.Probes) == 0 {
				continue
			}
			return result.Probes[0]
		}
		t.Fatalf("results 缺少模型 %q: %+v", model, resp.Results)
		return providerModelSingleProbe{}
	}
	if probe := verdictOf("m-good"); probe.Verdict != string(probeVerdictSupported) || probe.Protocol != "openai" {
		t.Errorf("m-good probe = %+v, want openai/supported", probe)
	}
	if probe := verdictOf("m-bad"); probe.Verdict != string(probeVerdictUnsupported) {
		t.Errorf("m-bad probe = %+v, want unsupported", probe)
	}
	if probe := verdictOf("m-auth"); probe.Verdict != string(probeVerdictUnknown) {
		t.Errorf("m-auth probe = %+v, want unknown（鉴权错误不下负向结论）", probe)
	}
	if len(resp.SupportedModels) != 1 || resp.SupportedModels[0] != "m-good" {
		t.Errorf("supported_models = %v, want [m-good]", resp.SupportedModels)
	}
	if len(resp.WrittenCards) != 1 || resp.WriteBackError != "" {
		t.Fatalf("written_cards/error = %v/%q, want 恰好 1 张卡且无错误", resp.WrittenCards, resp.WriteBackError)
	}
	if resp.UserCardsPath == "" {
		t.Fatal("user_cards_path 不应为空")
	}
	if filepath.Clean(resp.UserCardsPath) != filepath.Clean(cardsPath) {
		t.Errorf("user_cards_path = %q, want %q（配置的 user_path 未生效）", resp.UserCardsPath, cardsPath)
	}

	data, err := os.ReadFile(cardsPath)
	if err != nil {
		t.Fatalf("read written cards: %v", err)
	}
	catalog := &modelcard.Catalog{}
	if err := yaml.Unmarshal(data, catalog); err != nil {
		t.Fatalf("parse written cards: %v", err)
	}
	if len(catalog.Cards) != 1 {
		t.Fatalf("cards = %d 张, want 仅 supported 的 1 张: %+v", len(catalog.Cards), catalog.Cards)
	}
	card := catalog.Cards[0]
	if !fetchModelsContains(card.Match.ModelIDs, "m-good") || card.ProviderTemplate != "openai.chat" || card.Fallback {
		t.Errorf("card = %+v, want 匹配 m-good、模板 openai.chat、非 fallback", card)
	}

	// 幂等：重复探测不再写卡，文件内容保持不变，也不产生 .bak 备份。
	before := string(data)
	rec2 := post()
	if rec2.Code != http.StatusOK {
		t.Fatalf("second status = %d; body: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		WrittenCards   []string `json:"written_cards"`
		WriteBackError string   `json:"write_back_error"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode second response: %v", err)
	}
	if len(resp2.WrittenCards) != 0 || resp2.WriteBackError != "" {
		t.Errorf("second written_cards/error = %v/%q, want 空/空（幂等）", resp2.WrittenCards, resp2.WriteBackError)
	}
	after, err := os.ReadFile(cardsPath)
	if err != nil {
		t.Fatalf("re-read cards: %v", err)
	}
	if string(after) != before {
		t.Error("重复探测不应改写 model_cards.yaml")
	}
	if _, err := os.Stat(cardsPath + ".bak"); !os.IsNotExist(err) {
		t.Errorf("不应产生 .bak 备份: %v", err)
	}
}

// TestHandleChatWebAPIConfigProvidersProbeModels_PreservesExistingCards
// 验证写回对已有用户卡片文件的安全语义：重写前先备份 .bak、手工卡原样
// 保留；现有文件解析失败时拒绝写入并保持原文件与既有 .bak 不动。
func TestHandleChatWebAPIConfigProvidersProbeModels_PreservesExistingCards(t *testing.T) {
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer probeSrv.Close()

	original := "version: 1\ncards:\n  - id: manual.test\n    title: Manual\n    priority: 100\n    provider_template: openai.chat\n    match:\n      model_ids:\n        - m-manual\n"
	cardsPath := filepath.Join(t.TempDir(), "model_cards.yaml")
	if err := os.WriteFile(cardsPath, []byte(original), 0o644); err != nil {
		t.Fatalf("seed cards file: %v", err)
	}
	yamlContent := strings.Replace(
		webConfigTestYAML,
		"aicli:\n",
		"aicli:\n  model_cards:\n    user_path: "+filepath.ToSlash(cardsPath)+"\n",
		1,
	)
	withWebConfigTestSession(t, yamlContent)

	post := func() *httptest.ResponseRecorder {
		return postConfigJSON(t, HandleChatWebAPIConfigProvidersProbeModels, map[string]interface{}{
			"base_url":  probeSrv.URL,
			"api_key":   "sk-probe-test",
			"models":    []string{"m-good"},
			"protocols": []string{"openai"},
		})
	}

	rec := post()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		WrittenCards   []string `json:"written_cards"`
		WriteBackError string   `json:"write_back_error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.WrittenCards) != 1 || resp.WriteBackError != "" {
		t.Fatalf("written_cards/error = %v/%q, want 1/空", resp.WrittenCards, resp.WriteBackError)
	}

	bak, err := os.ReadFile(cardsPath + ".bak")
	if err != nil {
		t.Fatalf("read .bak: %v", err)
	}
	if string(bak) != original {
		t.Error(".bak 应完整保留重写前的原始内容")
	}
	data, err := os.ReadFile(cardsPath)
	if err != nil {
		t.Fatalf("read rewritten cards: %v", err)
	}
	catalog := &modelcard.Catalog{}
	if err := yaml.Unmarshal(data, catalog); err != nil {
		t.Fatalf("parse rewritten cards: %v", err)
	}
	foundManual, foundProbe := false, false
	for _, card := range catalog.Cards {
		switch {
		case card.ID == "manual.test":
			foundManual = fetchModelsContains(card.Match.ModelIDs, "m-manual")
		case fetchModelsContains(card.Match.ModelIDs, "m-good"):
			foundProbe = true
		}
	}
	if !foundManual || !foundProbe {
		t.Errorf("cards = %+v, want 手工卡 manual.test 与探测卡并存", catalog.Cards)
	}

	// 现有文件解析失败：拒绝写入，原文件与既有 .bak 都不得被改动。
	corrupt := "a: b: c: [unclosed\n\tbad"
	if err := os.WriteFile(cardsPath, []byte(corrupt), 0o644); err != nil {
		t.Fatalf("seed corrupt cards file: %v", err)
	}
	rec2 := post()
	if rec2.Code != http.StatusOK {
		t.Fatalf("corrupt-case status = %d; body: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		WrittenCards   []string `json:"written_cards"`
		WriteBackError string   `json:"write_back_error"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode corrupt-case response: %v", err)
	}
	if resp2.WriteBackError == "" {
		t.Error("解析失败时 write_back_error 不应为空")
	}
	data2, err := os.ReadFile(cardsPath)
	if err != nil {
		t.Fatalf("re-read corrupt cards: %v", err)
	}
	if string(data2) != corrupt {
		t.Error("解析失败时不得改动原文件")
	}
	bak2, err := os.ReadFile(cardsPath + ".bak")
	if err != nil {
		t.Fatalf("re-read .bak: %v", err)
	}
	if string(bak2) != original {
		t.Error("解析失败时不得改动既有 .bak")
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_AnonymousEndpointNotice
// 验证公开端点（匿名也返回模型列表，如 opencode.ai 网关）在获取成功后附带
// auth_notice，明确告知“获取模型列表成功不代表 key 有效”。
func TestHandleChatWebAPIConfigProvidersFetchModels_AnonymousEndpointNotice(t *testing.T) {
	var authHeader string
	srv := fetchModelsTestServer(t, &authHeader)
	defer srv.Close()

	yaml := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	withWebConfigTestSession(t, yaml)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status     string   `json:"status"`
		Models     []string `json:"models"`
		AuthNotice string   `json:"auth_notice"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" || len(resp.Models) != 3 {
		t.Fatalf("resp = %+v, want 3 models", resp)
	}
	if resp.AuthNotice == "" {
		t.Fatal("公开端点应返回 auth_notice，提示列表成功不代表 key 有效")
	}
	if !strings.Contains(resp.AuthNotice, "未校验 API key") {
		t.Fatalf("auth_notice = %q, 应包含未校验提示", resp.AuthNotice)
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_NoNoticeWhenAuthRequired
// 验证正常鉴权端点（匿名 401）不附带 auth_notice，保持既有行为。
func TestHandleChatWebAPIConfigProvidersFetchModels_NoNoticeWhenAuthRequired(t *testing.T) {
	var authHeader string
	srv := fetchModelsAuthRequiredServer(t, &authHeader)
	defer srv.Close()

	yaml := strings.Replace(webConfigTestYAML, "https://api.example.com", srv.URL, 1)
	withWebConfigTestSession(t, yaml)

	rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, map[string]interface{}{
		"name":             "alpha",
		"skip_model_probe": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status     string   `json:"status"`
		Models     []string `json:"models"`
		AuthNotice string   `json:"auth_notice"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" || len(resp.Models) != 3 {
		t.Fatalf("resp = %+v, want 3 models", resp)
	}
	if resp.AuthNotice != "" {
		t.Fatalf("鉴权端点不应有 auth_notice, got %q", resp.AuthNotice)
	}
	// 匿名探测被 401 拒绝，不应影响已保存 key 的记录。
	if authHeader != "Bearer test-secret-123" {
		t.Errorf("Authorization = %q, want 已保存 key", authHeader)
	}
}

// TestHandleChatWebAPIConfigProvidersFetchModels_Errors 验证参数错误：
// 缺 name / 无 key / provider 不存在且无 base_url。
func TestHandleChatWebAPIConfigProvidersFetchModels_Errors(t *testing.T) {
	withWebConfigTestSession(t, webConfigTestYAML)

	cases := []struct {
		name string
		body map[string]interface{}
		want int
	}{
		{"缺 name 且缺 base_url", map[string]interface{}{}, http.StatusBadRequest},
		{"已保存但无 api key", map[string]interface{}{"name": "beta", "base_url": "https://mock.invalid"}, http.StatusBadGateway},
		{"未保存且无 base_url", map[string]interface{}{"name": "ghost"}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersFetchModels, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
