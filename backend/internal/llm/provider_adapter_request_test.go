package llm

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestRequestViewOrderedImageAndParallelCalls(t *testing.T) {
	history := []types.Message{
		*types.NewUserMessage("first prompt"),
		{Role: "user", ContentParts: []types.ContentPart{
			{Type: types.ContentPartText, Text: "before-image"},
			{Type: types.ContentPartImage, ImageURL: "data:image/png;base64,YWJj"},
			{Type: types.ContentPartText, Text: "after-image"},
		}},
		*types.NewUserMessage("last prompt"),
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "call_first", Name: "query", Args: map[string]any{"idx": 1}},
			{ID: "call_last", Name: "query", Args: map[string]any{"idx": 2}},
		}},
		*types.NewToolMessage("call_last", "second-result"),
		*types.NewToolMessage("call_first", "first-result"),
	}
	before, err := json.Marshal(history)
	require.NoError(t, err)
	w := historyguard.IndexWindow(history)
	require.Equal(t, 3, w.Users)
	require.Equal(t, 1, w.Assistants)
	for _, protocol := range []string{"openai", "anthropic", "gemini", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			a, err := adapter.NewAdapter(protocol)
			require.NoError(t, err)
			view := RequestView{Protocol: protocol, Model: "m", History: history}
			config := view.Project()
			require.NoError(t, validateCodexRequest(a, config))
			body, err := json.Marshal(a.BuildRequest(config))
			require.NoError(t, err)
			text := string(body)
			last := -1
			order := []string{"first prompt", "before-image", "YWJj", "after-image", "last prompt"}
			if protocol == "gemini" {
				order = append(order, "first-result", "second-result") // one batch in call order
			} else {
				order = append(order, "second-result", "first-result")
			}
			for _, part := range order {
				require.Equal(t, 1, strings.Count(text, part), text)
				at := strings.Index(text, part)
				require.Greater(t, at, last, text)
				last = at
			}
			for _, id := range []string{"call_first", "call_last"} {
				require.GreaterOrEqual(t, strings.Count(text, id), 2, text)
			}
			if protocol == "gemini" {
				require.Equal(t, 4, strings.Count(text, `"name":"query"`))
			}
			after, err := json.Marshal(history)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
	history[1].ContentParts[1].ImageURL = "https://example.org/image.png"
	config := (RequestView{Protocol: "gemini", History: history}).Project()
	require.ErrorContains(t, validateCodexRequest(&adapter.GeminiAdapter{}, config), "image part")
}

func TestRequestViewRequiresCompleteSemanticToolBatches(t *testing.T) {
	calls := types.Message{Role: "assistant", ToolCalls: []types.ToolCall{
		{ID: "first", Name: "lookup"}, {ID: "second", Name: "lookup"},
	}}
	first := *types.NewToolMessage("first", "one")
	second := *types.NewToolMessage("second", "two")
	reused := types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "first", Name: "next"}}}
	pairs, err := historyguard.IndexToolExchanges([]types.Message{calls, second, first, reused, first})
	require.NoError(t, err)
	require.Equal(t, map[int]historyguard.CallRef{
		1: {Message: 0, Call: 1}, 2: {Message: 0, Call: 0}, 4: {Message: 3, Call: 0},
	}, pairs)
	for _, protocol := range []string{"codex", "openai", "anthropic", "gemini"} {
		for name, history := range map[string][]types.Message{
			"orphan":           {first},
			"partial":          {calls, first},
			"duplicate result": {calls, second, second, first},
			"interrupted":      {calls, first, *types.NewUserMessage("later"), second},
			"duplicate id":     {{Role: "assistant", ToolCalls: []types.ToolCall{calls.ToolCalls[0], calls.ToolCalls[0]}}, first},
			"no id":            {{Role: "assistant", ToolCalls: []types.ToolCall{{Name: "lookup"}}}},
		} {
			t.Run(protocol+"/"+name, func(t *testing.T) {
				cfg := (RequestView{History: history, Protocol: protocol}).Project()
				require.ErrorContains(t, cfg.ProjectionError, "tool")
				require.Empty(t, cfg.Messages)
			})
		}
	}
}

