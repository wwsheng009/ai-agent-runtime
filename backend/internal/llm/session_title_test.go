package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const lunaModelForTest = "gpt-5.6-luna"

func TestSessionTitleModel(t *testing.T) {
	var cfg agentconfig.SessionTitleConfig
	require.Empty(t, sessionTitleModel(cfg, ""))
	require.Equal(t, "main", sessionTitleModel(cfg, "main"))
	cfg.Model = "  "
	require.Equal(t, "main", sessionTitleModel(cfg, "main"))
	cfg.Model = lunaModelForTest
	require.Equal(t, lunaModelForTest, sessionTitleModel(cfg, "main"))
	cfg.Model = " mini "
	require.Equal(t, "mini", sessionTitleModel(cfg, "main"))
	cfg.Enabled = new(false)
	require.Empty(t, sessionTitleModel(cfg, "main"))
}

func TestSessionTitleLimits(t *testing.T) {
	codex := newTitleRequest("codex", "m", "  "+strings.Repeat("中🙂", 1000))
	prompt := codex.Messages[1].Content
	require.True(t, utf8.ValidString(prompt))
	require.Contains(t, prompt, "\n\nUser prompt:\n中🙂")
	require.Greater(t, len(prompt), 956)
	require.LessOrEqual(t, len(prompt), 960)
	req := newTitleRequest("openai", "mini", strings.Repeat("中", 2010))
	require.Equal(t, strings.Repeat("中", 2000), req.Messages[1].Content)
	require.Equal(t, true, req.Metadata[MetadataKeyDisableRetries])
	require.Equal(t, true, req.Metadata[MetadataKeyDisableTools])
	require.Empty(t, req.Tools)
	require.Empty(t, req.Session)
	require.Equal(t, "第一行 第二行", parseSessionTitle(`{"title":" 第一行\n第二行 "}`))
	require.Equal(t, strings.Repeat("好", 36), parseSessionTitle(`{"title":"`+strings.Repeat("好", 37)+`"}`))
	for _, bad := range []string{`not JSON`, `{}`, `{"title":" "}`, `{"title":"x\u001b"}`, `{"title":42}`, `{"title":"x","extra":"y"}`} {
		require.Empty(t, parseSessionTitle(bad))
	}
}

func TestSessionTitleToolIsTerminalOnly(t *testing.T) {
	req := newTitleRequest("codex", "m", "prompt")
	other := newTitleRequest("codex", "m", "prompt")
	require.NotEqual(t, req.Session.ThreadID, other.Session.ThreadID)
	require.NotEqual(t, req.Session.TurnID, other.Session.TurnID)
	require.NotEqual(t, req.Metadata["prompt_cache_key"], other.Metadata["prompt_cache_key"])
	good := types.ToolCall{Type: "function", Name: "functions.submit_title", Args: map[string]any{"title": " 检查\n连接 "}}
	submission := &LLMResponse{ToolCalls: []types.ToolCall{good}}
	require.Equal(t, "检查 连接", sessionTitleResult(req, submission))
	require.Empty(t, sessionTitleResult(newTitleRequest("openai", "m", "prompt"), submission))
	for _, resp := range []LLMResponse{
		{Content: `{"title":"mixed"}`, ToolCalls: []types.ToolCall{good}},
		{ToolCalls: []types.ToolCall{good, good}},
		{ToolCalls: []types.ToolCall{{Type: "function", Name: "shell", Args: good.Args}}},
		{ToolCalls: []types.ToolCall{{Type: "custom_tool_call", Name: titleTool, Args: good.Args}}},
		{ToolCalls: []types.ToolCall{{Type: "function", Name: titleTool, Args: map[string]any{"title": "x", "extra": true}}}},
		{ToolCalls: []types.ToolCall{{Type: "function", Name: titleTool, Args: map[string]any{"title": 42}}}},
	} {
		require.Empty(t, sessionTitleResult(req, &resp), "%+v", resp)
	}
}

