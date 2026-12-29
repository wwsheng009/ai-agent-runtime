package providerops

import (
	"testing"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

// TestModelCapabilityViewProjectsEveryField 保证「模型编辑器」面板能回显并
// 写回 model_capabilities 的每个字段：视图漏字段 == Web 端编辑该字段被静默
// 丢弃。新增 ModelCapabilitySpec 字段时必须同步补充本断言。
func TestModelCapabilityViewProjectsEveryField(t *testing.T) {
	replay := false
	websockets := false
	spec := config.ModelCapabilitySpec{
		InputModalities:        []string{"text", "image"},
		NativeTools:            config.NativeToolCapabilities{ImageGeneration: true, ImagesGenerationsAPI: true},
		ReasoningModel:         true,
		ReasoningEfforts:       []string{"low", "high"},
		ReasoningEffortBudgets: map[string]int{"high": 4096, "low": 0, " ": 99},
		DefaultReasoningEffort: "high",
		MaxContextTokens:       200000,
		MaxTokens:              32000,
		AutoCompactRatio:       0.85,
		AutoCompactTokenLimit:  150000,
		AutoCompactRoundLimit:  12,
		AutoCompactRoundMode:   "request",
		AutoCompactMode:        "summary",
		SupportsRemoteCompact:  new(true),
		ReplayReasoningContent: &replay,
		UserAgent:              "model-agent/1",
		PreferWebsockets:       &websockets,
		InlineReasoning: &config.InlineReasoningConfig{
			Mode:           config.InlineReasoningModeAuto,
			Tags:           []string{"analysis", "thinking"},
			AnswerTags:     []string{"summary"},
			UnclosedPolicy: config.InlineReasoningUnclosedToolCalls,
		},
		CompactReasoningEffort: "low",
	}
	view := ModelCapabilityView("  m-a  ", spec)
	if view.Name != "m-a" {
		t.Fatalf("name not trimmed: %q", view.Name)
	}
	if view.UserAgent != "model-agent/1" || view.PreferWebsockets == nil || *view.PreferWebsockets {
		t.Fatalf("transport fields lost from model capability view: %+v", view)
	}
	if !view.ReasoningModel || len(view.ReasoningEfforts) != 2 ||
		view.DefaultReasoningEffort != "high" || view.CompactReasoningEffort != "low" {
		t.Fatalf("reasoning fields lost: %+v", view)
	}
	if view.MaxContextTokens != 200000 || view.MaxTokens != 32000 {
		t.Fatalf("context/output tokens lost: %+v", view)
	}
	if view.AutoCompactRatio != 0.85 || view.AutoCompactTokenLimit != 150000 ||
		view.AutoCompactRoundLimit != 12 || view.AutoCompactRoundMode != "request" ||
		view.AutoCompactMode != "summary" || view.SupportsRemoteCompact == nil || !*view.SupportsRemoteCompact {
		t.Fatalf("auto compact fields lost: %+v", view)
	}
	if view.ReplayReasoningContent == nil || *view.ReplayReasoningContent {
		t.Fatalf("replay tri-state lost: %+v", view.ReplayReasoningContent)
	}
	if view.InlineReasoning == nil || view.InlineReasoning.Mode != config.InlineReasoningModeAuto ||
		len(view.InlineReasoning.Tags) != 2 || view.InlineReasoning.UnclosedPolicy != config.InlineReasoningUnclosedToolCalls {
		t.Fatalf("inline reasoning policy lost: %+v", view.InlineReasoning)
	}
	if len(view.InputModalities) != 2 || !view.NativeTools.ImageGeneration || !view.NativeTools.ImagesGenerationsAPI {
		t.Fatalf("modalities / native tools lost: %+v", view)
	}
	// 非正数预算等价于未声明，不进视图。
	if len(view.ReasoningEffortBudgets) != 1 || view.ReasoningEffortBudgets["high"] != 4096 {
		t.Fatalf("budgets must drop non-positive/blank keys: %+v", view.ReasoningEffortBudgets)
	}
}

func TestMatchFetchedModelMetadataAutoCompactRoundMode(t *testing.T) {
	if ModelCapabilityIsEmpty(config.ModelCapabilitySpec{AutoCompactRoundMode: "turn"}) ||
		ModelCapabilityIsEmpty(config.ModelCapabilitySpec{AutoCompactRoundLimit: 12}) {
		t.Fatal("mode-only and limit-only capabilities must survive filtering")
	}
	cfg := providerOpsTestConfig(t)
	writeModelCardsFile(t, cfg.AICLI.ModelCards.UserPath, `
version: 1
cards:
  - id: round.test
    match:
      model_ids: [round-model]
    capability:
      auto_compact_round_limit: 12
      auto_compact_round_mode: request
      auto_compact_mode: native
`)
	provider := config.Provider{Protocol: "openai"}
	models := []ModelInfo{{ID: "round-model"}}
	got := matchFetchedModelMetadata("test", "openai", provider, models, cfg)["round-model"]
	if got.AutoCompactRoundLimit != 12 || got.AutoCompactRoundMode != "request" || got.AutoCompactMode != "native" {
		t.Fatalf("round settings lost in fetched metadata: %+v", got)
	}
}

func TestModelCapabilityIsEmptyCoversTransportFields(t *testing.T) {
	websockets := false
	if ModelCapabilityIsEmpty(config.ModelCapabilitySpec{UserAgent: "agent/1"}) {
		t.Fatal("spec declaring only user_agent must not be empty")
	}
	if ModelCapabilityIsEmpty(config.ModelCapabilitySpec{PreferWebsockets: &websockets}) {
		t.Fatal("spec declaring only prefer_websockets=false must not be empty")
	}
}

// TestModelCapabilityViewCopiesSlices 视图不得与配置共享底层数组：Web 端在
// 面板里改档位列表时不能就地改掉 session 配置。
func TestModelCapabilityViewCopiesSlices(t *testing.T) {
	spec := config.ModelCapabilitySpec{
		ReasoningEfforts: []string{"low"},
		InputModalities:  []string{"text"},
		InlineReasoning:  &config.InlineReasoningConfig{Tags: []string{"thinking"}},
	}
	view := ModelCapabilityView("m-a", spec)
	view.ReasoningEfforts[0] = "mutated"
	view.InputModalities[0] = "mutated"
	view.InlineReasoning.Tags[0] = "mutated"
	if spec.ReasoningEfforts[0] != "low" || spec.InputModalities[0] != "text" {
		t.Fatalf("spec mutated through view: %+v", spec)
	}
	if spec.InlineReasoning.Tags[0] != "thinking" {
		t.Fatalf("inline_reasoning mutated through view: %+v", spec.InlineReasoning)
	}
}

// TestModelCapabilityIsEmptyCoversReplayContract replay_reasoning_content 曾
// 漏判：只声明该契约的 spec 会被当作空条目丢弃，Web 端保存后配置消失。
func TestModelCapabilityIsEmptyCoversReplayContract(t *testing.T) {
	replay := true
	if ModelCapabilityIsEmpty(config.ModelCapabilitySpec{ReplayReasoningContent: &replay}) {
		t.Fatal("spec declaring only replay_reasoning_content must not be empty")
	}
	if ModelCapabilityIsEmpty(config.ModelCapabilitySpec{
		InlineReasoning: &config.InlineReasoningConfig{Mode: config.InlineReasoningModeAuto},
	}) {
		t.Fatal("spec declaring only inline_reasoning must not be empty")
	}
	if !ModelCapabilityIsEmpty(config.ModelCapabilitySpec{
		InlineReasoning: &config.InlineReasoningConfig{Mode: config.InlineReasoningModeOff},
	}) {
		t.Fatal("mode=off inline_reasoning must be treated as empty")
	}
	if !ModelCapabilityIsEmpty(config.ModelCapabilitySpec{}) {
		t.Fatal("zero spec must be empty")
	}
}