func TestBuildProviderAdapterRequest_WrapperAndGatewayMatch(t *testing.T) {
	const (
		model   = "sensenova-6.7-flash-lite"
		baseURL = "https://token.sensenova.cn/v1"
	)

	toolParameters := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"path": map[string]interface{}{"type": "string"},
		},
	}
	metadata := map[string]interface{}{
		"tool_choice":    "auto",
		"stop_sequences": []interface{}{"END"},
	}

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: baseURL,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	wrapper := provider.(*ProviderWrapper)
	wrapperConfig := wrapper.convertRequest(ChatRequest{
		Model:           model,
		Stream:          true,
		MaxTokens:       512,
		Temperature:     0.3,
		ReasoningEffort: "high",
		Metadata:        cloneMapStringAny(metadata),
		Tools: []Tool{{
			Type: "function",
			Function: ToolFunction{
				Name:        "list_files",
				Description: "List files",
				Parameters:  toolParameters,
			},
		}},
		Messages: []Message{
			{Role: "system", Content: "first"},
			{Role: "system", Content: "second"},
			{Role: "user", Content: "ls"},
			{
				Role: "assistant",
				ToolCalls: []ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: ToolCallFunc{
						Name:      "list_files",
						Arguments: "",
					},
				}},
			},
			{Role: "tool", Content: "ok", ToolCallID: "call_1"},
		},
	})

	client := &GatewayClient{}
	gatewayConfig := client.buildAdapterRequest(model, &LLMRequest{
		Model:           model,
		Stream:          true,
		MaxTokens:       512,
		Temperature:     0.3,
		ReasoningEffort: "high",
		Metadata:        cloneMapStringAny(metadata),
		Tools: []types.ToolDefinition{{
			Name:        "list_files",
			Description: "List files",
			Parameters:  toolParameters,
		}},
		Messages: []types.Message{
			{Role: "system", Content: "first"},
			{Role: "system", Content: "second"},
			{Role: "user", Content: "ls"},
			{
				Role: "assistant",
				ToolCalls: []types.ToolCall{{
					ID:   "call_1",
					Name: "list_files",
				}},
			},
			{Role: "tool", Content: "ok", ToolCallID: "call_1"},
		},
	}, &SelectedResource{
		Provider: &ProviderResource{
			Name:    "sensenova",
			Type:    "openai",
			BaseURL: baseURL,
		},
	}, "openai")

	assertRequestConfigEqual(t, "messages", wrapperConfig.Messages, gatewayConfig.Messages)
	assertRequestConfigEqual(t, "functions", wrapperConfig.Functions, gatewayConfig.Functions)
	assertRequestConfigEqual(t, "metadata", wrapperConfig.Metadata, gatewayConfig.Metadata)
	assertRequestConfigEqual(t, "stop_sequences", wrapperConfig.StopSequences, gatewayConfig.StopSequences)
	assertRequestConfigEqual(t, "tool_choice", wrapperConfig.ToolChoice, gatewayConfig.ToolChoice)
	assertRequestConfigEqual(t, "reasoning_effort", wrapperConfig.ReasoningEffort, gatewayConfig.ReasoningEffort)
	assertRequestConfigEqual(t, "reasoning_model", wrapperConfig.ReasoningModel, gatewayConfig.ReasoningModel)
	assertRequestConfigEqual(t, "model", wrapperConfig.Model, gatewayConfig.Model)
	assertRequestConfigEqual(t, "stream", wrapperConfig.Stream, gatewayConfig.Stream)
	assertRequestConfigEqual(t, "max_tokens", wrapperConfig.MaxTokens, gatewayConfig.MaxTokens)
	assertRequestConfigEqual(t, "temperature", wrapperConfig.Temperature, gatewayConfig.Temperature)
}

func assertRequestConfigEqual(t *testing.T, field string, want, got interface{}) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("request config %s mismatch:\nwant: %#v\ngot:  %#v", field, want, got)
	}
}

func TestBuildProviderAdapterRequest_CapsMaxTokensByCapability(t *testing.T) {
	input := providerAdapterRequestInput{
		Protocol:  "anthropic",
		Model:     "claude-opus-4-7",
		MaxTokens: 131072,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"claude-opus-4-7": {
				MaxTokens:        128000,
				MaxContextTokens: 1000000,
				ReasoningModel:   true,
				ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"},
				InputModalities:  []string{"text", "image"},
			},
		},
		Messages: []map[string]interface{}{
			{"role": "user", "content": "hello"},
		},
	}

	result := buildProviderAdapterRequest(input)

	if result.MaxTokens != 128000 {
		t.Fatalf("expected MaxTokens to be capped at 128000 (capability), got %d", result.MaxTokens)
	}
}

func TestBuildProviderAdapterRequest_OmitMaxTokensSkipsDefaultBudget(t *testing.T) {
	result := buildProviderAdapterRequest(providerAdapterRequestInput{
		Protocol: "openai",
		Model:    "gpt-5",
		Metadata: map[string]interface{}{MetadataKeyOmitMaxTokens: true},
		Messages: []map[string]interface{}{
			{"role": "user", "content": "summarize"},
		},
	})

	if result.MaxTokens != 0 {
		t.Fatalf("expected max_tokens to stay omitted, got %d", result.MaxTokens)
	}
}