func TestSessionTitleSkipsTextOnlyRequests(t *testing.T) {
	ctx := WithSessionTitle(t.Context(), "s", "test", func(context.Context, string) {})
	req := &LLMRequest{Metadata: map[string]any{
		"session_id": "s", MetadataKeyDisableTools: true, MetadataKeyOmitTools: true,
	}}
	require.Nil(t, takeSessionTitle(ctx, req))
	delete(req.Metadata, MetadataKeyOmitTools)
	require.NotNil(t, takeSessionTitle(ctx, req), "execution-only disable must still allow a title")
}

func TestSessionTitleFailureKeepsFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"provider unavailable", http.StatusServiceUnavailable, `{"error":{"message":"unavailable"}}`},
		{"invalid title", http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"not JSON"},"finish_reason":"stop"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			provider, err := NewProvider(&ProviderConfig{Name: "test", Type: "openai", BaseURL: server.URL, APIKey: "test", DefaultModel: "chat"})
			require.NoError(t, err)

			title := "first prompt"
			ctx := WithSessionTitle(t.Context(), "s", title, func(_ context.Context, generated string) { title = generated })
			main := &LLMRequest{Metadata: map[string]any{"session_id": "s"}}
			task := takeSessionTitle(ctx, main)
			require.NotNil(t, task)
			// Cancellation of the title context happens after any save callback.
			started := make(chan context.Context, 1)
			task.start("openai", "mini", "", func(ctx context.Context, req *LLMRequest) (*LLMResponse, error) {
				started <- ctx
				return provider.Call(ctx, req)
			})
			select {
			case titleCtx := <-started:
				select {
				case <-titleCtx.Done():
				case <-time.After(3 * time.Second):
					t.Fatal("title request did not finish")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("title request did not start")
			}
			require.Equal(t, "first prompt", title)
			require.EqualValues(t, 1, calls.Load())
			require.Nil(t, takeSessionTitle(ctx, main), "a later model step must not retry")
		})
	}
}

func requireCodexTitle(t *testing.T, frame llmtest.Create, lite bool) {
	t.Helper()
	body, header := frame.Body, frame.Header
	require.Equal(t, "auto", body["tool_choice"])
	require.Equal(t, false, body["parallel_tool_calls"])
	require.Equal(t, false, body["store"])
	require.NotContains(t, body, "previous_response_id")
	require.Equal(t, body["prompt_cache_key"], header.Get("Session-Id"))
	thread := header.Get("Thread-Id")
	require.NoError(t, uuid.Validate(thread))
	require.Equal(t, thread, header.Get("X-Client-Request-Id"))
	client := decodeMapAny(body["client_metadata"])
	require.Equal(t, thread, client["thread_id"])
	require.Equal(t, thread, client["session_id"])
	turn, _ := client["turn_id"].(string)
	require.NoError(t, uuid.Validate(turn))
	require.NotEqual(t, thread, turn)
	require.Equal(t, turn, client["root_turn_id"])
	var meta map[string]any
	require.NoError(t, json.Unmarshal([]byte(header.Get("X-Codex-Turn-Metadata")), &meta))
	require.Equal(t, header.Get("X-Codex-Turn-Metadata"), client["x-codex-turn-metadata"])
	require.Equal(t, "thread_title", meta["thread_source"])
	require.Equal(t, turn, meta["root_turn_id"])
	require.NotContains(t, meta, "parent_thread_id")
	require.NotContains(t, meta, "parent_turn_id")
	require.NotContains(t, meta, "subagent_kind")

	const wsLite = "ws_request_header_x_openai_internal_codex_responses_lite"
	if lite && body["type"] == "response.create" {
		require.Equal(t, "true", client[wsLite])
	} else {
		require.NotContains(t, client, wsLite)
	}
	require.Equal(t, lite && body["type"] != "response.create", header.Get("X-OpenAI-Internal-Codex-Responses-Lite") == "true")
	tools := decodeSliceOfMaps(body["tools"])
	input := decodeSliceOfMaps(body["input"])
	if lite {
		require.NotContains(t, body, "tools")
		require.NotContains(t, body, "instructions")
		require.Len(t, input, 3)
		require.Equal(t, "additional_tools", input[0]["type"])
		require.Equal(t, "developer", input[0]["role"])
		ns := decodeSliceOfMaps(input[0]["tools"])
		require.Len(t, ns, 1)
		require.Equal(t, "namespace", ns[0]["type"])
		require.Equal(t, "functions", ns[0]["name"])
		tools = decodeSliceOfMaps(ns[0]["tools"])
		require.Equal(t, "developer", input[1]["role"])
		input = input[2:]
	} else {
		require.NotEmpty(t, body["instructions"])
	}
	require.Len(t, input, 1)
	require.Equal(t, "user", input[0]["role"])
	require.Len(t, tools, 1)
	require.Equal(t, "function", tools[0]["type"])
	require.Equal(t, "submit_title", tools[0]["name"])
	schema := decodeMapAny(tools[0]["parameters"])
	require.Equal(t, false, schema["additionalProperties"])
	require.Equal(t, []any{"title"}, schema["required"])
	require.Len(t, schema["properties"], 1)
	textFormat := decodeMapAny(decodeMapAny(body["text"])["format"])
	require.Equal(t, "json_schema", textFormat["type"])
	require.Equal(t, "codex_output_schema", textFormat["name"],
		"Codex-compatible backends require the official structured-output schema name")
	require.Equal(t, true, textFormat["strict"])
	// Function parameters may be simplified for compatibility. The structured
	// output itself must retain the full title constraints.
	require.Equal(t, map[string]any{
		"type": "object", "required": []any{"title"}, "additionalProperties": false,
		"properties": map[string]any{"title": map[string]any{
			"type": "string", "minLength": float64(1), "maxLength": float64(36),
		}},
	}, textFormat["schema"])
	if lite {
		require.Equal(t, "low", decodeMapAny(body["text"])["verbosity"])
		require.Equal(t, "all_turns", decodeMapAny(body["reasoning"])["context"])
		require.NotContains(t, body, "max_output_tokens")
	}
}

