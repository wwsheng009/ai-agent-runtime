package modelrouting

import (
	"testing"

	"github.com/stretchr/testify/require"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func newRuntimeCatalogForTest(t *testing.T, providerName string, cfg *llm.ProviderConfig) RuntimeCatalog {
	t.Helper()
	cfg.Name = providerName
	provider, err := llm.NewProvider(cfg)
	require.NoError(t, err)
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: providerName,
		DefaultModel:    cfg.DefaultModel,
	})
	require.NoError(t, runtime.RegisterProvider(providerName, provider))
	return NewRuntimeCatalog(runtime)
}

func TestRuntimeCatalogSupportsModelUsesVerifiedSupportedList(t *testing.T) {
	catalog := newRuntimeCatalogForTest(t, "acct-provider", &llm.ProviderConfig{
		Type:            "openai",
		BaseURL:         "https://example.invalid",
		APIKey:          "test",
		DefaultModel:    "verified-model",
		SupportedModels: []string{"verified-model"},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"verified-model":   {MaxContextTokens: 128000},
			"recommended-only": {MaxContextTokens: 128000},
		},
	})

	supported, known := catalog.SupportsModel("acct-provider", "verified-model")
	require.True(t, known)
	require.True(t, supported)

	// A capability card outside the provider's verified supported_models list
	// must not be reported as available.
	supported, known = catalog.SupportsModel("acct-provider", "recommended-only")
	require.True(t, known)
	require.False(t, supported)
}

func TestRuntimeCatalogSupportsModelFallsBackToCapabilitiesWithoutList(t *testing.T) {
	catalog := newRuntimeCatalogForTest(t, "card-provider", &llm.ProviderConfig{
		Type:         "openai",
		BaseURL:      "https://example.invalid",
		APIKey:       "test",
		DefaultModel: "card-model",
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"card-model": {MaxContextTokens: 128000},
		},
	})
	supported, known := catalog.SupportsModel("card-provider", "card-model")
	require.True(t, known)
	require.True(t, supported)
}

func TestCatalogsDoNotRouteWildcardAsModel(t *testing.T) {
	p := agentconfig.Provider{Enabled: true, SupportedModels: []string{"*", "real"},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"*": {MaxContextTokens: 128000}}}
	cfg := &agentconfig.Config{}
	cfg.Providers.Items = map[string]agentconfig.Provider{"p": p}
	static := NewConfigCatalog(cfg)
	require.Empty(t, static.ResolveProviderName("*"))
	require.Equal(t, p.SupportedModels, static.ProviderBriefs()[0].Supported)
	runtime := newRuntimeCatalogForTest(t, "p", &llm.ProviderConfig{
		Type: "openai", SupportedModels: p.SupportedModels, ModelCapabilities: p.ModelCapabilities,
	})
	for _, catalog := range []ProviderCatalog{static, runtime} {
		for model, want := range map[string]bool{"*": false, "real": true} {
			supported, known := catalog.SupportsModel("p", model)
			require.True(t, known)
			require.Equal(t, want, supported)
		}
	}
}

func TestCatalogsCheckVerifiedListAgainstMappedModel(t *testing.T) {
	const provider = "acct-provider"
	for _, tc := range []struct {
		name     string
		model    string
		mappings map[string]string
		want     bool
	}{
		{"card outside list", "card-only", nil, false},
		{"listed without card", "verified", nil, true},
		{"unlisted alias to listed target", "friendly", map[string]string{"friendly": "verified"}, true},
		{"listed alias to unlisted target", "listed-alias", map[string]string{"listed-alias": "card-only"}, false},
		{"wildcard to listed target", "other", map[string]string{"*": "verified"}, true},
		{"wildcard redirects listed model", "verified", map[string]string{"*": "card-only"}, false},
		{"exact beats wildcard", "friendly", map[string]string{"friendly": "card-only", "*": "verified"}, false},
		{"default mapped only once", "", map[string]string{"friendly": "verified", "*": "card-only"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := agentconfig.Provider{
				Enabled:         true,
				DefaultModel:    "friendly",
				SupportedModels: []string{" Verified ", "listed-alias"},
				ModelMappings:   tc.mappings,
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
					"card-only": {MaxContextTokens: 128000},
				},
			}
			cfg := &agentconfig.Config{}
			cfg.Providers.Items = map[string]agentconfig.Provider{provider: account}
			runtime := newRuntimeCatalogForTest(t, provider, &llm.ProviderConfig{
				Type:              "openai",
				BaseURL:           "https://example.invalid",
				DefaultModel:      account.DefaultModel,
				SupportedModels:   account.SupportedModels,
				ModelMappings:     account.ModelMappings,
				ModelCapabilities: account.ModelCapabilities,
			})
			for name, catalog := range map[string]ProviderCatalog{"config": NewConfigCatalog(cfg), "runtime": runtime} {
				supported, known := catalog.SupportsModel(provider, tc.model)
				require.True(t, known, name)
				require.Equal(t, tc.want, supported, name)
				if tc.model == "" {
					// finalizeDecision fills the default before validating it.
					model := catalog.DefaultModel(provider)
					require.NotEmpty(t, model, name)
					supported, known = catalog.SupportsModel(provider, model)
					require.True(t, known, name)
					require.Equal(t, tc.want, supported, name)
				}
			}
		})
	}
}

