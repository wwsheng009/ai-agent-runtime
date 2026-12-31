package commands

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func writeConfigTUITestConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `
server:
  name: test
  host: 127.0.0.1
  port: 8080
providers:
  default_provider: alpha
  items:
    alpha:
      enabled: true
      protocol: openai
      base_url: https://alpha.example.com
      api_path: /v1/chat/completions
      default_model: gpt-alpha
      api_key_ref: alpha-ref
      supported_models:
        - gpt-alpha
    beta:
      enabled: false
      protocol: anthropic
      base_url: https://beta.example.com
      default_model: claude-beta
provider_groups:
  - name: default
    strategy: round_robin
    providers:
      - name: alpha
        weight: 1
aicli:
  chat:
    default_provider: alpha
    default_model: gpt-alpha
    reasoning_effort: medium
    stream: true
`
	if err := os.WriteFile(path, []byte(strings.TrimSpace(raw)+"\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("InitGlobalConfig: %v", err)
	}
	return cfg, path
}

func TestConfigTUI_ProviderToggleAndSetDefault(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"2", // providers
		"2", // beta detail
		"e", // enable beta
		"d", // set beta default
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if !loaded.Providers.Items["beta"].Enabled {
		t.Fatal("expected beta to be enabled")
	}
	if loaded.Providers.DefaultProvider != "beta" {
		t.Fatalf("expected beta default provider, got %q", loaded.Providers.DefaultProvider)
	}
}