const titleToolEvent = `{"type":"response.completed","response":{"id":"title","status":"completed","output":[{"type":"function_call","name":"submit_title","call_id":"call_title","arguments":"{\"title\":\"检查连接\"}"}]}}`

func TestSessionTitleCodexCustomHeaders(t *testing.T) {
	for _, mode := range []string{"", "legacy", "headers", "full"} {
		t.Run("mode="+mode, func(t *testing.T) {
			templates := map[string]string{
				"sEsSiOn-Id": "chat-cache", "thread-id": "chat-thread", "X-CLIENT-REQUEST-ID": "chat-request",
				"X-Codex-Turn-State": "chat-token", "X-Route": "{provider}/{model}/{session_id}",
				"X-Parent": "{parent_session_id}", "X-Project": "{project_id}", "X-Tenant": "tenant",
				"X-Session-Affinity": "chat-cache", "X-Parent-Session-Id": "chat-parent",
				"X-OpenAI-Internal-Codex-Responses-Lite": "false",
			}
			if mode != "full" {
				templates["X-Codex-Window-Id"] = "chat-window"
				templates["X-Codex-Parent-Thread-Id"] = "chat-parent"
			}
			main := agentconfig.HeaderTemplateContext{SessionID: "chat-id", ParentSessionID: "chat-parent", ProjectID: "chat-project"}
			cfg := &ProviderConfig{
				Name: "p", Type: "codex", BaseURL: "http://localhost", DefaultModel: lunaModelForTest,
				Codex: agentconfig.CodexConfig{IdentityMode: mode}, HeaderContext: main,
				CodexHeaderTemplates: templates, Headers: agentconfig.ResolveHeaderTemplates(templates, main),
			}
			provider, err := NewProvider(cfg)
			require.NoError(t, err)
			p := provider.(*ProviderWrapper)
			req := newTitleRequest("codex", lunaModelForTest, "检查连接")
			_, body, encoded, headers, err := p.buildStreamingBody(t.Context(), p.toChatRequest(req))
			require.NoError(t, err)
			var wire identityWire
			require.NoError(t, json.Unmarshal(encoded, &wire))
			h := make(http.Header)
			for k, v := range headers {
				h.Set(k, v)
			}
			require.Equal(t, body["prompt_cache_key"], h.Get("Session-Id"))
			require.Equal(t, "p/"+lunaModelForTest+"/"+req.Session.ThreadID, h.Get("X-Route"))
			require.Equal(t, "tenant", h.Get("X-Tenant"))
			require.Equal(t, "true", h.Get("X-OpenAI-Internal-Codex-Responses-Lite"))
			require.Equal(t, req.Session.ThreadID, h.Get("X-Session-Affinity"))
			for _, name := range []string{"X-Parent", "X-Parent-Session-Id", "X-Project", "X-Codex-Turn-State", "X-Codex-Parent-Thread-Id"} {
				require.Empty(t, h.Get(name), name)
			}
			if mode == "legacy" {
				require.Empty(t, h.Get("Thread-Id"))
				require.Empty(t, h.Get("X-Client-Request-Id"))
			} else {
				require.Equal(t, req.Session.ThreadID, h.Get("Thread-Id"))
				require.Equal(t, req.Session.ThreadID, h.Get("X-Client-Request-Id"))
			}
			if mode == "" || mode == "full" {
				require.Equal(t, req.Session.ThreadID+":0", h.Get("X-Codex-Window-Id"))
				meta := h.Get("X-Codex-Turn-Metadata")
				require.Contains(t, meta, `"thread_source":"thread_title"`)
				require.Equal(t, meta, wire.Client["x-codex-turn-metadata"])
				require.Equal(t, req.Session.ThreadID, wire.Client["session_id"])
			} else {
				require.Empty(t, h.Get("X-Codex-Window-Id"))
				require.Empty(t, h.Get("X-Codex-Turn-Metadata"))
				// The operation marker is not a logical identity.
				require.Equal(t, map[string]string{
					"x-codex-turn-metadata": `{"thread_source":"thread_title"}`,
				}, wire.Client)
			}
			require.Equal(t, mode, p.config.Codex.IdentityMode)
			require.Equal(t, "chat-cache", cfg.Headers["sEsSiOn-Id"])
			require.Equal(t, "chat-thread", templates["thread-id"])
		})
	}
}

