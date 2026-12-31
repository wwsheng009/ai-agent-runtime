package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func codexProfileHTTP(t *testing.T, view RequestView) map[string]any {
	t.Helper()
	server := llmtest.NewResponses(t, nil)
	posted := make(chan map[string]any, 1)
	server.Post = func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		posted <- body
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(writer, "data: %s\n\n", llmtest.Completed(1))
	}
	provider, err := NewProvider(&ProviderConfig{
		Name: "local", Type: "codex", BaseURL: server.URL, Codex: view.Codex,
		ModelCapabilities: view.ModelCapabilities,
	})
	require.NoError(t, err)
	_, err = provider.Call(t.Context(), &LLMRequest{
		Model: view.Model, Session: view.Session, Messages: view.History, Stream: true,
		Tools: view.Tools, Metadata: view.Metadata, ReasoningEffort: view.ReasoningEffort,
	})
	require.NoError(t, err)
	require.Equal(t, [3]int{0, 0, 1}, server.Counts())
	return <-posted
}

func TestCodexRequestProfileSummary(t *testing.T) {
	view := RequestView{
		Protocol: "codex", Model: "sample", ReasoningEffort: "high",
		Codex:    agentconfig.CodexConfig{RequestProfile: "cli", IdentityMode: "full", SupportsWebsockets: new(false)},
		Session:  SessionContext{ThreadID: "root", RootID: "root", TurnID: "turn"},
		History:  []types.Message{*types.NewSystemMessage("instructions"), *types.NewUserMessage("same"), *types.NewUserMessage("same")},
		Metadata: map[string]any{"prompt_cache_key": "root"},
		Tools:    []types.ToolDefinition{{Name: "view"}},
	}
	first := codexProfileHTTP(t, view)
	gatewayKey := func() any {
		config := view.Project()
		body := (&adapter.CodexAdapter{}).BuildRequest(config)
		scopeGatewayChatCacheKey(body, nil, view.Protocol, config)
		return body["prompt_cache_key"]
	}
	initialKey := gatewayKey()
	prefix := decodeSliceOfMaps(first["input"])
	require.Len(t, prefix, 3)
	require.NotEmpty(t, prefix[1]["id"])
	require.NotEqual(t, prefix[1]["id"], prefix[2]["id"])
	view.Session.Compaction = CompactionContext{Implementation: "summary", Trigger: "automatic"}
	view.Metadata[MetadataKeyInternalOperation] = "compact"
	view.Metadata["compact_mode"] = "summary"
	view.Metadata["tool_choice"] = "none"
	view.History = append(view.History, *types.NewUserMessage("summarize"))
	body := codexProfileHTTP(t, view)
	items := decodeSliceOfMaps(body["input"])
	require.Len(t, items, 4)
	require.Equal(t, prefix, items[:3])
	require.NotContains(t, items[3], "id")
	require.Equal(t, []any{}, body["tools"])
	require.Equal(t, "auto", body["tool_choice"])
	require.Equal(t, false, body["parallel_tool_calls"])
	require.Equal(t, first["prompt_cache_key"], body["prompt_cache_key"])
	var turn map[string]any
	require.NoError(t, json.Unmarshal([]byte(decodeMapAny(body["client_metadata"])["x-codex-turn-metadata"].(string)), &turn))
	require.Equal(t, "compaction", turn["request_kind"])
	require.Len(t, view.Tools, 1)
	require.Equal(t, "none", view.Metadata["tool_choice"])
	require.Equal(t, initialKey, gatewayKey())
	view.Tools[0].Name = "other"
	require.NotEqual(t, initialKey, gatewayKey())
}

