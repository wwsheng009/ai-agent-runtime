package llm

import (
	"strings"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

const (
	DefaultContextWindowTokens = 128000
)

// ModelCapabilityResolver allows runtime providers to expose provider/model
// capability metadata without forcing callers to know the concrete provider type.
type ModelCapabilityResolver interface {
	ResolveModelCapability(requestedModel string) (resolvedModel string, capability agentconfig.ModelCapabilitySpec, ok bool)
}

// ResolveModelCapabilitySpec finds a model capability by exact model name first
// and then falls back to the wildcard entry.
func ResolveModelCapabilitySpec(
	model string,
	modelCapabilities map[string]agentconfig.ModelCapabilitySpec,
) (agentconfig.ModelCapabilitySpec, bool) {
	if len(modelCapabilities) == 0 {
		return agentconfig.ModelCapabilitySpec{}, false
	}
	if exact, ok := modelCapabilities[strings.TrimSpace(model)]; ok {
		exact.SessionPolicy = exact.SessionPolicy.WithDefaults(modelCapabilities["*"].SessionPolicy)
		if exact.UseResponsesLite == nil {
			exact.UseResponsesLite = modelCapabilities["*"].UseResponsesLite
		}
		if strings.TrimSpace(exact.CompactSessionStrategy) == "" {
			exact.CompactSessionStrategy = modelCapabilities["*"].CompactSessionStrategy
			exact.CompactSessionMigrated = modelCapabilities["*"].CompactSessionMigrated
		}
		return CloneModelCapabilitySpec(exact), true
	}
	if wildcard, ok := modelCapabilities["*"]; ok {
		return CloneModelCapabilitySpec(wildcard), true
	}
	return agentconfig.ModelCapabilitySpec{}, false
}

func ResolveCodexWireCapability(requested, model string, cards map[string]agentconfig.ModelCapabilitySpec) (agentconfig.ModelCapabilitySpec, bool) {
	spec, found := ResolveModelCapabilitySpec(model, cards)
	requested = strings.TrimSpace(requested)
	if requested != "" && requested != strings.TrimSpace(model) {
		if lite := cards[requested].UseResponsesLite; lite != nil {
			spec.UseResponsesLite = new(*lite)
		}
	}
	return spec, found
}

// ResolveMappedModelCapability checks the requested name (including its
// wildcard card) before following an explicit alias once. Wire-model
// availability is a separate check; a "*" wire mapping is not a card.
func ResolveMappedModelCapability(model string, mappings map[string]string, cards map[string]agentconfig.ModelCapabilitySpec) (string, agentconfig.ModelCapabilitySpec, bool) {
	model = strings.TrimSpace(model)
	return resolveModelCapabilityWithFallback(model, strings.TrimSpace(mappings[model]), cards)
}

func resolveModelCapabilityWithFallback(model, mapped string, cards map[string]agentconfig.ModelCapabilitySpec) (string, agentconfig.ModelCapabilitySpec, bool) {
	if model != "" {
		if card, ok := ResolveModelCapabilitySpec(model, cards); ok {
			return model, card, true
		}
		if mapped != "" && mapped != model {
			if card, ok := ResolveModelCapabilitySpec(mapped, cards); ok {
				return mapped, card, true
			}
		}
	}
	return model, agentconfig.ModelCapabilitySpec{}, false
}

// CloneModelCapabilitySpec returns a detached copy of the capability spec.
func CloneModelCapabilitySpec(input agentconfig.ModelCapabilitySpec) agentconfig.ModelCapabilitySpec {
	cloned := input
	cloned.SessionPolicy = input.SessionPolicy.Clone()
	if len(input.InputModalities) > 0 {
		cloned.InputModalities = append([]string(nil), input.InputModalities...)
	}
	if len(input.ReasoningEfforts) > 0 {
		cloned.ReasoningEfforts = append([]string(nil), input.ReasoningEfforts...)
	}
	if len(input.ReasoningEffortBudgets) > 0 {
		cloned.ReasoningEffortBudgets = make(map[string]int, len(input.ReasoningEffortBudgets))
		for key, value := range input.ReasoningEffortBudgets {
			cloned.ReasoningEffortBudgets[key] = value
		}
	}
	if input.InlineReasoning != nil {
		cloned.InlineReasoning = agentconfig.CloneInlineReasoningConfig(input.InlineReasoning)
	}
	if input.PrivacyEnabled != nil {
		cloned.PrivacyEnabled = new(*input.PrivacyEnabled)
	}
	if input.PreferWebsockets != nil {
		prefer := *input.PreferWebsockets
		cloned.PreferWebsockets = &prefer
	}
	if input.UseResponsesLite != nil {
		cloned.UseResponsesLite = new(*input.UseResponsesLite)
	}
	if input.SupportsRemoteCompact != nil {
		cloned.SupportsRemoteCompact = new(*input.SupportsRemoteCompact)
	}
	return cloned
}

// CloneModelCapabilityMap returns a detached copy of the capability map.
func CloneModelCapabilityMap(input map[string]agentconfig.ModelCapabilitySpec) map[string]agentconfig.ModelCapabilitySpec {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]agentconfig.ModelCapabilitySpec, len(input))
	for key, value := range input {
		output[key] = CloneModelCapabilitySpec(value)
	}
	return output
}

