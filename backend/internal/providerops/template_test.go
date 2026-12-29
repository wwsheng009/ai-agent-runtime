package providerops

import (
	"testing"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
)

func TestProviderTemplateDefaultsGeminiGenerateUsesGenerationPath(t *testing.T) {
	const generatePath = "/v1beta/models/{model}:streamGenerateContent?alt=sse"
	template := modelcard.ProviderTemplate{
		ID:         "gemini.generate",
		Protocol:   "gemini",
		APIPath:    generatePath,
		ForwardURL: generatePath,
	}
	provider := config.Provider{Protocol: "gemini", BaseURL: "https://api.pirten.com"}

	defaults := ProviderTemplateDefaults(provider, template)
	if defaults.APIPath != generatePath || defaults.ForwardURL != generatePath {
		t.Fatalf("unexpected gemini generate defaults: %+v", defaults)
	}

	detail := ProviderTemplateDefaultsDetail(provider, template)
	foundLegacy := false
	for _, candidate := range detail.APIPathCandidates {
		if candidate == "/v1beta/models" {
			foundLegacy = true
			break
		}
	}
	if !foundLegacy {
		t.Fatalf("expected legacy /v1beta/models api_path candidate, got %v", detail.APIPathCandidates)
	}
}
