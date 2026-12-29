package commands

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechatcore "github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestAdapterRequestConfig_CodexLite(t *testing.T) {
	t.Setenv("AICLI_MAX_OUTPUT_TOKENS", "")
	t.Setenv("CLAUDE_CODE_MAX_OUTPUT_TOKENS", "")
	s := &ChatSession{
		Model: "local", Adapter: adapter.GetAdapterOrDefault("codex"), ReasoningEffort: "xhigh",
		Provider: config.Provider{Protocol: "codex", ModelCapabilities: map[string]config.ModelCapabilitySpec{
			"local": {UseResponsesLite: new(true)},
		}},
	}
	messages := []map[string]any{{"role": "system", "content": "prompt"}, {"role": "user", "content": "hi"}}
	req := runtimechatcore.ProviderTurnRequest{Stream: true, Tools: []types.ToolDefinition{{Name: "view"}}}
	build := func() map[string]any { return s.Adapter.BuildRequest(adapterRequestConfig(s, messages, req)) }
	body := build()
	require.NotContains(t, body, "tools")
	require.NotContains(t, body, "instructions")
	require.NotContains(t, body, "max_output_tokens")
	require.Equal(t, "additional_tools", body["input"].([]map[string]any)[0]["type"])
	require.Equal(t, map[string]any{"effort": "xhigh", "context": "all_turns"}, body["reasoning"])
	// max_token is an alias for the provider ceiling, not a per-turn budget.
	s.Provider.MaxToken = 1000
	require.NotContains(t, build(), "max_output_tokens")
	t.Setenv("AICLI_MAX_OUTPUT_TOKENS", "2000")
	require.Equal(t, 1000, build()["max_output_tokens"])
	t.Setenv("AICLI_MAX_OUTPUT_TOKENS", "")
	s.Provider.ModelCapabilities["local"] = config.ModelCapabilitySpec{UseResponsesLite: new(false)}
	legacy := build()
	require.Equal(t, 1000, legacy["max_output_tokens"])
	require.Equal(t, "prompt", legacy["instructions"])
	require.NotEmpty(t, legacy["tools"])
	require.NotContains(t, legacy["reasoning"], "context")
}

// TestAdapterRequestConfig_PopulatesModelCapabilityFields 验证 adapterRequestConfig
// 从 session.Provider.ModelCapabilities 中正确填充 ReasoningEffortBudgets 与
// ReasoningModel 字段，以便协议 adapter 可以在请求层派生 thinking/reasoning 配置。
func TestAdapterRequestConfig_PopulatesModelCapabilityFields(t *testing.T) {
	session := &ChatSession{
		ProviderName: "anthropic",
		Provider: config.Provider{
			Enabled:  true,
			Protocol: "anthropic",
			ModelCapabilities: map[string]config.ModelCapabilitySpec{
				"claude-sonnet-4-6": {
					ReasoningModel:   true,
					ReasoningEfforts: []string{"low", "medium", "high"},
					ReasoningEffortBudgets: map[string]int{
						"low":    4096,
						"medium": 8192,
						"high":   16384,
					},
				},
			},
		},
		Adapter:         adapter.GetAdapterOrDefault("anthropic"),
		Model:           "claude-sonnet-4-6",
		ReasoningEffort: "high",
	}

	cfg := adapterRequestConfig(session, nil, runtimechatcore.ProviderTurnRequest{Stream: false})

	if cfg.ReasoningEffort != "high" {
		t.Fatalf("expected reasoning_effort=high, got %q", cfg.ReasoningEffort)
	}
	if !cfg.ReasoningModel {
		t.Fatal("expected reasoning_model=true from capability")
	}
	if got := cfg.ReasoningEffortBudgets["high"]; got != 16384 {
		t.Fatalf("expected budgets[high]=16384, got %d", got)
	}
	if len(cfg.ReasoningEffortBudgets) != 3 {
		t.Fatalf("expected 3 budget entries, got %d", len(cfg.ReasoningEffortBudgets))
	}
}

