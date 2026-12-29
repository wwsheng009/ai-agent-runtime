package llm

import (
	"io"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/providercompat"
)

func (p *ProviderWrapper) providerCompatContext(model string) providercompat.Context {
	if p == nil || p.config == nil {
		return providercompat.Context{Model: model}
	}
	return providercompat.Context{
		ProviderName:            p.config.Name,
		Protocol:                p.config.Type,
		BaseURL:                 p.config.BaseURL,
		APIPath:                 p.config.APIPath,
		Profile:                 p.config.CompatibilityProfile,
		Model:                   model,
		SupportsMaxOutputTokens: p.config.SupportsMaxOutputTokens,
		ConfiguredCapabilities:  p.config.ModelCapabilities,
		ResponseMarkers:         agentconfig.ResolveResponseMarkers(p.config.ResponseMarkerRules, model),
	}
}

func (p *ProviderWrapper) normalizeAssistantMessage(model string, assistantMsg map[string]interface{}) map[string]interface{} {
	ctx := p.providerCompatContext(model)
	ctx.ReplayScope = p.nativeReplayScope(model)
	return providercompat.NormalizeAssistantMessage(ctx, assistantMsg)
}

func (p *ProviderWrapper) prepareRequestBody(model string, body map[string]interface{}) map[string]interface{} {
	return providercompat.PrepareRequestBody(p.providerCompatContext(model), body)
}

func (p *ProviderWrapper) normalizeStreamReadCloser(model string, reader io.Reader) io.ReadCloser {
	return providercompat.NormalizeStreamReadCloser(p.providerCompatContext(model), reader)
}

type teeReadCloser struct {
	io.Reader
	source io.Closer
}

func newTeeReadCloser(source io.ReadCloser, dst io.Writer) io.ReadCloser {
	if source == nil {
		return nil
	}
	return &teeReadCloser{Reader: io.TeeReader(source, dst), source: source}
}

func (r *teeReadCloser) Close() error {
	if r == nil || r.source == nil {
		return nil
	}
	return r.source.Close()
}

func gatewayProviderCompatContext(selected *SelectedResource, protocol, model string) providercompat.Context {
	var supportsMaxOutputTokens *bool
	apiPath := ""
	profile := ""
	if selected != nil && selected.Provider != nil {
		supportsMaxOutputTokens = selected.Provider.SupportsMaxOutputTokens
		apiPath = selected.Provider.APIPath
		profile = compatibilityProfileFromSelected(selected)
	}
	return providercompat.Context{
		ProviderName:            providerNameFromSelected(selected),
		Protocol:                protocol,
		BaseURL:                 baseURLFromSelected(selected),
		APIPath:                 apiPath,
		Profile:                 profile,
		Model:                   model,
		SupportsMaxOutputTokens: supportsMaxOutputTokens,
		ConfiguredCapabilities:  selectedProviderModelCapabilities(selected),
		ResponseMarkers:         agentconfig.ResolveResponseMarkers(responseMarkerRulesFromSelected(selected), model),
	}
}

func normalizeGatewayAssistantMessage(selected *SelectedResource, protocol, model string, assistantMsg map[string]interface{}) map[string]interface{} {
	ctx := gatewayProviderCompatContext(selected, protocol, model)
	ctx.ReplayScope = selectedNativeReplayScope(selected, model)
	return providercompat.NormalizeAssistantMessage(ctx, assistantMsg)
}

func prepareGatewayRequestBody(selected *SelectedResource, protocol, model string, body map[string]interface{}) map[string]interface{} {
	return providercompat.PrepareRequestBody(gatewayProviderCompatContext(selected, protocol, model), body)
}

func normalizeGatewayStreamReadCloser(selected *SelectedResource, protocol, model string, reader io.Reader) io.ReadCloser {
	return providercompat.NormalizeStreamReadCloser(gatewayProviderCompatContext(selected, protocol, model), reader)
}