func TestSessionTitleCodexUpstreamRejection(t *testing.T) {
	const model = "pirten/gpt-6.3-astra"
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, _ int) bool {
		const rejection = `{"type":"error","status":400,"error":{"type":"invalid_request_error","message":"coding agent tools required"}}`
		return conn.WriteMessage(websocket.TextMessage, []byte(rejection)) == nil
	})
	p, err := NewProvider(&ProviderConfig{
		Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: model, MaxRetries: 3,
		Codex: agentconfig.CodexConfig{SupportsWebsockets: new(true)},
	})
	require.NoError(t, err)
	task := &sessionTitleTask{prompt: "检查连接", save: func(context.Context, string) {
		t.Error("rejected title must not replace the fallback")
	}}
	done := make(chan context.Context, 1)
	task.start("codex", model, "", func(ctx context.Context, req *LLMRequest) (*LLMResponse, error) {
		done <- ctx
		resp, err := p.Call(ctx, req)
		var outcome *AttemptOutcome
		if !errors.As(err, &outcome) || outcome.Status != http.StatusBadRequest {
			t.Errorf("unexpected title error: %v", err)
		}
		return resp, err
	})
	select {
	case ctx := <-done:
		<-ctx.Done() // cancelled after the optional save, not just after the network call
	case <-time.After(3 * time.Second):
		t.Fatal("title request did not start")
	}
	require.Equal(t, [3]int{1, 1, 0}, server.Counts(), "no retries or fallback to HTTP")
	requireCodexTitle(t, server.Frames()[0], true)
}

