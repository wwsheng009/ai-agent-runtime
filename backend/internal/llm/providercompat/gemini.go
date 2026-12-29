package providercompat

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type geminiAdapter struct{ BaseAdapter }

func (geminiAdapter) Name() string           { return "gemini" }
func (geminiAdapter) Match(ctx Context) bool { return ctx.Protocol == "gemini" }

// Record the resolved route while it is still known. A later turn may use
// the same protocol but a different provider or model.
func (geminiAdapter) NormalizeProcessResult(ctx Context, result *adapter.ProcessResult) bool {
	block := result.ReasoningBlock
	if block == nil || block.Format != "gemini_thought" {
		return false
	}
	block.Provider = ctx.ProviderName
	if ctx.Model != "" {
		if block.Metadata == nil {
			block.Metadata = make(map[string]any)
		}
		block.Metadata["gemini_model"] = ctx.Model
	}
	return true
}

// Older histories may have only a provider or no recorded route at all.
// Do not infer a mismatch from an absent source field.
func GeminiReplayRouteChanged(block *types.ReasoningBlock, provider, model string) bool {
	if block == nil || block.Format != "gemini_thought" {
		return false
	}
	source := strings.TrimSpace(block.Provider)
	sourceModel, _ := block.Metadata["gemini_model"].(string)
	return (source != "" && source != strings.TrimSpace(provider)) ||
		(sourceModel != "" && sourceModel != strings.TrimSpace(model))
}
