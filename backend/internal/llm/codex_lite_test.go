package llm

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCodexResponsesFormatPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, model     string
		exact, wildcard *bool
		lite            bool
	}{
		{"builtin_lite", "mdkj/gpt-6.1-sol", nil, nil, true},
		{"provider_standard", "mdkj/gpt-6.1-sol", nil, new(false), false},
		{"provider_lite", "local-model", nil, new(true), true},
		{"explicit_standard", "mdkj/gpt-6.1-sol", new(false), new(true), false},
		{"explicit_lite", "local-model", new(true), new(false), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := RequestView{
				Protocol: "codex", Model: tc.model, Stream: true, ReasoningEffort: "high",
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
					"*":      {UseResponsesLite: tc.wildcard},
					tc.model: {UseResponsesLite: tc.exact, ReasoningModel: true},
				},
				History: []types.Message{*types.NewUserMessage("question")},
				Tools:   []types.ToolDefinition{{Name: "view"}},
			}
			config := view.Project()
			require.NoError(t, config.ProjectionError)
			client := &adapter.CodexAdapter{}
			body := client.BuildRequest(config)
			headers := client.BuildHeaders(adapter.AdapterConfig{RequestBody: body, UseResponsesLite: config.UseResponsesLite})
			require.Equal(t, tc.lite, headers[adapter.CodexResponsesLiteHeader] == "true")
			items := decodeSliceOfMaps(body["input"])
			require.NotEmpty(t, items)
			require.Equal(t, tc.lite, items[0]["type"] == "additional_tools")
			require.Equal(t, !tc.lite, body["tools"] != nil)
			wantReasoning := map[string]any{"effort": "high", "summary": "auto"}
			if tc.lite {
				wantReasoning = map[string]any{"effort": "high", "context": "all_turns"}
			}
			require.Equal(t, wantReasoning, body["reasoning"])
			require.Equal(t, tc.exact, view.ModelCapabilities[tc.model].UseResponsesLite)
		})
	}
}

func TestCodexLiteCapabilityBudgetAndCache(t *testing.T) {
	t.Setenv(EnvMaxOutputTokens, "")
	t.Setenv(EnvAICLIMaxOutputTokens, "")
	in := providerAdapterRequestInput{
		Protocol: "codex", Model: "local-model", Stream: true,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"*": {UseResponsesLite: new(true), DefaultReasoningEffort: "medium"},
		},
		MaxTokens: 32000, Metadata: map[string]any{MetadataKeyOutputReservation: 32000, "prompt_cache_key": "thread"},
		Tools: []types.ToolDefinition{{Name: "first"}},
	}
	build := func() map[string]any {
		cfg := buildProviderAdapterRequest(in)
		body := (&adapter.CodexAdapter{}).BuildRequest(cfg)
		scopeGatewayPromptCacheKey(body, nil, in.Protocol, in.Model)
		return body
	}
	first := build()
	require.NotContains(t, first, "max_output_tokens")
	require.Equal(t, "medium", decodeMapAny(first["reasoning"])["effort"])
	in.Messages = []map[string]any{{"role": "user", "content": "next"}}
	in.Metadata["tool_choice"] = "none"
	require.Equal(t, first["prompt_cache_key"], build()["prompt_cache_key"])
	in.Tools[0].Name = "second"
	require.NotEqual(t, first["prompt_cache_key"], build()["prompt_cache_key"])
	in.MaxTokens = 45000
	require.Equal(t, 45000, build()["max_output_tokens"], "retry budget overrides reservation")
	delete(in.Metadata, MetadataKeyOutputReservation)
	in.MaxTokens = 32000
	require.Equal(t, 32000, build()["max_output_tokens"], "explicit request matching the default")
	in.MaxTokens = 0
	require.NotContains(t, build(), "max_output_tokens")
	in.SupportsMaxOutputTokens = new(true)
	require.NotEmpty(t, build()["max_output_tokens"])
	in.Metadata["max_output_tokens"] = 100
	require.Equal(t, 100, build()["max_output_tokens"])
	in.SupportsMaxOutputTokens = new(false)
	require.NotContains(t, build(), "max_output_tokens")
	in.Protocol = "openai"
	require.False(t, buildProviderAdapterRequest(in).UseResponsesLite)
}