func TestSessionTitleCodexWebSocket(t *testing.T) {
	const model = "pirten/gpt-6.3-astra"
	for _, tc := range []struct {
		name     string
		override *bool
		lite     bool
	}{
		{"builtin", nil, true},
		{"provider opts out", new(false), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
				if index == 1 {
					return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
				}
				return conn.WriteMessage(websocket.TextMessage, []byte(titleToolEvent)) == nil
			})
			p, err := NewProvider(&ProviderConfig{
				Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: model,
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{model: {
					PreferWebsockets: new(true), UseResponsesLite: tc.override,
					InputModalities: []string{"text", "image"},
					NativeTools:     agentconfig.NativeToolCapabilities{ImageGeneration: true},
				}},
				Codex: agentconfig.CodexConfig{IdentityMode: "full"},
			})
			require.NoError(t, err)
			saved := make(chan string, 1)
			ctx := WithSessionTitle(t.Context(), "main-thread", "测试连接", func(_ context.Context, title string) { saved <- title })
			resp, err := p.Call(ctx, &LLMRequest{
				Model: model, Stream: true, ReasoningEffort: "xhigh",
				Session:  SessionContext{ThreadID: "main-thread", RootID: "main-thread", TurnID: "main-turn"},
				Metadata: map[string]any{"session_id": "main-thread", "prompt_cache_key": "main-key"},
				Messages: []types.Message{*types.NewSystemMessage("main-instructions"), *types.NewUserMessage("only main")},
				Tools:    []types.ToolDefinition{{Name: "shell"}, {Name: "view"}, {Name: "mcp_test"}},
			})
			require.NoError(t, err)
			require.Equal(t, "ok", resp.Content)
			select {
			case title := <-saved:
				require.Equal(t, "检查连接", title)
			case <-time.After(3 * time.Second):
				t.Fatalf("title submission failed; counts=%v", server.Counts())
			}
			require.Equal(t, [3]int{2, 2, 0}, server.Counts())
			frames := server.Frames()
			main, title := frames[0], frames[1]
			require.NotEqual(t, main.Connection, title.Connection)
			require.Equal(t, "main-thread", main.Header.Get("Thread-Id"))
			require.NotContains(t, fmt.Sprint(main.Body), "submit_title")
			mainTools := main.Body["tools"]
			require.Equal(t, "xhigh", decodeMapAny(title.Body["reasoning"])["effort"])
			if tc.lite {
				require.NotContains(t, main.Body, "tools")
				require.NotContains(t, main.Body, "instructions")
				require.Equal(t, title.Body["reasoning"], main.Body["reasoning"])
				require.Equal(t, "true", decodeMapAny(main.Body["client_metadata"])["ws_request_header_x_openai_internal_codex_responses_lite"])
				items := decodeSliceOfMaps(main.Body["input"])
				require.Len(t, items, 3)
				require.Equal(t, "additional_tools", items[0]["type"])
				require.Equal(t, "developer", items[1]["role"])
				require.Equal(t, "user", items[2]["role"])
				declarations := decodeSliceOfMaps(items[0]["tools"])
				require.Len(t, declarations, 2)
				require.Equal(t, "functions", declarations[0]["name"])
				require.Len(t, declarations[0]["tools"], 3)
				require.Equal(t, "image_generation", declarations[1]["type"])
				mainTools = declarations
			} else {
				require.Equal(t, "main-instructions", main.Body["instructions"])
				require.NotContains(t, main.Body["reasoning"], "context")
			}
			for _, name := range []string{"image_generation", "shell", "view", "mcp_test"} {
				require.Contains(t, fmt.Sprint(mainTools), name)
				require.NotContains(t, fmt.Sprint(title.Body), name)
			}
			require.NotContains(t, fmt.Sprint(title.Body), "main-")
			require.NotContains(t, fmt.Sprint(title.Body), "only main")
			require.Equal(t, model, title.Body["model"])
			requireCodexTitle(t, title, tc.lite)
		})
	}
}

