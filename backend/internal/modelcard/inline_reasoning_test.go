package modelcard

import (
	"testing"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func TestMergeCapabilityPreservesInlineReasoning(t *testing.T) {
	existing := config.ModelCapabilitySpec{
		InlineReasoning: &config.InlineReasoningConfig{
			Mode:           config.InlineReasoningModeAuto,
			Tags:           []string{"analysis", "thinking", "custom"},
			UnclosedPolicy: config.InlineReasoningUnclosedToolCalls,
		},
	}
	card := config.ModelCapabilitySpec{
		InlineReasoning: &config.InlineReasoningConfig{
			Mode:       config.InlineReasoningModeTags,
			AnswerTags: []string{"summary"},
		},
	}
	got := MergeCapability(existing, config.ModelCapabilitySpec{}, card, config.ModelCapabilitySpec{})
	if got.InlineReasoning == nil || got.InlineReasoning.Mode != config.InlineReasoningModeAuto {
		t.Fatalf("existing inline_reasoning must win: %+v", got.InlineReasoning)
	}
	if len(got.InlineReasoning.Tags) != 3 || got.InlineReasoning.UnclosedPolicy != config.InlineReasoningUnclosedToolCalls {
		t.Fatalf("existing inline_reasoning fields lost: %+v", got.InlineReasoning)
	}

	fromCard := MergeCapability(config.ModelCapabilitySpec{}, config.ModelCapabilitySpec{}, card, config.ModelCapabilitySpec{})
	if fromCard.InlineReasoning == nil || fromCard.InlineReasoning.Mode != config.InlineReasoningModeTags {
		t.Fatalf("model card inline_reasoning missing: %+v", fromCard.InlineReasoning)
	}

	fields := CapabilityFieldNames(existing)
	if !containsString(fields, "inline_reasoning") {
		t.Fatalf("CapabilityFieldNames missing inline_reasoning: %v", fields)
	}
	if !CapabilitySpecsEqual(existing, got) {
		t.Fatalf("inline_reasoning equality mismatch: %+v vs %+v", existing, got)
	}
	changed := existing
	changed.InlineReasoning = &config.InlineReasoningConfig{Mode: config.InlineReasoningModeAuto, Tags: []string{"analysis"}}
	if CapabilitySpecsEqual(existing, changed) {
		t.Fatal("inline_reasoning tag change must be detected")
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
