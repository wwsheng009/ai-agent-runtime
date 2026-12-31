package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type matrixRoute struct{ target *llm.SelectedResource }

func (r matrixRoute) SelectResource(llm.RetryInfo) (*llm.SelectedResource, error) {
	return r.target, nil
}
func (matrixRoute) RecordResult(*llm.SelectedResource, bool, error, int, int64) {}

func matrixResponse(protocol string, stream bool) string {
	const gemini = `{"candidates":[{"content":{"role":"model","parts":[{"text":"window-ok"}]},"finishReason":"STOP"}]}`
	if !stream {
		switch protocol {
		case "openai":
			return `{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":"window-ok"},"finish_reason":"stop"}]}`
		case "anthropic":
			return `{"type":"message","role":"assistant","content":[{"type":"text","text":"window-ok"}],"stop_reason":"end_turn"}`
		case "codex":
			return `{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"window-ok"}]}]}`
		case "gemini":
			return gemini
		}
	}
	switch protocol {
	case "openai":
		return `data: {"choices":[{"index":0,"delta":{"content":"window-"}}]}

data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}

data: [DONE]

`
	case "anthropic":
		return `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","role":"assistant","content":[]}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"window-ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

event: message_stop
data: {"type":"message_stop"}

`
	case "codex":
		return `event: response.created
data: {"type":"response.created","response":{"id":"resp_1"}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant","content":[]}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","output_index":0,"delta":"window-ok"}

event: response.completed
data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}

`
	case "gemini":
		return "data: " + gemini + "\n\n"
	}
	panic("unknown fixture protocol")
}

func matrixComplete(t *testing.T, entry, protocol string, server *httptest.Server, req *llm.LLMRequest) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var codex agentconfig.CodexConfig
	if protocol == "codex" {
		codex.SupportsWebsockets = new(false)
	}
	var reply *llm.LLMResponse
	var err error
	switch entry {
	case "direct":
		provider, makeErr := llm.NewProvider(&llm.ProviderConfig{
			Name: "fixture", Type: protocol, BaseURL: server.URL, APIKey: "test", Codex: codex,
		})
		require.NoError(t, makeErr)
		reply, err = provider.Call(ctx, req)
	case "gateway":
		client := llm.NewGatewayClient(matrixRoute{&llm.SelectedResource{
			Provider: &llm.ProviderResource{Name: "fixture", Type: protocol, BaseURL: server.URL, Codex: codex},
			KeyValue: "test", Model: req.Model,
		}}, req.Model)
		client.SetMaxRetries(0)
		reply, err = client.Call(ctx, req)
	case "cli":
		a, makeErr := adapter.NewAdapter(protocol)
		require.NoError(t, makeErr)
		session := &ChatSession{
			ProviderName: "fixture", Model: req.Model, Adapter: a,
			Provider:   agentconfig.Provider{Protocol: protocol, BaseURL: server.URL, Codex: codex},
			BaseURL:    server.URL + strings.ReplaceAll(a.GetAPIPath(), "{model}", req.Model),
			HTTPClient: server.Client(), NoInteractive: true, cancelCtx: ctx,
		}
		turn, callErr := (&aicliProviderTurnExecutor{session: session}).Complete(ctx, chatcore.ProviderTurnRequest{
			Session: req.Session, Messages: req.Messages, Tools: req.Tools, Stream: req.Stream,
		})
		require.NoError(t, callErr)
		return turn.Message.Content
	}
	require.NoError(t, err)
	return reply.Content
}

func TestRequestWindowAccountReplay(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			wire := make(chan string, 5)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				wire <- string(body)
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				io.WriteString(w, strings.Replace(matrixResponse("gemini", stream),
					`"text":"window-ok"`, `"text":"window-ok","thoughtSignature":"signed-A"`, 1))
			}))
			defer server.Close()
			a := &adapter.GeminiAdapter{}
			s := &ChatSession{
				ProviderName: "fixture", Model: "gemini-test", Adapter: a,
				Provider: agentconfig.Provider{Protocol: "gemini", BaseURL: server.URL,
					APIKeys: []string{"one", "two"}, Headers: map[string]string{"X-Account": "tenant"}},
				BaseURL:    server.URL + strings.ReplaceAll(a.GetAPIPath(), "{model}", "gemini-test"),
				HTTPClient: server.Client(), NoInteractive: true, cancelCtx: t.Context(),
			}
			require.Empty(t, chatNativeReplayScope(s.ProviderName, s.Provider, s.Model))
			req := chatcore.ProviderTurnRequest{Stream: stream, Messages: []types.Message{*types.NewUserMessage("start")}}
			send := func(route *ChatSession) (*chatcore.ProviderTurnResponse, string) {
				t.Helper()
				resp, err := (&aicliProviderTurnExecutor{session: s, route: route}).Complete(t.Context(), req)
				require.NoError(t, err)
				return resp, <-wire
			}
			first := freezeChatRoute(s)
			resp, _ := send(first)
			req.Messages = append(req.Messages, *resp.Message, *types.NewUserMessage("continue"))
			for _, change := range []func(*ChatSession){
				func(r *ChatSession) { r.Provider.APIKeys = []string{"different"} },
				func(r *ChatSession) { r.Provider.Headers = map[string]string{"X-Account": "different"} },
			} {
				other := freezeChatRoute(first)
				change(other)
				_, body := send(other)
				require.Contains(t, body, "window-ok")
				require.NotContains(t, body, "signed-A")
			}
			_, body := send(first)
			require.Equal(t, 1, strings.Count(body, "signed-A"))
			require.NotContains(t, body, "native_replay_scope")
		})
	}
}