func TestBuildProviderAdapterRequest_ExplicitMaxTokensWinsOverOmitFlag(t *testing.T) {
	result := buildProviderAdapterRequest(providerAdapterRequestInput{
		Protocol:  "openai",
		Model:     "gpt-5",
		MaxTokens: 4096,
		Metadata:  map[string]interface{}{MetadataKeyOmitMaxTokens: true},
		Messages: []map[string]interface{}{
			{"role": "user", "content": "summarize"},
		},
	})

	if result.MaxTokens != 4096 {
		t.Fatalf("expected explicit max_tokens to win, got %d", result.MaxTokens)
	}
}

func TestBuildProviderAdapterRequest_AnthropicDropsTrailingAssistantPrefill(t *testing.T) {
	input := providerAdapterRequestInput{
		Protocol: "anthropic",
		Model:    "claude-sonnet-4-6",
		Messages: []map[string]interface{}{
			{"role": "user", "content": "hello"},
			{"role": "assistant", "content": "done"},
		},
	}

	result := buildProviderAdapterRequest(input)

	if len(result.Messages) != 1 {
		t.Fatalf("expected trailing assistant prefill to be dropped, got %#v", result.Messages)
	}
	if result.Messages[0]["role"] != "user" {
		t.Fatalf("expected request to end with user, got %#v", result.Messages[0])
	}
	if result.Metadata["tool_replay_sanitized"] != true {
		t.Fatalf("expected sanitizer metadata to be set, got %#v", result.Metadata)
	}
}

func TestTextOnlyWireBodyDoesNotChangeNextToolRequest(t *testing.T) {
	for _, protocol := range []string{"openai", "codex", "anthropic", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			a, err := adapter.NewAdapter(protocol)
			require.NoError(t, err)
			wrapper := &ProviderWrapper{config: &ProviderConfig{Type: protocol}, adapter: a}
			view := RequestView{
				Protocol: protocol, Model: "test",
				History: []types.Message{*types.NewUserMessage("test")},
				Tools: []types.ToolDefinition{{
					Name: "view", Parameters: map[string]any{"type": "object"},
				}},
				Metadata: map[string]any{
					MetadataKeyDisableTools: true, MetadataKeyOmitTools: true,
					"tool_choice": "auto", MetadataKeyParallelToolCalls: true,
				},
			}
			for attempt := 1; attempt <= 2; attempt++ {
				req := view.Project()
				require.NoError(t, req.ProjectionError)
				require.Nil(t, req.Functions)
				require.Nil(t, req.ToolChoice)
				body := wrapper.buildChatBody(req)
				require.NotEmpty(t, body)
				for _, key := range []string{"tools", "tool_choice", "parallel_tool_calls", "max_tool_calls",
					"max_parallel_tool_calls", "functions", "function_call", "toolConfig", "tool_config", "functionDeclarations"} {
					require.NotContains(t, body, key, "text-only attempt %d", attempt)
				}
			}
			delete(view.Metadata, MetadataKeyOmitTools)
			delete(view.Metadata, MetadataKeyDisableTools)
			next := view.Project()
			require.NoError(t, next.ProjectionError)
			require.Equal(t, "auto", next.ToolChoice)
			require.NotEmpty(t, wrapper.buildChatBody(next)["tools"])
		})
	}
}

func TestBuildProviderAdapterRequest_AllProtocolsRetainFrozenToolsWhenDisabled(t *testing.T) {
	protocols := []string{"openai", "codex", "anthropic", "gemini"}
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			result := buildProviderAdapterRequest(providerAdapterRequestInput{
				Protocol: protocol,
				Model:    "claude-sonnet-4-6",
				Messages: []map[string]interface{}{{"role": "user", "content": "summarize"}},
				Tools: []types.ToolDefinition{{
					Name:       "view",
					Parameters: map[string]interface{}{"type": "object"},
				}},
				Metadata: map[string]interface{}{
					MetadataKeyInternalOperation: "compact",
					MetadataKeyDisableTools:      false,
					"tool_choice":                "none",
				},
			})

			if result.Functions == nil {
				t.Fatal("expected frozen tools to be retained when execution is disabled")
			}
			if result.ToolChoice != "none" {
				t.Fatalf("expected tool_choice=none, got %#v", result.ToolChoice)
			}
		})
	}
}