func TestConfigTUI_DefaultRouting(t *testing.T) {
	tests := []struct {
		name string
		opts configTUIOptions
		want bool
	}{
		{
			name: "plain text config defaults to tui",
			opts: configTUIOptions{OutputFormat: "text"},
			want: true,
		},
		{
			name: "explicit tui still enters tui",
			opts: configTUIOptions{ExplicitTUI: true, OutputFormat: "text"},
			want: true,
		},
		{
			name: "no tui keeps summary",
			opts: configTUIOptions{NoTUI: true, OutputFormat: "text"},
		},
		{
			name: "provider flag keeps detail output",
			opts: configTUIOptions{ProviderFlag: "alpha", OutputFormat: "text"},
		},
		{
			name: "groups flag keeps groups output",
			opts: configTUIOptions{ShowGroups: true, OutputFormat: "text"},
		},
		{
			name: "models flag keeps models output",
			opts: configTUIOptions{ShowModels: true, OutputFormat: "text"},
		},
		{
			name: "json keeps non-interactive output",
			opts: configTUIOptions{OutputFormat: "json"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRunConfigTUI(tt.opts); got != tt.want {
				t.Fatalf("shouldRunConfigTUI() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfigTUI_EditProviderCommonFields(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"2",                         // providers
		"1",                         // alpha detail
		"m",                         // modify
		"3",                         // protocol codex-apikey
		"https://codex.example.com", // base url
		"/responses",                // api path
		"/models",                   // models path
		"gpt-5.4",                   // default model
		"codex-ref",                 // api key ref
		"256000",                    // max tokens
		"false",                     // enabled
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	provider := loaded.Providers.Items["alpha"]
	if provider.GetProtocol() != "codex" || provider.BaseURL != "https://codex.example.com" || provider.APIPath != "/responses" {
		t.Fatalf("unexpected provider endpoint fields: %+v", provider)
	}
	if provider.DefaultModel != "gpt-5.4" || provider.APIKeyRef != "codex-ref" || provider.GetMaxTokensLimit() != 256000 || provider.Enabled {
		t.Fatalf("unexpected provider edited fields: %+v", provider)
	}
	if provider.AuthMode != "api_key" {
		t.Fatalf("expected protocol selection to sync auth_mode=api_key, got %q", provider.AuthMode)
	}
}

func TestConfigTUI_LoginProviderUsesProviderLoginTemplates(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	chatIsInteractiveTerminal = func() bool { return true }
	t.Cleanup(func() { chatIsInteractiveTerminal = oldInteractive })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			t.Errorf("unexpected POST after default answer: %s", r.URL.Path)
		}
		if r.URL.Path != "/v1/models" {
			// Allow best-effort site-detect probes without failing the models-focused test.
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Fatalf("unexpected Authorization header: %q", got)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4.1-mini"},{"id":"gpt-5"}]}`))
	}))
	defer server.Close()

	dir := t.TempDir()
	setTestUserProfileDir(t, dir)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("providers:\n  items: {}\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("InitGlobalConfig: %v", err)
	}
	input := strings.NewReader(strings.Join([]string{
		"2",        // providers
		"a",        // login/new provider
		"true",     // set default
		"2",        // 新建方式：完全自定义（跳过 preset 模板）
		"gamma",    // provider name
		"2",        // protocol openai
		server.URL, // base url
		"test-key", // api key
		"",         // Enter skips potentially billable probes
		"b",        // back providers
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "可能产生费用") || !strings.Contains(output.String(), "已跳过协议探测") {
		t.Fatalf("missing confirmation or skip feedback: %s", output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	provider := loaded.Providers.Items["gamma"]
	if provider.GetProtocol() != "openai" || provider.BaseURL != server.URL || provider.APIKeyRef != "gamma" {
		t.Fatalf("unexpected provider created by login: %+v", provider)
	}
	if provider.DefaultModel != "gpt-4.1-mini" || len(provider.SupportedModels) != 2 {
		t.Fatalf("expected models from login validation, got %+v", provider)
	}
	if loaded.Providers.DefaultProvider != "gamma" {
		t.Fatalf("expected TUI login to set default provider, got %q", loaded.Providers.DefaultProvider)
	}
	if _, err := config.LoadProviderAuthSecretFromPath(testAuthStorePath(dir), "gamma", config.AuthKeyTypeAPIKey); err != nil {
		t.Fatalf("expected auth store secret: %v", err)
	}
}

func TestConfigTUI_AdvancedEditProviderUpdatesOneField(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"2", // providers
		"1", // alpha detail
		"a", // advanced edit
		"2", // base_url
		"https://new.example.com",
		"b",
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	provider := loaded.Providers.Items["alpha"]
	if provider.BaseURL != "https://new.example.com" {
		t.Fatalf("expected base_url update, got %+v", provider)
	}
	if provider.APIPath != "/v1/chat/completions" || provider.DefaultModel != "gpt-alpha" {
		t.Fatalf("unexpected unrelated field change: %+v", provider)
	}
}

func TestConfigTUI_AdvancedEditProviderProtocolSyncsAuthMode(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"2", // providers
		"1", // alpha detail
		"a", // advanced edit
		"1", // protocol
		"6", // codex-oauth
		"b",
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	provider := loaded.Providers.Items["alpha"]
	if provider.GetProtocol() != "codex" || provider.AuthMode != "oauth" {
		t.Fatalf("expected codex-oauth selection to sync protocol/auth_mode, got %+v", provider)
	}
	if provider.APIKeyRef != "" {
		t.Fatalf("expected codex-oauth selection to clear api_key_ref, got %+v", provider)
	}
}

func TestConfigTUI_EditProviderSetDefaultFalseDoesNotRewrite(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config before: %v", err)
	}
	input := strings.NewReader(strings.Join([]string{
		"2",     // providers
		"2",     // beta detail
		"m",     // modify
		"",      // protocol
		"",      // base url
		"",      // api path
		"",      // models path
		"",      // default model
		"",      // api key ref
		"",      // max tokens
		"",      // enabled
		"false", // set default should be ignored
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config after: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("expected no rewrite when set-default=false is the only input\nbefore:\n%s\n\nafter:\n%s", string(before), string(after))
	}
}

func TestConfigTUI_ChatPreferences(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"3",      // chat prefs
		"p", "2", // provider beta
		"m", "claude-beta",
		"r", "high",
		"s", "false",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if loaded.AICLI == nil || loaded.AICLI.Chat == nil {
		t.Fatal("expected aicli.chat config")
	}
	chat := loaded.AICLI.Chat
	if chat.DefaultProvider != "beta" || chat.DefaultModel != "claude-beta" || chat.ReasoningEffort != "high" {
		t.Fatalf("unexpected chat prefs: %+v", chat)
	}
	if chat.Stream == nil || *chat.Stream {
		t.Fatalf("expected stream=false, got %v", chat.Stream)
	}
}
func TestConfigTUI_ProviderProxySet(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"2", // providers
		"1", // alpha detail
		"p", // proxy menu
		"1", // set http
		"http://127.0.0.1:7890",
		"2", // set https
		"https://user:pass@proxy.example.com:8443",
		"3", // set no_proxy
		"localhost,127.0.0.1",
		"b", // back to provider detail
		"b", // back to providers
		"b", // back to main
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	proxy := loaded.Providers.Items["alpha"].Proxy
	if proxy == nil {
		t.Fatalf("expected alpha proxy, got nil\noutput:\n%s", output.String())
	}
	if proxy.HTTP != "http://127.0.0.1:7890" {
		t.Fatalf("unexpected http: %q", proxy.HTTP)
	}
	if proxy.HTTPS != "https://user:pass@proxy.example.com:8443" {
		t.Fatalf("unexpected https: %q", proxy.HTTPS)
	}
	if proxy.NoProxy != "localhost,127.0.0.1" {
		t.Fatalf("unexpected no_proxy: %q", proxy.NoProxy)
	}
	if !proxy.Enabled {
		t.Fatal("expected new proxy enabled by default")
	}
	if !strings.Contains(output.String(), "已保存 HTTP 代理") {
		t.Fatalf("expected save notice in output:\n%s", output.String())
	}
}

func TestConfigTUI_ProviderProxyDisableKeepsFields(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	httpURL := "http://127.0.0.1:7890"
	if _, err := config.SetProviderProxyConfig(path, "alpha", config.ProviderProxyUpdate{HTTP: &httpURL}); err != nil {
		t.Fatalf("seed proxy: %v", err)
	}
	cfg, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload seeded config: %v", err)
	}
	input := strings.NewReader(strings.Join([]string{
		"2", // providers
		"1", // alpha detail
		"p", // proxy menu
		"4", // enabled
		"false",
		"b",
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	proxy := loaded.Providers.Items["alpha"].Proxy
	if proxy == nil {
		t.Fatalf("expected alpha proxy to remain\noutput:\n%s", output.String())
	}
	if proxy.HTTP != httpURL {
		t.Fatalf("expected http preserved, got %q", proxy.HTTP)
	}
	if proxy.Enabled {
		t.Fatal("expected proxy disabled")
	}
}

func TestConfigTUI_ProviderProxyRemove(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	httpURL := "http://127.0.0.1:7890"
	if _, err := config.SetProviderProxyConfig(path, "alpha", config.ProviderProxyUpdate{HTTP: &httpURL}); err != nil {
		t.Fatalf("seed proxy: %v", err)
	}
	cfg, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload seeded config: %v", err)
	}
	input := strings.NewReader(strings.Join([]string{
		"2", // providers
		"1", // alpha detail
		"p", // proxy menu
		"r", // remove proxy
		"y", // confirm
		"b",
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if loaded.Providers.Items["alpha"].Proxy != nil {
		t.Fatalf("expected alpha proxy removed, got %+v\noutput:\n%s", loaded.Providers.Items["alpha"].Proxy, output.String())
	}
	if !strings.Contains(output.String(), "已删除 proxy: alpha") {
		t.Fatalf("expected removal notice in output:\n%s", output.String())
	}
}

func TestConfigTUI_ProviderProxyInvalidURLShowsError(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"2", // providers
		"1", // alpha detail
		"p", // proxy menu
		"1", // set http
		"ftp://not-allowed",
		"b",
		"b",
		"b",
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "unsupported proxy url scheme") {
		t.Fatalf("expected validation error in output:\n%s", output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if loaded.Providers.Items["alpha"].Proxy != nil {
		t.Fatalf("expected no proxy persisted, got %+v", loaded.Providers.Items["alpha"].Proxy)
	}
}
func TestConfigTUI_GlobalProxySet(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"5", // global proxy
		"1", // set http
		"http://127.0.0.1:7890",
		"2", // set https
		"https://proxy.example.com:8443",
		"3", // set no_proxy
		"localhost,127.0.0.1",
		"b", // back to main
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	proxy := loaded.Providers.Proxy
	if proxy.HTTP != "http://127.0.0.1:7890" {
		t.Fatalf("unexpected http: %q", proxy.HTTP)
	}
	if proxy.HTTPS != "https://proxy.example.com:8443" {
		t.Fatalf("unexpected https: %q", proxy.HTTPS)
	}
	if proxy.NoProxy != "localhost,127.0.0.1" {
		t.Fatalf("unexpected no_proxy: %q", proxy.NoProxy)
	}
	if !proxy.Enabled {
		t.Fatal("expected new global proxy enabled by default")
	}
	if !strings.Contains(output.String(), "全局代理") {
		t.Fatalf("expected global proxy menu output:\n%s", output.String())
	}
}

func TestConfigTUI_GlobalProxyRemove(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	httpURL := "http://127.0.0.1:7890"
	if _, err := config.SetGlobalProxyConfig(path, config.GlobalProxyUpdate{HTTP: &httpURL}); err != nil {
		t.Fatalf("seed global proxy: %v", err)
	}
	cfg, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload seeded config: %v", err)
	}
	input := strings.NewReader(strings.Join([]string{
		"5", // global proxy
		"r", // remove
		"y", // confirm
		"b", // back to main
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if !loaded.Providers.Proxy.IsEmpty() {
		t.Fatalf("expected global proxy removed, got %+v", loaded.Providers.Proxy)
	}
	if !strings.Contains(output.String(), "已删除全局 proxy") {
		t.Fatalf("expected removal notice in output:\n%s", output.String())
	}
}

func TestConfigTUI_GlobalProxyInvalidURLShowsError(t *testing.T) {
	cfg, path := writeConfigTUITestConfig(t)
	input := strings.NewReader(strings.Join([]string{
		"5", // global proxy
		"1", // set http
		"ftp://proxy.example.com:21",
		"1",                     // set http again after the error
		"http://127.0.0.1:7890", // valid replacement
		"b",                     // back to main
		"q",
		"",
	}, "\n"))
	var output bytes.Buffer

	if err := runConfigTUI(input, &output, cfg); err != nil {
		t.Fatalf("runConfigTUI: %v\noutput:\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "unsupported proxy url scheme") {
		t.Fatalf("expected proxy scheme error notice in output:\n%s", output.String())
	}
	loaded, err := config.InitGlobalConfig(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if loaded.Providers.Proxy.HTTP != "http://127.0.0.1:7890" {
		t.Fatalf("invalid URL must not be persisted, got %+v", loaded.Providers.Proxy)
	}
}