func TestCodexRequestProfileToolContinuation(t *testing.T) {
	for _, lite := range []bool{false, true} {
		t.Run(fmt.Sprintf("lite=%t", lite), func(t *testing.T) {
			server := llmtest.NewResponses(t, llmtest.ToolThenText)
			policy := incrementalConfig()
			policy.RequestProfile = "cli"
			provider, err := NewProvider(&ProviderConfig{
				Name: "p", Type: "codex", BaseURL: server.URL, Codex: policy,
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"*": {UseResponsesLite: &lite}},
			})
			require.NoError(t, err)
			runtime := NewLLMRuntime(&RuntimeConfig{DefaultProvider: "p"})
			t.Cleanup(runtime.Responses.Close)
			require.NoError(t, runtime.RegisterProvider("p", provider))
			for step := range 2 {
				request := continuationRequest(step)
				request.Messages = append([]types.Message{*types.NewSystemMessage("policy")}, request.Messages...)
				request.Tools = []types.ToolDefinition{{Name: "read_logs"}}
				_, err = runtime.Call(t.Context(), request)
				require.NoError(t, err)
			}
			require.Equal(t, [3]int{1, 2, 0}, server.Counts())
			frames := server.Frames()
			require.NotEmpty(t, decodeSliceOfMaps(frames[0].Body["input"])[0]["id"])
			require.Equal(t, "first", frames[1].Body["previous_response_id"])
			items := decodeSliceOfMaps(frames[1].Body["input"])
			require.Len(t, items, 1)
			require.Equal(t, "function_call_output", items[0]["type"])
			require.Equal(t, "call_a", items[0]["call_id"])
		})
	}
}

func TestCodexRequestProfileControls(t *testing.T) {
	t.Setenv(EnvMaxOutputTokens, "")
	t.Setenv(EnvAICLIMaxOutputTokens, "")
	view := RequestView{
		Protocol: "codex", Model: "sample", Codex: agentconfig.CodexConfig{RequestProfile: "cli"},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"*": {DefaultReasoningEffort: "medium"},
		},
		History: []types.Message{*types.NewUserMessage("question")},
		Tools:   []types.ToolDefinition{{Name: "view"}},
	}
	build := func() map[string]any {
		config := view.Project()
		require.NoError(t, config.ProjectionError)
		return (&adapter.CodexAdapter{}).BuildRequest(config)
	}
	body := build()
	require.NotContains(t, body, "max_output_tokens")
	require.NotContains(t, body, "text")
	require.Equal(t, map[string]any{"effort": "medium", "summary": "auto"}, body["reasoning"])
	require.Equal(t, true, body["parallel_tool_calls"])
	view.MaxTokens = 32000
	view.ReasoningEffort = "high"
	view.Metadata = map[string]any{
		MetadataKeyOutputReservation: 32000,
		"tool_choice":                "none",
		"response_format":            map[string]any{"type": "json_schema", "name": "result", "schema": map[string]any{"type": "object"}},
		"extra_body": map[string]any{
			"reasoning": map[string]any{"summary": "detailed"},
			"text":      map[string]any{"verbosity": "low"},
		},
	}
	body = build()
	require.NotContains(t, body, "max_output_tokens")
	require.Equal(t, map[string]any{"effort": "high", "summary": "detailed"}, body["reasoning"])
	require.Equal(t, "low", decodeMapAny(body["text"])["verbosity"])
	require.NotEmpty(t, decodeMapAny(body["text"])["format"])
	require.Equal(t, false, body["parallel_tool_calls"])
	require.Equal(t, "none", body["tool_choice"])
	view.MaxTokens = 33000
	require.Equal(t, 33000, build()["max_output_tokens"])
	view.MaxTokens = 0
	view.Metadata[MetadataKeyOmitMaxTokens] = true
	require.NotContains(t, build(), "max_output_tokens")
	delete(view.Metadata, MetadataKeyOmitMaxTokens)
	t.Setenv(EnvAICLIMaxOutputTokens, "1280")
	require.Equal(t, 1280, build()["max_output_tokens"])
	view.Metadata["max_output_tokens"] = "inf"
	require.Equal(t, "inf", build()["max_output_tokens"])
	view.SupportsMaxOutputTokens = new(false)
	require.NotContains(t, build(), "max_output_tokens")
}