func TestCatalogsPreferRequestedModelCapabilityBeforeMappedTarget(t *testing.T) {
	const provider = "acct-provider"
	for _, tc := range []struct {
		name string
		list []string
	}{
		{"verified", []string{"canonical"}},
		{"cards only", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := agentconfig.Provider{
				Enabled: true, DefaultModel: "friendly", SupportedModels: tc.list,
				ModelMappings: map[string]string{"friendly": "canonical", "other": "canonical"},
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
					"friendly":  {ReasoningModel: true, ReasoningEfforts: []string{"low"}},
					"canonical": {ReasoningModel: true, ReasoningEfforts: []string{"high"}},
				},
			}
			cfg := &agentconfig.Config{}
			cfg.Providers.Items = map[string]agentconfig.Provider{provider: account}
			runtime := newRuntimeCatalogForTest(t, provider, &llm.ProviderConfig{
				Type: "openai", BaseURL: "https://example.invalid", DefaultModel: account.DefaultModel,
				ModelMappings: account.ModelMappings, SupportedModels: account.SupportedModels,
				ModelCapabilities: account.ModelCapabilities,
			})
			for name, catalog := range map[string]ProviderCatalog{"runtime": runtime, "config": NewConfigCatalog(cfg)} {
				for _, model := range []string{"friendly", catalog.DefaultModel(provider)} {
					supported, known := catalog.SupportsReasoningEffort(provider, model, "low")
					require.True(t, known && supported, "%s: %s must use the requested card", name, model)
					supported, known = catalog.SupportsReasoningEffort(provider, model, "high")
					require.True(t, known && !supported, name)
				}
				supported, known := catalog.SupportsReasoningEffort(provider, "other", "high")
				require.True(t, known && supported, "%s: missing alias card must fall back to target", name)
			}
		})
	}
}

func TestResolveFlagsModelOutsideVerifiedSupportedList(t *testing.T) {
	catalog := newRuntimeCatalogForTest(t, "acct-provider", &llm.ProviderConfig{
		Type:            "openai",
		BaseURL:         "https://example.invalid",
		APIKey:          "test",
		DefaultModel:    "verified-model",
		SupportedModels: []string{"verified-model"},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"verified-model":   {MaxContextTokens: 128000},
			"recommended-only": {MaxContextTokens: 128000},
		},
	})
	cfg := enabledRoutingConfig(map[string]agentconfig.AICLISubagentRouteProfile{
		DifficultyNormal: {Provider: "acct-provider", Model: "recommended-only"},
	})
	decision, err := (Resolver{Config: cfg, Catalog: catalog}).Resolve(
		ParentDefaults{Provider: "acct-provider", Model: "verified-model", ReasoningEffort: "low"},
		TaskHint{Difficulty: DifficultyNormal},
	)
	require.NoError(t, err)
	require.Equal(t, "acct-provider", decision.Provider)
	require.Equal(t, "verified-model", decision.Model)
	require.Contains(t, decision.Warnings, "model_unsupported")
	require.Contains(t, decision.Warnings, "model_fallback_parent")
	require.Equal(t, SourceFallback, decision.Source)
}
