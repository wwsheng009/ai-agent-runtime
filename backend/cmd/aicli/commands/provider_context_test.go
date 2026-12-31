package commands

import (
	"strings"
	"testing"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/buildinfo"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

func TestDiagnosticTargetMatchesHeadlessStartup(t *testing.T) {
	isolateWorkspacePrefsForTest(t)
	cfg := &config.Config{}
	type selection struct {
		provider, requested, model  string
		providerSource, modelSource chatPreferenceSource
	}
	check := func(name, provider, model string, want *selection) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			target, details, diagErr := resolveDiagnosticTarget(cfg, provider, model)
			startup, _, execErr := prepareChatRuntimeState(cfg, &chatCommandOptions{
				ProviderFlag: provider, ModelFlag: model, Headless: true, NoInteractive: true,
			}, nil)
			if want == nil {
				if diagErr == nil || execErr == nil || target != nil || startup != nil {
					t.Fatalf("expected both to reject: doctor=%v exec=%v", diagErr, execErr)
				}
				return
			}
			if diagErr != nil || execErr != nil {
				t.Fatalf("doctor=%v exec=%v", diagErr, execErr)
			}
			if target.ProviderName != want.provider || target.RequestedModel != want.requested || target.Model != want.model ||
				details["provider_source"] != want.providerSource || details["model_source"] != want.modelSource {
				t.Fatalf("unexpected diagnostic target: %v", details)
			}
			if startup.providerName != want.provider || startup.requestedModel != want.requested || startup.modelName != want.model ||
				startup.providerSource != want.providerSource || startup.modelSource != want.modelSource {
				t.Fatalf("exec: %s (%s) %s -> %s (%s)", startup.providerName, startup.providerSource,
					startup.requestedModel, startup.modelName, startup.modelSource)
			}
		})
	}

	check("empty", "", "", nil)
	cfg.Providers.Items = map[string]config.Provider{
		"alpha": {Enabled: true, Protocol: "openai"},
	}
	check("no model selected", "alpha", "", nil)
	cfg.Providers.Items["alpha"] = config.Provider{Enabled: true, Protocol: "openai", DefaultModel: "alpha-default"}
	check("single without default", "", "", nil)
	cfg.Providers.Items["beta"] = config.Provider{
		Enabled: true, Protocol: "openai", DefaultModel: "beta-default",
		ModelMappings: map[string]string{"alias": "wire", "wire": "double-mapped"},
	}
	check("multiple without default", "", "", nil)
	cfg.Providers.DefaultProvider = "beta"
	check("provider default", "", "", &selection{"beta", "beta-default", "beta-default", "default", "default"})
	cfg.AICLI = &config.AICLIConfig{Chat: &config.AICLIChatConfig{DefaultProvider: "alpha", DefaultModel: "global"}}
	check("chat preference", "", "", &selection{"alpha", "global", "global", "config", "config"})
	if err := config.SaveWorkspaceChatPreferences(config.AICLIChatPreferenceUpdate{
		DefaultProvider: stringValuePtr("beta"), DefaultModel: stringValuePtr("alias"),
	}); err != nil {
		t.Fatal(err)
	}
	check("workspace alias", "", "", &selection{"beta", "alias", "wire", "workspace", "workspace"})
	check("different provider", "alpha", "", &selection{"alpha", "global", "global", "flag", "config"})
	check("explicit alias", "beta", "alias", &selection{"beta", "alias", "wire", "flag", "flag"})
	cfg.Providers.Items["disabled"] = config.Provider{DefaultModel: "off"}
	check("disabled", "disabled", "", nil)
	check("unknown", "missing", "", nil)
}

