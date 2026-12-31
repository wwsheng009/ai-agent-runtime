package llm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

type capabilityProvider struct {
	name         string
	capabilities map[string]agentconfig.ModelCapabilitySpec
}

func (p *capabilityProvider) Name() string { return p.name }

func (p *capabilityProvider) Call(ctx context.Context, req *LLMRequest) (*LLMResponse, error) {
	return &LLMResponse{Content: "ok", Model: req.Model}, nil
}

func (p *capabilityProvider) Stream(ctx context.Context, req *LLMRequest) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk, 1)
	ch <- StreamChunk{Type: EventTypeDone, Done: true}
	close(ch)
	return ch, nil
}

func (p *capabilityProvider) CountTokens(text string) int { return len(text) }

func (p *capabilityProvider) GetCapabilities() *ModelCapabilities {
	return &ModelCapabilities{SupportsStreaming: true}
}

func (p *capabilityProvider) CheckHealth(ctx context.Context) error { return nil }

func (p *capabilityProvider) ResolveModelCapability(requestedModel string) (string, agentconfig.ModelCapabilitySpec, bool) {
	capability, ok := ResolveModelCapabilitySpec(requestedModel, p.capabilities)
	return requestedModel, capability, ok
}

func TestResolveModelCapabilitySpecPrefersExactMatch(t *testing.T) {
	capability, ok := ResolveModelCapabilitySpec("gpt-5", map[string]agentconfig.ModelCapabilitySpec{
		"*":     {MaxContextTokens: 100000},
		"gpt-5": {MaxContextTokens: 272000},
	})
	require.True(t, ok)
	require.Equal(t, 272000, capability.MaxContextTokens)
}

func TestResolveModelCapabilitySpecFallsBackToWildcard(t *testing.T) {
	capability, ok := ResolveModelCapabilitySpec("gpt-5-mini", map[string]agentconfig.ModelCapabilitySpec{
		"*": {MaxContextTokens: 128000},
	})
	require.True(t, ok)
	require.Equal(t, 128000, capability.MaxContextTokens)
}

func TestGatewayCodexCompactSessionFollowsRequestedModel(t *testing.T) {
	for _, test := range []struct {
		name, alias, wildcard, target string
	}{
		{"isolate alias", agentconfig.CompactSessionNew, agentconfig.CompactSessionCodex, ""},
		{"reuse alias", agentconfig.CompactSessionCodex, agentconfig.CompactSessionNew, ""},
		{"explicit target", agentconfig.CompactSessionNew, "", agentconfig.CompactSessionCodex},
		{"inherit wildcard", "", agentconfig.CompactSessionNew, agentconfig.CompactSessionCodex},
	} {
		t.Run(test.name, func(t *testing.T) {
			cards := map[string]agentconfig.ModelCapabilitySpec{
				"alias": {CompactSessionStrategy: test.alias, AutoCompactMode: agentconfig.CompactModeCustom},
			}
			if test.wildcard != "" {
				cards["*"] = agentconfig.ModelCapabilitySpec{CompactSessionStrategy: test.wildcard}
			}
			if test.target != "" {
				cards["wire-model"] = agentconfig.ModelCapabilitySpec{CompactSessionStrategy: test.target}
			}
			direct := &ProviderWrapper{config: &ProviderConfig{
				Type: "codex", ModelCapabilities: cards, ModelMappings: map[string]string{"alias": "wire-model"},
			}}
			gateway := NewGatewayClient(&gatewayTestResourceManager{selected: &SelectedResource{
				Model:    "wire-model",
				Provider: &ProviderResource{Type: "codex", ModelCapabilities: cards},
			}}, "alias")
			strategy, _ := agentconfig.ResolveCompactSession(cards, "alias")
			_, expected, ok := direct.ResolveModelCapability("alias")
			require.True(t, ok)
			require.Equal(t, strategy, expected.CompactSessionStrategy)
			resolved, actual, ok := gateway.ResolveModelCapability("alias")
			require.True(t, ok)
			require.Equal(t, "wire-model", resolved)
			require.Equal(t, strategy, actual.CompactSessionStrategy)
			require.Equal(t, expected.AutoCompactMode, actual.AutoCompactMode)
		})
	}
}

