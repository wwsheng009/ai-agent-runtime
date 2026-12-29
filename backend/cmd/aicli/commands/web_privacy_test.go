package commands

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestPrivacyAICLIChatAndPipeWire(t *testing.T) {
	sent := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		sent <- string(data)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	adpt, err := adapter.NewAdapter("openai")
	require.NoError(t, err)
	provider := agentconfig.Provider{
		Protocol: "openai", APIKey: "key", BaseURL: server.URL,
		Privacy:       privacy.ProviderConfig{InheritRules: new(false), Rules: []privacy.Rule{{Pattern: "内部项目"}}},
		GlobalPrivacy: &privacy.Config{Enabled: true},
		ModelMappings: map[string]string{"alias": "actual"},
	}
	session := &ChatSession{ProviderName: "demo", Provider: provider, Model: "actual", RequestedModel: "alias",
		Adapter: adpt, HTTPClient: server.Client(), BaseURL: server.URL, cancelCtx: t.Context(), NoInteractive: true}
	_, err = (&aicliProviderTurnExecutor{session: session}).Complete(t.Context(), chatcore.ProviderTurnRequest{
		Messages: []types.Message{*types.NewUserMessage("内部项目")},
	})
	require.NoError(t, err)
	_, err = sendPipeRequest(&PipeSession{ProviderName: "demo", Provider: provider, RequestedModel: "alias", Model: "actual",
		Adapter: adpt, HTTPClient: server.Client(), BaseURL: server.URL}, "内部项目", false)
	require.NoError(t, err)
	for range 2 {
		body := <-sent
		require.NotContains(t, body, "内部项目")
		require.Contains(t, body, "[PRIVATE_1]")
		require.Contains(t, body, `"model":"actual"`)
	}
}

func TestWebPrivacyRoundTrip(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)
	session := chatWebSession()
	session.ProviderName = "alpha"
	chatWebRefreshSessionConfig()
	rules := privacy.ProviderConfig{InheritRules: new(false), Rules: []privacy.Rule{
		{Kind: "literal", Pattern: " 项目一 ", Replacement: "项目 X"},
		{Kind: "regex", Pattern: "EMP-[0-9]+"},
	}}
	save := func(body map[string]any, want *bool) {
		t.Helper()
		body["name"] = "alpha"
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, rules, session.Provider.Privacy, "refresh active CLI route even without a local runtime")
		rec = httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, ChatWebAPIConfigPath, nil))
		entry := configProviderByName(t, decodeConfigSnapshot(t, rec.Body.String()), "alpha")
		require.Equal(t, rules, entry.Privacy)
		for _, model := range entry.Models {
			if model.Name == "gpt-4o" {
				require.True(t, model.ReasoningModel)
				require.Equal(t, want, model.PrivacyEnabled)
				return
			}
		}
		t.Fatal("model not returned")
	}
	patch := func(value any) map[string]any {
		return map[string]any{"model_capabilities": map[string]any{"gpt-4o": map[string]any{"privacy_enabled": value}}}
	}
	set := patch(true)
	set["privacy"] = rules
	save(set, new(true))
	save(map[string]any{"enabled": true}, new(true))
	set = patch(false)
	set["privacy"] = rules
	save(set, new(false))
	save(patch(nil), nil)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(before), "privacy_enabled:")
	rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
		"name": "alpha", "privacy": privacy.ProviderConfig{InheritRules: new(false), Rules: []privacy.Rule{{Kind: "regex", Pattern: "private("}}},
	})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.NotContains(t, rec.Body.String(), "private(")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	for _, tc := range []struct {
		sent privacy.ProviderConfig
		want privacy.ProviderConfig
	}{
		{privacy.ProviderConfig{InheritRules: new(true)}, privacy.ProviderConfig{InheritRules: new(true)}},
		{privacy.ProviderConfig{}, privacy.ProviderConfig{}},
	} {
		rec = postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{"name": "alpha", "privacy": tc.sent})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, tc.want, session.Provider.Privacy)
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		if tc.sent.InheritRules == nil {
			require.NotContains(t, string(raw), "privacy:")
		} else {
			require.Contains(t, string(raw), "inherit_rules: true")
		}
	}
}

func TestGlobalPrivacyWebAPI(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)
	session := chatWebSession()
	session.ProviderName = "alpha"
	rec := httptest.NewRecorder()
	HandleChatWebAPIConfigPrivacy(rec, httptest.NewRequest(http.MethodGet, ChatWebAPIConfigPrivacyPath, nil))
	require.Equal(t, 200, rec.Code)
	require.Contains(t, rec.Body.String(), "Bearer")
	require.Contains(t, rec.Body.String(), "skey")
	require.Contains(t, rec.Body.String(), `"enabled":false`)
	rec = postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
		"name": "alpha", "privacy": privacy.ProviderConfig{InheritRules: new(true)},
	})
	require.Equal(t, 200, rec.Code)
	require.True(t, session.Provider.Privacy.InheritsGlobalRules())
	for _, cfg := range []privacy.Config{
		{Enabled: true, Rules: []privacy.Rule{{Pattern: "example", Replacement: "hidden"}}},
		{Enabled: false, Rules: []privacy.Rule{}},
	} {
		rec = postConfigJSON(t, HandleChatWebAPIConfigPrivacy, cfg)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		require.NotNil(t, session.Provider.GlobalPrivacy)
		require.Equal(t, cfg.Enabled, session.Provider.GlobalPrivacy.Enabled)
		effective := session.Provider.Privacy.Effective(session.Provider.GlobalPrivacy)
		require.Equal(t, cfg.Enabled, effective.Enabled)
		require.Equal(t, cfg.Rules, effective.Rules)
		require.True(t, session.Provider.ModelCapabilities["gpt-4o"].ReasoningModel)
	}
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	rec = postConfigJSON(t, HandleChatWebAPIConfigPrivacy, privacy.Config{Rules: []privacy.Rule{{Kind: "regex", Pattern: "secret("}}})
	require.Equal(t, 400, rec.Code)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