func TestResolveProviderExecutionContext(t *testing.T) {
	cfg := &config.Config{
		Providers: config.ProvidersConfig{
			DefaultProvider: "alpha",
			Headers: map[string]string{
				"X-Global": "global-value",
				"X-Shared": "global-value",
			},
			Items: map[string]config.Provider{
				"alpha": {
					Enabled:      true,
					Protocol:     "openai",
					DefaultModel: "gpt-4.1",
					ModelMappings: map[string]string{
						"gpt-5-mini": "gpt-5.2-mini",
					},
					Headers: map[string]string{
						"x-shared": "provider-value",
					},
				},
				"beta": {
					Enabled:      false,
					Protocol:     "codex",
					DefaultModel: "gpt-5",
				},
			},
		},
	}

	resolved, details, err := resolveProviderExecutionContext(cfg, "", "")
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if resolved.ProviderName != "alpha" || resolved.Model != "gpt-4.1" || resolved.Adapter == nil {
		t.Fatalf("unexpected resolved context: %+v", resolved)
	}
	if details["provider"] != "alpha" || details["model"] != "gpt-4.1" {
		t.Fatalf("unexpected details: %+v", details)
	}
	if resolved.Provider.Headers["X-Global"] != "global-value" || resolved.Provider.Headers["X-Shared"] != "provider-value" {
		t.Fatalf("unexpected effective headers: %+v", resolved.Provider.Headers)
	}
	chatHeaders := adapterAdapterConfig(&ChatSession{Config: cfg, Provider: cfg.Providers.Items["alpha"]}).Headers
	if chatHeaders["X-Global"] != "global-value" || chatHeaders["X-Shared"] != "provider-value" {
		t.Fatalf("unexpected chat request headers: %+v", chatHeaders)
	}

	resolved, details, err = resolveProviderExecutionContext(cfg, "alpha", "gpt-5-mini")
	if err != nil {
		t.Fatalf("expected mapped model to resolve, got %v", err)
	}
	if resolved.Model != "gpt-5.2-mini" || !resolved.ModelMapped || resolved.RequestedModel != "gpt-5-mini" {
		t.Fatalf("unexpected mapped context: %+v", resolved)
	}
	if details["mapped_model"] != "gpt-5.2-mini" {
		t.Fatalf("unexpected mapping details: %+v", details)
	}

	_, details, err = resolveProviderExecutionContext(cfg, "missing", "")
	if err == nil {
		t.Fatal("expected missing provider error")
	}
	if details["provider"] != "missing" {
		t.Fatalf("unexpected missing provider details: %+v", details)
	}

	_, _, err = resolveProviderExecutionContext(cfg, "beta", "")
	if err == nil {
		t.Fatal("expected disabled provider error")
	}
}

func TestEffectiveChatProviderHeaders_UserAgentOverridesDefaultInBuildHeaders(t *testing.T) {
	cfg := &config.Config{
		Providers: config.ProvidersConfig{
			Headers: map[string]string{
				"User-Agent": "global-config-ua/1.0",
			},
			Items: map[string]config.Provider{
				"alpha": {
					Enabled:  true,
					Protocol: "openai",
					Headers: map[string]string{
						"user-agent": "provider-config-ua/2.0",
					},
				},
			},
		},
	}

	session := &ChatSession{
		Config:   cfg,
		Provider: cfg.Providers.Items["alpha"],
	}
	effective := effectiveChatProviderHeaders(session)
	if got := effective["User-Agent"]; got != "provider-config-ua/2.0" {
		// EffectiveProviderHeaders canonicalizes keys, so either form is fine.
		if got == "" {
			for k, v := range effective {
				if strings.EqualFold(k, "User-Agent") {
					got = v
					break
				}
			}
		}
		if got != "provider-config-ua/2.0" {
			t.Fatalf("effective User-Agent = %q, want provider-config-ua/2.0 (headers=%+v)", got, effective)
		}
	}

	built := adapter.GetAdapterOrDefault("openai").BuildHeaders(adapter.AdapterConfig{
		APIKey:  "k",
		Headers: effective,
	})
	got := ""
	for k, v := range built {
		if strings.EqualFold(k, "User-Agent") {
			got = v
			break
		}
	}
	if got != "provider-config-ua/2.0" {
		t.Fatalf("BuildHeaders User-Agent = %q, want provider-config-ua/2.0 (default would be %q)", got, buildinfo.UserAgent())
	}
}