func TestCodexResponsesAliasFormat(t *testing.T) {
	for _, test := range []struct {
		name                    string
		alias, target, wildcard *bool
		lite                    bool
	}{
		{"alias_standard", new(false), new(true), nil, false},
		{"alias_lite", new(true), nil, new(false), true},
		{"target", nil, new(false), new(true), false},
		{"wildcard", nil, nil, new(false), false},
		{"builtin", nil, nil, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const model = "mdkj/gpt-6.1-sol"
			cards := map[string]agentconfig.ModelCapabilitySpec{
				"alias": {UseResponsesLite: test.alias, MaxContextTokens: 50000},
				model:   {UseResponsesLite: test.target, ReasoningModel: true},
				"*":     {UseResponsesLite: test.wildcard},
			}
			direct := &ProviderWrapper{config: &ProviderConfig{
				Type: "codex", ModelCapabilities: cards, ModelMappings: map[string]string{"alias": model},
			}}
			selected := &SelectedResource{Model: model, Provider: &ProviderResource{Type: "codex", ModelCapabilities: cards}}
			gateway := NewGatewayClient(&gatewayTestResourceManager{selected: selected}, "alias")
			for _, config := range []adapter.RequestConfig{
				direct.convertRequest(ChatRequest{Model: "alias"}),
				gateway.buildAdapterRequest("alias", &LLMRequest{Model: "alias"}, selected, "codex"),
			} {
				require.NoError(t, config.ProjectionError)
				require.Equal(t, model, config.Model)
				require.True(t, config.ReasoningModel)
				require.Equal(t, test.lite, config.UseResponsesLite)
			}
			require.Equal(t, test.target, cards[model].UseResponsesLite)
			if test.wildcard != nil && test.target == nil {
				resolved, ok := ResolveModelCapabilitySpec(model, cards)
				require.True(t, ok)
				require.NotSame(t, test.wildcard, resolved.UseResponsesLite)
			}
		})
	}
}

func TestCodexRequestProfileLayout(t *testing.T) {
	history := []types.Message{
		*types.NewSystemMessage("base"), *types.NewDeveloperMessage("policy"),
		*types.NewUserMessage("question"), *types.NewDeveloperMessage("ledger"),
	}
	for _, test := range []struct {
		name, profile, identity string
		lite, folded            bool
	}{
		{"default_full", "", "full", false, true},
		{"legacy", "legacy", "", false, true},
		{"cli", "cli", "", false, false},
		{"cli_full", "cli", "full", false, false},
		{"lite", "cli", "full", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy := agentconfig.CodexConfig{RequestProfile: test.profile, IdentityMode: test.identity, SupportsWebsockets: new(false)}
			view := RequestView{
				Protocol: "codex", Model: "sample", Codex: policy, Stream: true,
				Session:           SessionContext{ThreadID: "root", RootID: "root", TurnID: "turn"},
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"*": {UseResponsesLite: &test.lite}},
				History:           history, Tools: []types.ToolDefinition{{Name: "view"}},
			}
			config := view.Project()
			require.NoError(t, config.ProjectionError)
			projected := (&adapter.CodexAdapter{}).BuildRequest(config)
			wire := codexProfileHTTP(t, view)
			for _, body := range []map[string]any{projected, wire} {
				items := decodeSliceOfMaps(body["input"])
				require.Equal(t, test.identity == "full", body["client_metadata"] != nil)
				require.Equal(t, !test.lite, body["tools"] != nil)
				if test.lite {
					require.Equal(t, "additional_tools", items[0]["type"])
					require.NotEmpty(t, items[0]["id"])
					items = items[1:]
				}
				expected := history
				if test.folded {
					require.Equal(t, "base\n\npolicy", body["instructions"])
					expected = history[2:]
				} else {
					require.NotContains(t, body, "instructions")
				}
				require.Len(t, items, len(expected))
				for index, message := range expected {
					role := message.Role
					if role == "system" {
						role = "developer"
					}
					require.Equal(t, role, items[index]["role"])
					require.Equal(t, test.profile == "cli", items[index]["id"] != nil)
					require.Equal(t, message.Content, decodeSliceOfMaps(items[index]["content"])[0]["text"])
				}
			}
		})
	}
}