func TestBuildProviderAdapterRequest_PreservesToolOrderAndSchemaAcrossProtocols(t *testing.T) {
	tools := []types.ToolDefinition{
		{Name: "write", Description: "write a file", Parameters: map[string]interface{}{
			"type": "object", "properties": map[string]interface{}{
				"path": map[string]interface{}{"type": "string", "description": "destination"},
			}, "required": []string{"path"},
		}},
		{Name: "view", Description: "view a file", Parameters: map[string]interface{}{
			"type": "object", "properties": map[string]interface{}{
				"path": map[string]interface{}{"type": "string"},
			},
		}},
	}
	for _, protocol := range []string{"openai", "codex", "anthropic", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			first := buildProviderAdapterRequest(providerAdapterRequestInput{Protocol: protocol, Model: "test", Tools: tools})
			second := buildProviderAdapterRequest(providerAdapterRequestInput{
				Protocol: protocol, Model: "test", Tools: tools,
				Metadata: map[string]interface{}{MetadataKeyDisableTools: true},
			})
			if !reflect.DeepEqual(first.Functions, second.Functions) {
				t.Fatalf("tool definitions changed when execution was disabled:\nfirst:  %#v\nsecond: %#v", first.Functions, second.Functions)
			}
		})
	}
}

func TestProviderWrapperProjectionPreservesMetadataForCodexFreeform(t *testing.T) {
	metadata := map[string]interface{}{
		"freeform": map[string]interface{}{
			"type":       "grammar",
			"syntax":     "lark",
			"definition": "start: patch",
		},
	}
	req := &LLMRequest{Tools: []types.ToolDefinition{{
		Name:        "apply_patch",
		Description: "apply a patch",
		Parameters:  map[string]interface{}{"type": "object"},
		Metadata:    metadata,
	}}}
	wrapper := &ProviderWrapper{config: &ProviderConfig{Type: "codex"}}
	chatReq := wrapper.toChatRequest(req)
	if len(chatReq.Tools) != 0 || !reflect.DeepEqual(chatReq.runtimeRequest.Tools[0].Metadata, metadata) {
		t.Fatal("runtime tools should reach projection without a legacy round trip")
	}
	projected := wrapper.convertRequest(chatReq)
	want := BuildToolDefinitionsForRequest(req.Tools, "codex", "", nil, false)
	if projected.Functions == nil || !reflect.DeepEqual(projected.Functions, want) {
		t.Fatalf("tool projection mismatch: %#v vs %#v", projected.Functions, want)
	}
}

func TestBuildProviderAdapterRequest_NoCapWhenNoCapability(t *testing.T) {
	input := providerAdapterRequestInput{
		Protocol:  "anthropic",
		Model:     "mimo-v2.5-pro",
		MaxTokens: 131072,
		Messages: []map[string]interface{}{
			{"role": "user", "content": "hello"},
		},
	}

	result := buildProviderAdapterRequest(input)

	if result.MaxTokens != 131072 {
		t.Fatalf("expected MaxTokens to remain 131072 for non-Claude model without capability, got %d", result.MaxTokens)
	}
}

func TestBuildProviderAdapterRequest_CapsClaudeFamilyWithoutCapability(t *testing.T) {
	input := providerAdapterRequestInput{
		Protocol:  "anthropic",
		Model:     "claude-fable-5",
		MaxTokens: 131072,
		Messages: []map[string]interface{}{
			{"role": "user", "content": "hello"},
		},
	}

	result := buildProviderAdapterRequest(input)

	if result.MaxTokens != defaultClaudeMaxOutputTokens {
		t.Fatalf("expected MaxTokens to be capped at %d for claude-fable-5, got %d", defaultClaudeMaxOutputTokens, result.MaxTokens)
	}
}

func TestBuildProviderAdapterRequest_CapsClaudeFamilyWithCapabilityMissingMaxTokens(t *testing.T) {
	input := providerAdapterRequestInput{
		Protocol:  "anthropic",
		Model:     "claude-fable-5",
		MaxTokens: 131072,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"claude-fable-5": {
				// Pattern cards often omit max_tokens; family default should still apply.
				MaxContextTokens: 1000000,
				InputModalities:  []string{"text", "image"},
			},
		},
		Messages: []map[string]interface{}{
			{"role": "user", "content": "hello"},
		},
	}

	result := buildProviderAdapterRequest(input)

	if result.MaxTokens != defaultClaudeMaxOutputTokens {
		t.Fatalf("expected MaxTokens to be capped at %d when capability omits MaxTokens, got %d", defaultClaudeMaxOutputTokens, result.MaxTokens)
	}
}

func TestBuildProviderAdapterRequest_NoCapWhenWithinLimit(t *testing.T) {
	input := providerAdapterRequestInput{
		Protocol:  "anthropic",
		Model:     "claude-opus-4-7",
		MaxTokens: 8192,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"claude-opus-4-7": {
				MaxTokens:        128000,
				MaxContextTokens: 1000000,
			},
		},
		Messages: []map[string]interface{}{
			{"role": "user", "content": "hello"},
		},
	}

	result := buildProviderAdapterRequest(input)

	if result.MaxTokens != 8192 {
		t.Fatalf("expected MaxTokens to remain 8192 (within limit), got %d", result.MaxTokens)
	}
}