func TestAdapterRequestConfig_PreservesCustomReasoningEffortWhenCapabilityRestrictsIt(t *testing.T) {
	session := &ChatSession{
		ProviderName: "nvidia",
		Provider: config.Provider{
			Enabled:  true,
			Protocol: "openai",
			ModelCapabilities: map[string]config.ModelCapabilitySpec{
				"*": {
					ReasoningModel:   true,
					ReasoningEfforts: []string{"minimal", "low", "medium", "high"},
				},
			},
		},
		Adapter:         adapter.GetAdapterOrDefault("openai"),
		Model:           "z-ai/glm4.7",
		ReasoningEffort: "max",
	}

	cfg := adapterRequestConfig(session, nil, runtimechatcore.ProviderTurnRequest{Stream: true})
	if cfg.ReasoningEffort != "max" {
		t.Fatalf("expected custom reasoning_effort to be preserved, got %q", cfg.ReasoningEffort)
	}
	if got := cfg.Metadata["reasoning_effort"]; got != "max" {
		t.Fatalf("expected custom reasoning_effort metadata to be preserved, got %#v", got)
	}

	body := session.Adapter.BuildRequest(cfg)
	if got := body["reasoning_effort"]; got != "max" {
		t.Fatalf("expected OpenAI request to preserve custom reasoning_effort, got %#v", got)
	}
}

func TestAdapterRequestConfig_PreservesCustomReasoningEffortWithoutConfiguredCapability(t *testing.T) {
	session := &ChatSession{
		ProviderName: "nvidia",
		Provider: config.Provider{
			Enabled:  true,
			Protocol: "openai",
			BaseURL:  "https://integrate.api.nvidia.com",
		},
		Adapter:         adapter.GetAdapterOrDefault("openai"),
		Model:           "z-ai/glm4.7",
		ReasoningEffort: "max",
	}

	cfg := adapterRequestConfig(session, nil, runtimechatcore.ProviderTurnRequest{Stream: true})
	if cfg.ReasoningEffort != "max" {
		t.Fatalf("expected custom nvidia reasoning_effort to be preserved, got %q", cfg.ReasoningEffort)
	}
	if got := cfg.Metadata["reasoning_effort"]; got != "max" {
		t.Fatalf("expected custom nvidia reasoning_effort metadata to be preserved, got %#v", got)
	}

	body := session.Adapter.BuildRequest(cfg)
	if got := body["reasoning_effort"]; got != "max" {
		t.Fatalf("expected OpenAI request to preserve custom nvidia reasoning_effort, got %#v", got)
	}
}

func TestAdapterRequestConfig_TreatsDeepSeekModelAsReasoningWithoutConfiguredCapability(t *testing.T) {
	session := &ChatSession{
		ProviderName: "deepseek",
		Provider: config.Provider{
			Enabled:  true,
			Protocol: "openai",
			BaseURL:  "https://api.deepseek.com",
		},
		Adapter:         adapter.GetAdapterOrDefault("openai"),
		Model:           "deepseek-v4-pro",
		ReasoningEffort: "max",
	}

	cfg := adapterRequestConfig(session, []map[string]interface{}{{"role": "user", "content": "hi"}}, runtimechatcore.ProviderTurnRequest{Stream: false})
	if !cfg.ReasoningModel {
		t.Fatal("expected deepseek model to be treated as reasoning model")
	}
	if cfg.ReasoningEffort != "max" {
		t.Fatalf("expected deepseek reasoning_effort=max, got %q", cfg.ReasoningEffort)
	}

	body := session.Adapter.BuildRequest(cfg)
	if got := body["reasoning_effort"]; got != "max" {
		t.Fatalf("expected OpenAI request reasoning_effort=max, got %#v", got)
	}
	if _, exists := body["temperature"]; exists {
		t.Fatalf("expected OpenAI request to omit temperature for deepseek reasoning model, got %#v", body["temperature"])
	}
}

func TestAdapterRequestConfig_TreatsDeepSeekModelHintAsProviderCompatFallback(t *testing.T) {
	session := &ChatSession{
		ProviderName: "",
		Provider: config.Provider{
			Enabled:  true,
			Protocol: "openai",
			BaseURL:  "https://example.com/v1",
		},
		Adapter:         adapter.GetAdapterOrDefault("openai"),
		Model:           "deepseek-ai/DeepSeek-V4-Pro",
		ReasoningEffort: "max",
	}

	cfg := adapterRequestConfig(session, []map[string]interface{}{{"role": "user", "content": "hi"}}, runtimechatcore.ProviderTurnRequest{Stream: false})
	if !cfg.ReasoningModel {
		t.Fatal("expected deepseek model hint to be treated as reasoning model")
	}
	if cfg.ReasoningEffort != "max" {
		t.Fatalf("expected deepseek reasoning_effort=max, got %q", cfg.ReasoningEffort)
	}

	body := session.Adapter.BuildRequest(cfg)
	if _, exists := body["temperature"]; exists {
		t.Fatalf("expected OpenAI request to omit temperature for deepseek model hint, got %#v", body["temperature"])
	}
}

