package agentconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeInlineReasoningConfig(t *testing.T) {
	if got := NormalizeInlineReasoningConfig(nil); got != nil {
		t.Fatalf("nil config must disable: %+v", got)
	}
	if got := NormalizeInlineReasoningConfig(&InlineReasoningConfig{Mode: InlineReasoningModeOff}); got != nil {
		t.Fatalf("mode off must disable: %+v", got)
	}

	auto := NormalizeInlineReasoningConfig(&InlineReasoningConfig{
		Mode:       InlineReasoningModeAuto,
		Tags:       []string{"<CUSTOM>", " thinking ", "custom"},
		AnswerTags: []string{"</final answer>", "result"},
	})
	if auto == nil {
		t.Fatal("auto config must normalize to a policy")
	}
	if auto.Mode != InlineReasoningModeAuto || auto.UnclosedPolicy != InlineReasoningUnclosedToolCalls {
		t.Fatalf("unexpected mode/unclosed defaults: %+v", auto)
	}
	for _, want := range []string{"analysis", "thinking", "think", "reasoning", "custom"} {
		if !containsInlineTag(auto.Tags, want) {
			t.Fatalf("auto tags missing %q: %+v", want, auto.Tags)
		}
	}
	if containsInlineTag(auto.Tags, "custom") == false || countInlineTag(auto.Tags, "thinking") != 1 {
		t.Fatalf("tags must be normalized and deduped: %+v", auto.Tags)
	}
	if !containsInlineTag(auto.AnswerTags, "final answer") || !containsInlineTag(auto.AnswerTags, "summary") || !containsInlineTag(auto.AnswerTags, "result") {
		t.Fatalf("answer tags not merged: %+v", auto.AnswerTags)
	}

	tagsOnly := NormalizeInlineReasoningConfig(&InlineReasoningConfig{
		Mode:           InlineReasoningModeTags,
		Tags:           []string{"<THINKING>"},
		UnclosedPolicy: InlineReasoningUnclosedKeep,
	})
	if tagsOnly == nil || len(tagsOnly.Tags) != 1 || tagsOnly.Tags[0] != "thinking" {
		t.Fatalf("tags mode must not inject defaults: %+v", tagsOnly)
	}
	if len(tagsOnly.AnswerTags) != 0 || tagsOnly.UnclosedPolicy != InlineReasoningUnclosedKeep {
		t.Fatalf("unexpected tags-only policy: %+v", tagsOnly)
	}

	if got := NormalizeInlineReasoningConfig(&InlineReasoningConfig{Mode: InlineReasoningModeTags}); got != nil {
		t.Fatalf("tags mode with no tags and no answer tags has no effect: %+v", got)
	}
	if got := NormalizeInlineReasoningConfig(&InlineReasoningConfig{Mode: "unknown"}); got != nil {
		t.Fatalf("unknown mode must fail closed: %+v", got)
	}
}

func TestUpdateProviderConfig_WritesInlineReasoning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("providers:\n  items: {}\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	capabilities := map[string]ModelCapabilitySpec{
		"m-inline": {
			ReasoningModel:         true,
			ReplayReasoningContent: boolPtr(true),
			InlineReasoning: &InlineReasoningConfig{
				Mode:           InlineReasoningModeAuto,
				Tags:           []string{"<THINKING>", "custom", "thinking"},
				UnclosedPolicy: InlineReasoningUnclosedToolCalls,
			},
		},
		"m-disabled": {
			InlineReasoning: &InlineReasoningConfig{Mode: InlineReasoningModeOff},
		},
	}
	updated, err := UpdateProviderConfig(path, ProviderConfigUpdate{
		Name:              "magpie",
		ModelCapabilities: &capabilities,
	})
	if err != nil {
		t.Fatalf("UpdateProviderConfig: %v", err)
	}
	got := updated.ModelCapabilities["m-inline"].InlineReasoning
	if got == nil || got.Mode != InlineReasoningModeAuto || len(got.Tags) != 2 || got.Tags[0] != "thinking" {
		t.Fatalf("inline_reasoning not decoded back: %+v", got)
	}
	if _, exists := updated.ModelCapabilities["m-disabled"]; exists {
		t.Fatalf("mode=off inline policy should not produce a stored capability entry: %+v", updated.ModelCapabilities)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"inline_reasoning:",
		"mode: auto",
		"tags:",
		"- thinking",
		"- custom",
		"unclosed_policy: tool_calls",
		"replay_reasoning_content: true",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in config:\n%s", want, text)
		}
	}
}

func containsInlineTag(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func countInlineTag(values []string, want string) int {
	count := 0
	for _, value := range values {
		if value == want {
			count++
		}
	}
	return count
}