func TestSessionTitleCodexWire(t *testing.T) {
	for _, tc := range []struct {
		name, requested, selected, override, wantMain, wantTitle string
	}{
		{"direct follows alias", "chat", "", "", "gpt-chat", "gpt-chat"},
		{"direct provider default", "", "", "", lunaModelForTest, lunaModelForTest},
		{"direct explicit model", "chat", "", "mini", "gpt-chat", "gpt-mini"},
		{"gateway follows route", "chat", "gpt-routed", "", "gpt-routed", "gpt-routed"},
		{"gateway lite", "chat", "pirten/gpt-6.3-astra", "", "pirten/gpt-6.3-astra", "pirten/gpt-6.3-astra"},
		{"gateway explicit model", "chat", "gpt-routed", "mini", "gpt-routed", "gpt-mini"},
		{"gateway only route supplies model", "", "gpt-routed", "", "gpt-routed", "gpt-routed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			bodies := make(chan llmtest.Create, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				text := "main answer"
				bodies <- llmtest.Create{Header: r.Header.Clone(), Body: body}
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) > 1 {
					if tc.selected != "" {
						fmt.Fprintf(w, "data: %s\n\n", titleToolEvent)
						return
					}
					text = `{"title":"检查连接"}`
				}
				fmt.Fprintf(w, `data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}}`+"\n\n", text)
			}))
			defer server.Close()
			policy := privacy.Config{Enabled: true, Rules: []privacy.Rule{{Kind: "literal", Pattern: "PRIVATE", Replacement: "masked"}}}
			cfg := &ProviderConfig{
				Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: lunaModelForTest, Privacy: policy,
				SupportedModels: []string{lunaModelForTest, "gpt-chat", "gpt-mini", "gpt-routed"},
				ModelMappings:   map[string]string{"chat": "gpt-chat", "mini": "gpt-mini"},
				SessionTitle:    agentconfig.SessionTitleConfig{Model: tc.override},
			}
			provider, err := NewProvider(cfg)
			require.NoError(t, err)
			call := provider.Call
			if tc.selected != "" {
				selected := &SelectedResource{Model: tc.selected, KeyValue: "test", Provider: &ProviderResource{
					Name: cfg.Name, Type: cfg.Type, BaseURL: server.URL,
					Config: &agentconfig.Provider{
						DefaultModel: cfg.DefaultModel, SupportedModels: cfg.SupportedModels,
						ModelMappings: cfg.ModelMappings, SessionTitle: cfg.SessionTitle,
						Privacy: privacy.ProviderConfig{}, GlobalPrivacy: &policy,
					},
				}}
				call = NewGatewayClient(staticGatewayResourceManager{selected}, "").Call
			}
			saved := make(chan string, 1)
			ctx := WithSessionTitle(t.Context(), "s", "检查 PRIVATE", func(_ context.Context, title string) { saved <- title })
			resp, err := call(ctx, &LLMRequest{Model: tc.requested, Stream: true, Metadata: map[string]any{"session_id": "s", "reasoning_effort": "xhigh"}, Messages: []types.Message{*types.NewUserMessage("main only")}})
			require.NoError(t, err)
			require.Equal(t, "main answer", resp.Content)
			select {
			case title := <-saved:
				require.Equal(t, "检查连接", title)
			case <-time.After(3 * time.Second):
				t.Fatalf("missing title, calls=%d", calls.Load())
			}
			require.EqualValues(t, 2, calls.Load())
			main, title := <-bodies, <-bodies
			require.Equal(t, tc.wantMain, main.Body["model"])
			lite := tc.wantMain == lunaModelForTest || tc.wantMain == "pirten/gpt-6.3-astra"
			require.Equal(t, lite, main.Header.Get("X-OpenAI-Internal-Codex-Responses-Lite") == "true")
			body := title.Body
			if tc.wantMain == tc.wantTitle {
				require.Equal(t, "xhigh", decodeMapAny(body["reasoning"])["effort"])
			} else {
				require.NotContains(t, body, "reasoning")
			}
			require.Equal(t, tc.wantTitle, body["model"])
			require.NotEqual(t, main.Body["prompt_cache_key"], body["prompt_cache_key"])
			requireCodexTitle(t, title, lite)
			require.Contains(t, fmt.Sprint(body["input"]), "检查 masked")
			require.NotContains(t, fmt.Sprint(body), "PRIVATE")
			require.NotContains(t, fmt.Sprint(body), "main only")
		})
	}
}