// TestAdapterRequestConfig_AnthropicBuildRequestDerivesThinking 验证 Anthropic
// adapter 在请求层使用 ReasoningEffort + ReasoningEffortBudgets 生成 thinking 配置，
// 而不是依赖会话层直接传入协议特定字段。
func TestAdapterRequestConfig_AnthropicBuildRequestDerivesThinking(t *testing.T) {
	session := &ChatSession{
		ProviderName: "anthropic",
		Provider: config.Provider{
			Enabled:  true,
			Protocol: "anthropic",
			ModelCapabilities: map[string]config.ModelCapabilitySpec{
				"claude-sonnet-4-6": {
					ReasoningModel: true,
					ReasoningEffortBudgets: map[string]int{
						"high": 16384,
					},
				},
			},
		},
		Adapter:         adapter.GetAdapterOrDefault("anthropic"),
		Model:           "claude-sonnet-4-6",
		ReasoningEffort: "high",
	}

	cfg := adapterRequestConfig(session, []map[string]interface{}{{"role": "user", "content": "hi"}}, runtimechatcore.ProviderTurnRequest{Stream: false})
	body := session.Adapter.BuildRequest(cfg)

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal anthropic request body: %v", err)
	}
	var normalized map[string]interface{}
	if err := json.Unmarshal(raw, &normalized); err != nil {
		t.Fatalf("unmarshal anthropic request body: %v", err)
	}
	thinking, ok := normalized["thinking"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected thinking map in anthropic request, body=%s", raw)
	}
	if got, _ := thinking["type"].(string); got != "enabled" {
		t.Fatalf("expected thinking.type=enabled, got %v", thinking["type"])
	}
	budget, ok := thinking["budget_tokens"].(float64)
	if !ok || int(budget) != 16384 {
		t.Fatalf("expected budget_tokens=16384, got %#v", thinking["budget_tokens"])
	}
}

// TestAdapterRequestConfig_GeminiBuildRequestDerivesThinkingConfig 验证 Gemini
// adapter 在请求层生成 thinkingConfig.thinkingBudget，会话层不需要感知协议差异。
func TestAdapterRequestConfig_GeminiBuildRequestDerivesThinkingConfig(t *testing.T) {
	session := &ChatSession{
		ProviderName: "gemini",
		Provider: config.Provider{
			Enabled:  true,
			Protocol: "gemini",
			ModelCapabilities: map[string]config.ModelCapabilitySpec{
				"gemini-2.5-pro": {
					ReasoningModel: true,
					ReasoningEffortBudgets: map[string]int{
						"medium": 8192,
					},
				},
			},
		},
		Adapter:         adapter.GetAdapterOrDefault("gemini"),
		Model:           "gemini-2.5-pro",
		ReasoningEffort: "medium",
	}

	cfg := adapterRequestConfig(session, []map[string]interface{}{{"role": "user", "content": "hi"}}, runtimechatcore.ProviderTurnRequest{Stream: false})
	body := session.Adapter.BuildRequest(cfg)

	generation, ok := body["generationConfig"].(map[string]interface{})
	if !ok {
		raw, _ := json.Marshal(body)
		t.Fatalf("expected generationConfig in gemini request, body=%s", raw)
	}
	thinkingConfig, ok := generation["thinkingConfig"].(map[string]interface{})
	if !ok {
		raw, _ := json.Marshal(body)
		t.Fatalf("expected thinkingConfig inside gemini generationConfig, body=%s", raw)
	}
	switch budget := thinkingConfig["thinkingBudget"].(type) {
	case int:
		if budget != 8192 {
			t.Fatalf("expected thinkingBudget=8192, got %d", budget)
		}
	case float64:
		if int(budget) != 8192 {
			t.Fatalf("expected thinkingBudget=8192, got %v", budget)
		}
	default:
		t.Fatalf("unexpected thinkingBudget type %T value=%#v", thinkingConfig["thinkingBudget"], thinkingConfig["thinkingBudget"])
	}
}