func TestRequestWindowHTTPMatrix(t *testing.T) {
	history := []types.Message{
		*types.NewSystemMessage("fixture-instruction"),
		*types.NewUserMessage("fixture-first"),
		{Role: "user", ContentParts: []types.ContentPart{
			{Type: types.ContentPartText, Text: "before-image"},
			{Type: types.ContentPartImage, ImageURL: "data:image/png;base64,YWJj"},
			{Type: types.ContentPartText, Text: "after-image"},
		}},
		*types.NewUserMessage("fixture-last"),
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "call_first", Name: "query", Args: map[string]any{"idx": 1}},
			{ID: "call_last", Name: "query", Args: map[string]any{"idx": 2}},
		}},
		*types.NewToolMessage("call_last", "second-result"),
		*types.NewToolMessage("call_first", "first-result"),
	}
	tools := []types.ToolDefinition{{Name: "query", Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"idx": map[string]any{"type": "integer"}},
	}}}
	snapshot := func() string {
		b, err := json.Marshal([]any{history, tools})
		require.NoError(t, err)
		return string(b)
	}
	before := snapshot()
	progress := historyguard.RequestProgress{SessionID: "fixture-session"}
	binding := progress.BindRequest("fixture", "fixture-model", history)
	item := progress.CommitRequest(binding).Get("fixture", "fixture-model")
	require.Equal(t, historyguard.Progress{Left: 3, Right: 1, Total: 4, Limit: 80, Unit: "turn", SplitKnown: true},
		historyguard.SelectProgress(item, "turn", 80))
	for _, entry := range []string{"direct", "gateway", "cli"} {
		for _, protocol := range []string{"openai", "anthropic", "codex", "gemini"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", entry, protocol, stream), func(t *testing.T) {
					var wire, uri string
					attempts := 0
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						b, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
						}
						wire, uri = string(b), r.URL.RequestURI()
						attempts++
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
						} else {
							w.Header().Set("Content-Type", "application/json")
						}
						fmt.Fprint(w, matrixResponse(protocol, stream))
					}))
					defer server.Close()
					req := &llm.LLMRequest{
						Model: "fixture-model", Messages: history, Tools: tools, Stream: stream,
						Session:  llm.SessionContext{ThreadID: "fixture-session", TurnID: "fixture-turn"},
						Metadata: map[string]any{"session_id": "fixture-session", "prompt_cache_key": "fixture-session"},
					}
					require.Equal(t, "window-ok", matrixComplete(t, entry, protocol, server, req))
					server.Close()
					require.Equal(t, 1, attempts)
					require.Equal(t, before, snapshot())
					assertMatrixWire(t, entry, protocol, stream, wire, uri)
				})
			}
		}
	}
}

func assertMatrixWire(t *testing.T, entry, protocol string, stream bool, wire, uri string) {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(wire), &body))
	key, _ := body["prompt_cache_key"].(string)
	switch {
	case protocol != "codex" && protocol != "openai":
		require.NotContains(t, body, "prompt_cache_key")
	case entry == "gateway":
		require.True(t, strings.HasPrefix(key, "gw_"), key)
	default:
		require.Equal(t, "fixture-session", key)
	}
	if protocol == "gemini" {
		endpoint := ":generateContent"
		if stream {
			endpoint = ":streamGenerateContent?alt=sse"
		}
		require.Contains(t, uri, endpoint)
	} else {
		got, _ := body["stream"].(bool)
		require.Equal(t, stream, got)
	}
	last := -1
	order := []string{"fixture-first", "before-image", "YWJj", "after-image", "fixture-last"}
	resultIDs := []string{"call_last", "call_first"}
	if protocol == "gemini" {
		// Gemini pairs functionResponse parts positionally in one user
		// turn, even for providers which also return optional IDs.
		resultIDs = []string{"call_first", "call_last"}
		contents := body["contents"].([]any)
		responses := contents[len(contents)-1].(map[string]any)
		require.Equal(t, "user", responses["role"])
		require.Len(t, responses["parts"], 2)
	}
	for _, id := range resultIDs {
		order = append(order, map[string]string{"call_last": "second-result", "call_first": "first-result"}[id])
	}
	for _, part := range order {
		require.Equal(t, 1, strings.Count(wire, part), wire)
		at := strings.Index(wire, part)
		require.Greater(t, at, last, wire)
		last = at
	}
	require.Contains(t, wire, "fixture-instruction")
	require.NotEmpty(t, body["tools"])
	require.NotContains(t, wire, historyguard.RequestProgressKey)
	// Check each result's enclosing block rather than merely counting IDs:
	// both parallel calls have the same name and the results arrive reversed.
	var calls, results []string
	var inspect func(any)
	inspect = func(value any) {
		switch node := value.(type) {
		case []any:
			for _, item := range node {
				inspect(item)
			}
		case map[string]any:
			for _, field := range []string{"call_id", "tool_call_id", "tool_use_id", "id"} {
				id, _ := node[field].(string)
				if id != "call_first" && id != "call_last" {
					continue
				}
				raw, err := json.Marshal(node)
				require.NoError(t, err)
				text := string(raw)
				if strings.Contains(text, "-result") {
					results = append(results, id)
					require.Contains(t, text, map[string]string{"call_last": "second-result", "call_first": "first-result"}[id])
				} else {
					calls = append(calls, id)
					require.Contains(t, text, "query")
					require.Contains(t, text, "idx")
				}
				return
			}
			for _, child := range node {
				inspect(child)
			}
		}
	}
	inspect(body)
	require.Equal(t, []string{"call_first", "call_last"}, calls)
	require.Equal(t, resultIDs, results)
}
