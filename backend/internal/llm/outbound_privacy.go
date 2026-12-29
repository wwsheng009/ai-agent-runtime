package llm

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
)

// MarshalOutboundRequest is the message boundary for direct, gateway, compact
// and CLI calls. The body belongs to this attempt. Keep it consistent with the
// wire bytes for request logging and transports that rebuild an envelope.
func MarshalOutboundRequest(ctx context.Context, protocol string, body map[string]any, policy privacy.Config) ([]byte, error) {
	if err := policy.RedactMessages(body); err != nil {
		return nil, err
	}
	return marshalProtocolRequestBody(ctx, protocol, body)
}

func (p *ProviderWrapper) marshalChatRequest(ctx context.Context, requested, model string, body map[string]any) ([]byte, error) {
	c := p.config
	protocol := p.adapter.Name()
	ctx = withPrefixRoute(ctx, protocol, c.Name, model, c.BaseURL, c.APIPath, c.CompatibilityProfile, c.APIKey, c.Headers)
	return MarshalOutboundRequest(ctx, protocol, body, p.messagePrivacy(requested, model))
}

func marshalGatewayChatRequest(ctx context.Context, selected *SelectedResource, protocol, requested, model string, body map[string]any) ([]byte, error) {
	ctx = withPrefixRoute(ctx, protocol, providerNameFromSelected(selected), model, baseURLFromSelected(selected),
		apiPathFromSelected(selected), compatibilityProfileFromSelected(selected), selected.KeyValue)
	return MarshalOutboundRequest(ctx, protocol, body, gatewayMessagePrivacy(selected, requested, model))
}

// A card with unrelated fields does not suppress the wildcard privacy switch.
func resolvePrivacy(cfg privacy.Config, requested, resolved string, sources ...map[string]agentconfig.ModelCapabilitySpec) privacy.Config {
	for _, name := range []string{requested, resolved, "*"} {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		for _, cards := range sources {
			if enabled := cards[name].PrivacyEnabled; enabled != nil {
				cfg.Enabled = *enabled
				return cfg
			}
		}
	}
	return cfg
}

// ProviderMessagePrivacy serves CLI paths that build their own adapter request.
func ProviderMessagePrivacy(provider *agentconfig.Provider, requested, resolved string) privacy.Config {
	if requested == "" {
		requested = resolved
	}
	if requested == "" {
		requested = provider.DefaultModel
	}
	if resolved == "" {
		resolved = mapProviderModel(requested, provider.ModelMappings)
	}
	return resolvePrivacy(provider.Privacy.Effective(provider.GlobalPrivacy), requested, resolved, provider.ModelCapabilities)
}

func (p *ProviderWrapper) messagePrivacy(requested, resolved string) privacy.Config {
	if requested == "" {
		requested = p.config.DefaultModel
	}
	return resolvePrivacy(p.config.Privacy, requested, resolved, p.config.ModelCapabilities)
}

func gatewayMessagePrivacy(selected *SelectedResource, requested, resolved string) privacy.Config {
	resource := selected.Provider
	var provider *agentconfig.Provider
	switch cfg := resource.Config.(type) {
	case *agentconfig.Provider:
		provider = cfg
	case agentconfig.Provider:
		provider = &cfg
	}
	policy := resource.Privacy
	if provider == nil {
		return resolvePrivacy(policy, requested, resolved, resource.ModelCapabilities)
	}
	// Gateway projections can omit the provider's rule source and carry only a
	// pre-resolved policy. Prefer the source provider whenever it carries a
	// policy or bound global switch; otherwise keep the projected policy.
	if provider.Privacy.InheritRules != nil || len(provider.Privacy.Rules) > 0 || provider.GlobalPrivacy != nil {
		if provider.Privacy.InheritsGlobalRules() {
			policy = provider.Privacy.Effective(provider.GlobalPrivacy)
		} else {
			enabled := policy.Enabled
			if provider.GlobalPrivacy != nil {
				enabled = provider.GlobalPrivacy.Enabled
			}
			policy = privacy.Config{Enabled: enabled, Rules: provider.Privacy.Clone().Rules}
		}
	}
	// Gateway capability projections can omit local switches. Prefer the
	// source provider's policy and fill only missing fields from the resource.
	return resolvePrivacy(policy, requested, resolved, provider.ModelCapabilities, resource.ModelCapabilities)
}