// ReasoningModelEnabled returns the explicit reasoning-model flag from config,
// with an explicit request override for legacy callers that still pass it
// separately.
func ReasoningModelEnabled(capability agentconfig.ModelCapabilitySpec, explicit bool) bool {
	if capability.ReasoningModel {
		return true
	}
	return explicit
}

// CompactSummarySettings resolves compact-specific request settings from a
// model capability. A zero maxTokens means the capability has no explicit
// output budget: callers should omit max_tokens and let the provider apply its
// own default instead of inventing a local ceiling.
func CompactSummarySettings(capability agentconfig.ModelCapabilitySpec) (maxTokens int, reasoningEffort string) {
	maxTokens = capability.MaxTokens
	if maxTokens < 0 {
		maxTokens = 0
	}

	reasoningEffort = strings.TrimSpace(capability.CompactReasoningEffort)
	return maxTokens, reasoningEffort
}

// ResolveRuntimeModelCapability resolves the effective provider/model pair for
// the next runtime call and returns the matched model capability when available.
func ResolveRuntimeModelCapability(
	runtime *LLMRuntime,
	providerName string,
	model string,
) (resolvedProvider string, resolvedModel string, capability agentconfig.ModelCapabilitySpec, ok bool) {
	if runtime == nil {
		return "", "", agentconfig.ModelCapabilitySpec{}, false
	}

	resolvedProvider = strings.TrimSpace(providerName)
	if resolvedProvider == "" {
		resolvedProvider = runtime.resolveRegisteredProviderName(model)
	}
	if resolvedProvider == "" && runtime.config != nil {
		resolvedProvider = strings.TrimSpace(runtime.config.DefaultProvider)
	}
	if resolvedProvider == "" {
		return "", strings.TrimSpace(model), agentconfig.ModelCapabilitySpec{}, false
	}

	if strings.TrimSpace(model) == "" && runtime.config != nil {
		model = strings.TrimSpace(runtime.config.DefaultModel)
	}
	resolvedModel = strings.TrimSpace(model)

	provider, err := runtime.GetProvider(resolvedProvider)
	if err != nil || provider == nil {
		return resolvedProvider, resolvedModel, agentconfig.ModelCapabilitySpec{}, false
	}

	resolver, hasResolver := provider.(ModelCapabilityResolver)
	if !hasResolver || resolver == nil {
		return resolvedProvider, resolvedModel, agentconfig.ModelCapabilitySpec{}, false
	}

	resolvedModel, capability, ok = resolver.ResolveModelCapability(resolvedModel)
	if !ok {
		return resolvedProvider, strings.TrimSpace(resolvedModel), agentconfig.ModelCapabilitySpec{}, false
	}
	return resolvedProvider, strings.TrimSpace(resolvedModel), capability, true
}