func TestProviderWrapperResolvesDefaultCapabilityOnce(t *testing.T) {
	cfg := &ProviderConfig{
		DefaultModel:  "friendly",
		ModelMappings: map[string]string{"friendly": "target", "target": "other", "*": "other"},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"target": {MaxContextTokens: 32000},
			"other":  {MaxContextTokens: 64000},
		},
	}
	provider := &ProviderWrapper{config: cfg}
	for _, requested := range []string{"", " friendly "} {
		name, card, ok := provider.ResolveModelCapability(requested)
		require.True(t, ok)
		require.Equal(t, "target", name)
		require.Equal(t, 32000, card.MaxContextTokens)
	}
	delete(cfg.ModelCapabilities, "target")
	_, _, ok := provider.ResolveModelCapability("friendly")
	require.False(t, ok, "a second mapping must not supply an unrelated card")
	_, _, ok = provider.ResolveModelCapability("unlisted")
	require.False(t, ok, "wire wildcard does not declare capabilities")
	cfg.ModelCapabilities["*"] = agentconfig.ModelCapabilitySpec{MaxContextTokens: 8000}
	name, card, ok := provider.ResolveModelCapability("target")
	require.True(t, ok)
	require.Equal(t, "target", name)
	require.Equal(t, 8000, card.MaxContextTokens)
}

func TestResolveRuntimeModelCapabilityUsesResolvedProviderAlias(t *testing.T) {
	runtime := NewLLMRuntime(&RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &capabilityProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {MaxContextTokens: 272000, AutoCompactRatio: 0.9},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	resolvedProvider, resolvedModel, capability, ok := ResolveRuntimeModelCapability(runtime, "", "gpt-5")
	require.True(t, ok)
	require.Equal(t, "provider-a", resolvedProvider)
	require.Equal(t, "gpt-5", resolvedModel)
	require.Equal(t, 272000, capability.MaxContextTokens)
}

func TestReasoningModelEnabledUsesExplicitCapabilityFlag(t *testing.T) {
	capability := agentconfig.ModelCapabilitySpec{ReasoningModel: true}
	if !ReasoningModelEnabled(capability, false) {
		t.Fatal("expected explicit capability flag to enable reasoning model")
	}
	if !ReasoningModelEnabled(agentconfig.ModelCapabilitySpec{}, true) {
		t.Fatal("expected explicit request override to enable reasoning model")
	}
	if ReasoningModelEnabled(agentconfig.ModelCapabilitySpec{}, false) {
		t.Fatal("expected reasoning model to remain disabled without capability or override")
	}
}

func TestCompactSummarySettingsLeavesBudgetUnsetByDefault(t *testing.T) {
	maxTokens, reasoningEffort := CompactSummarySettings(agentconfig.ModelCapabilitySpec{})
	require.Zero(t, maxTokens)
	require.Empty(t, reasoningEffort)
}

func TestCompactSummarySettingsKeepsExplicitReasoningEffort(t *testing.T) {
	maxTokens, reasoningEffort := CompactSummarySettings(agentconfig.ModelCapabilitySpec{
		MaxTokens:              4096,
		CompactReasoningEffort: "none",
	})
	require.Equal(t, 4096, maxTokens)
	require.Equal(t, "none", reasoningEffort)
}

func TestCompactSummarySettingsKeepsReasoningEffortWithoutExplicitMaxTokens(t *testing.T) {
	maxTokens, reasoningEffort := CompactSummarySettings(agentconfig.ModelCapabilitySpec{
		CompactReasoningEffort: "low",
	})
	require.Zero(t, maxTokens)
	require.Equal(t, "low", reasoningEffort)
}

var _ Provider = (*capabilityProvider)(nil)
var _ ModelCapabilityResolver = (*capabilityProvider)(nil)