func TestEffectiveChatProviderHeaders_MissingUserAgentFallsBackToDefault(t *testing.T) {
	cfg := &config.Config{
		Providers: config.ProvidersConfig{
			Headers: map[string]string{
				"X-Global": "only-this",
			},
			Items: map[string]config.Provider{
				"alpha": {
					Enabled:  true,
					Protocol: "openai",
				},
			},
		},
	}
	session := &ChatSession{
		Config:   cfg,
		Provider: cfg.Providers.Items["alpha"],
	}
	built := adapter.GetAdapterOrDefault("openai").BuildHeaders(adapter.AdapterConfig{
		APIKey:  "k",
		Headers: effectiveChatProviderHeaders(session),
	})
	got := ""
	for k, v := range built {
		if strings.EqualFold(k, "User-Agent") {
			got = v
			break
		}
	}
	if got != buildinfo.UserAgent() {
		t.Fatalf("User-Agent = %q, want default %q", got, buildinfo.UserAgent())
	}
}

func TestEffectiveChatProviderHeaders_ResolvesSessionTemplates(t *testing.T) {
	runtimeSession := runtimechat.NewSession("user-42")
	runtimeSession.ID = "sess_live_1"
	runtimeSession.SetContext(agentcontrol.SessionContextParentSessionID, "parent_sess_7")

	cfg := &config.Config{
		Providers: config.ProvidersConfig{
			Headers: map[string]string{
				"x-opencode-session":  "{session_id}",
				"x-opencode-request":  "{user_id}",
				"x-opencode-client":   "{client}",
				"x-opencode-provider": "{provider}",
				"x-opencode-model":    "{model}",
				"x-parent-session-id": "{parent_session_id}",
				"X-Literal":           "{not_a_placeholder}",
			},
			Items: map[string]config.Provider{
				"opencode.ai": {
					Enabled:  true,
					Protocol: "openai",
					Headers: map[string]string{
						"x-opencode-project": "{project_id}",
					},
				},
			},
		},
	}
	session := &ChatSession{
		Config:         cfg,
		Provider:       cfg.Providers.Items["opencode.ai"],
		ProviderName:   "opencode.ai",
		Model:          "deepseek-v4-flash",
		SessionUserID:  "user-42",
		RuntimeSession: runtimeSession,
	}
	effective := effectiveChatProviderHeaders(session)
	assertHeader := func(key, want string) {
		t.Helper()
		got := ""
		for k, v := range effective {
			if strings.EqualFold(k, key) {
				got = v
				break
			}
		}
		if got != want {
			t.Fatalf("header %s = %q, want %q (all=%+v)", key, got, want, effective)
		}
	}
	assertHeader("x-opencode-session", "sess_live_1")
	assertHeader("x-opencode-project", headerTemplateProjectID())
	assertHeader("x-opencode-request", "user-42")
	assertHeader("x-opencode-client", buildinfo.Originator())
	assertHeader("x-opencode-provider", "opencode.ai")
	assertHeader("x-opencode-model", "deepseek-v4-flash")
	assertHeader("x-parent-session-id", "parent_sess_7")
	assertHeader("X-Literal", "{not_a_placeholder}")
}

func TestEffectiveChatProviderHeaders_TemplateFallsBackEmptyWithoutSession(t *testing.T) {
	cfg := &config.Config{
		Providers: config.ProvidersConfig{
			Headers: map[string]string{
				"x-opencode-session": "id={session_id}",
			},
			Items: map[string]config.Provider{
				"alpha": {
					Enabled:  true,
					Protocol: "openai",
				},
			},
		},
	}
	session := &ChatSession{
		Config:       cfg,
		Provider:     cfg.Providers.Items["alpha"],
		ProviderName: "alpha",
		Model:        "gpt-4.1",
	}
	effective := effectiveChatProviderHeaders(session)
	got := ""
	for k, v := range effective {
		if strings.EqualFold(k, "x-opencode-session") {
			got = v
			break
		}
	}
	if got != "id=" {
		t.Fatalf("x-opencode-session = %q, want %q", got, "id=")
	}
}
