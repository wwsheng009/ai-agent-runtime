package commands

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"gopkg.in/yaml.v3"
)

func TestWebProviderCopy(t *testing.T) {
	previous := agentconfig.GetGlobalConfig()
	t.Cleanup(func() { agentconfig.SetGlobalConfig(previous) })
	t.Setenv("PROVIDER_COPY_KEY", "resolved-test-value")
	path := withWebConfigTestSession(t, `providers:
  default_provider: primary
  items:
    primary:
      enabled: true
      protocol: openai
      headers: {Authorization: bearer, X-Test: custom}
      api_key: ${PROVIDER_COPY_KEY}
      api_keys: [one, two]
      api_key_ref: ref
      auth_ref: login
      auth_mode: api_key
      account_auth_ref: balance
      account: {balance_text: cached}
      model_capabilities: {model: {reasoning_model: true}}
      proxy: {enabled: true, http: 'http://proxy.example'}
      future_option: {values: [1, 2]}
`)
	for _, include := range []bool{false, true} {
		target := "secondary"
		if include {
			target = "shared"
		}
		rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersCopy, map[string]any{
			"source": "primary", "target": " " + target + " ", "include_auth": include,
		})
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "key") || strings.Contains(rec.Body.String(), "resolved-test-value") {
			t.Fatalf("copy status=%d body=%s", rec.Code, rec.Body.String())
		}
		if _, ok := chatWebSession().Config.Providers.Items[target]; !ok {
			t.Fatal("session not refreshed")
		}
	}
	raw := readCommandsTestFile(t, path)
	var config struct {
		Providers struct {
			Default string                    `yaml:"default_provider"`
			Items   map[string]map[string]any `yaml:"items"`
		} `yaml:"providers"`
	}
	if err := yaml.Unmarshal([]byte(raw), &config); err != nil {
		t.Fatal(err)
	}
	items := config.Providers.Items
	want := items["primary"]
	if config.Providers.Default != "primary" || want["account"] == nil || want["api_key"] != "${PROVIDER_COPY_KEY}" {
		t.Fatal("original or default changed")
	}
	delete(want, "account")
	if !reflect.DeepEqual(want, items["shared"]) {
		t.Error("copy with authentication did not preserve raw configuration")
	}
	for _, field := range []string{"api_key", "api_keys", "api_key_ref", "auth_mode", "auth_ref", "account_auth_ref"} {
		delete(want, field)
	}
	delete(want["headers"].(map[string]any), "Authorization")
	if !reflect.DeepEqual(want, items["secondary"]) {
		t.Error("default copy should exclude authentication and cached account")
	}
}

func TestWebProviderCopyRejectsInvalidRequests(t *testing.T) {
	previous := agentconfig.GetGlobalConfig()
	t.Cleanup(func() { agentconfig.SetGlobalConfig(previous) })
	path := withWebConfigTestSession(t, webConfigTestYAML)
	for _, test := range []struct {
		source, target string
		code           int
	}{
		{"alpha", " ", 400}, {"", "new", 400}, {"missing", "new", 404},
		{"alpha", "alpha", 409}, {"alpha", " BETA ", 409}, {"alpha", "beta", 409},
	} {
		rec := postConfigJSON(t, HandleChatWebAPIConfigProvidersCopy, map[string]string{"source": test.source, "target": test.target})
		if rec.Code != test.code {
			t.Errorf("%+v: got %d", test, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	HandleChatWebAPIConfigProvidersCopy(rec, httptest.NewRequest(http.MethodGet, ChatWebAPIConfigProvidersCopyPath, nil))
	if rec.Code != http.StatusMethodNotAllowed || readCommandsTestFile(t, path) != webConfigTestYAML {
		t.Fatal("invalid request accepted or modified the configuration")
	}
}