func TestCodexLitePrewarmAndContinuation(t *testing.T) {
	const model = "pirten/gpt-6.3-astra"
	const marker = "ws_request_header_x_openai_internal_codex_responses_lite"
	for _, mode := range []string{"inline", "before_input"} {
		t.Run(mode, func(t *testing.T) {
			server := llmtest.NewResponses(t, func(conn *websocket.Conn, i int) bool {
				if i == 1 {
					return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"warm","status":"completed","output":[]}}`)) == nil
				}
				return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(i)) == nil
			})
			cfg := incrementalConfig()
			cfg.Websocket.Startup = "prewarm"
			p, err := NewProvider(&ProviderConfig{Name: "p", Type: "codex", DefaultModel: model, BaseURL: server.URL, Codex: cfg})
			require.NoError(t, err)
			r := NewLLMRuntime(&RuntimeConfig{DefaultProvider: "p"})
			t.Cleanup(r.Responses.Close)
			require.NoError(t, r.RegisterProvider("p", p))
			session := SessionContext{ThreadID: "thread", RootID: "thread"}
			if mode == "before_input" {
				require.True(t, r.StartCodexPrewarmWithEffort(t.Context(), "p", model, session, "thread", "xhigh"))
				require.Eventually(t, func() bool { return len(server.Frames()) > 0 }, 2*time.Second, time.Millisecond)
			}
			req := startupBusinessRequest(session, "thread")
			req.Model, req.ReasoningEffort = model, "xhigh"
			req.Messages = []types.Message{*types.NewSystemMessage("instructions"), *types.NewUserMessage("question")}
			req.Tools = []types.ToolDefinition{{Name: "view"}}
			require.NoError(t, runSample(t.Context(), r, "direct-aggregate", req))
			require.Equal(t, [3]int{1, 2, 0}, server.Counts())
			frames := server.Frames()
			for _, f := range frames {
				require.Empty(t, f.Header.Get(adapter.CodexResponsesLiteHeader))
				require.Equal(t, "true", decodeMapAny(f.Body["client_metadata"])[marker])
				require.Equal(t, map[string]any{"context": "all_turns", "effort": "xhigh"}, f.Body["reasoning"])
				require.Equal(t, map[string]any{"verbosity": "low"}, f.Body["text"])
				require.Equal(t, false, f.Body["parallel_tool_calls"])
				require.NotContains(t, f.Body, "max_output_tokens")
			}
			require.Empty(t, frames[0].Body["input"])
			require.Equal(t, "warm", frames[1].Body["previous_response_id"])
			require.Len(t, frames[1].Body["input"], 3)
		})
	}
}

func TestCodexLiteIncrementalToolTurn(t *testing.T) {
	const model = "pirten/gpt-6.3-astra"
	server := llmtest.NewResponses(t, llmtest.ToolThenText)
	p, err := NewProvider(&ProviderConfig{Name: "p", Type: "codex", DefaultModel: model, BaseURL: server.URL, Codex: incrementalConfig()})
	require.NoError(t, err)
	r := NewLLMRuntime(&RuntimeConfig{DefaultProvider: "p"})
	t.Cleanup(r.Responses.Close)
	require.NoError(t, r.RegisterProvider("p", p))
	for step := range 2 {
		req := continuationRequest(step)
		req.Model = model
		req.Tools = []types.ToolDefinition{{Name: "read_logs"}}
		resp, err := r.Call(t.Context(), req)
		require.NoError(t, err)
		if step == 0 {
			require.Len(t, resp.ToolCalls, 1)
			require.Equal(t, "read_logs", resp.ToolCalls[0].Name)
		}
	}
	frames := server.Frames()
	require.Equal(t, [3]int{1, 2, 0}, server.Counts())
	require.NotNil(t, adapter.CodexToolDeclarations(frames[0].Body))
	next := frames[1].Body
	require.Equal(t, "first", next["previous_response_id"])
	require.Equal(t, "true", decodeMapAny(next["client_metadata"])["ws_request_header_x_openai_internal_codex_responses_lite"])
	items := decodeSliceOfMaps(next["input"])
	require.Len(t, items, 1)
	require.Equal(t, "function_call_output", items[0]["type"])
	require.Equal(t, "call_a", items[0]["call_id"])
}

func TestCodexLiteHTTPFallback(t *testing.T) {
	server := llmtest.NewResponses(t, nil)
	server.Handshake = func(int, http.Header) int { return http.StatusUpgradeRequired }
	header := make(chan string, 1)
	server.Post = func(w http.ResponseWriter, r *http.Request) {
		header <- r.Header.Get(adapter.CodexResponsesLiteHeader)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", llmtest.Completed(1))
	}
	p, err := NewProvider(&ProviderConfig{Name: "p", Type: "codex", BaseURL: server.URL, Codex: fullResponsesConfig()})
	require.NoError(t, err)
	_, err = p.Call(t.Context(), &LLMRequest{Model: "pirten/gpt-6.3-astra", Stream: true, Messages: []types.Message{*types.NewUserMessage("hello")}})
	require.NoError(t, err)
	require.Equal(t, [3]int{1, 0, 1}, server.Counts())
	require.Equal(t, "true", <-header)
}
