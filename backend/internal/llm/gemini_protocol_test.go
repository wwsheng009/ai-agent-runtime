package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestGeminiContextRolesAreMetadataDriven(t *testing.T) {
	const text = "Recent observations:\n- [ok] view"
	for _, metadata := range []types.Metadata{
		{types.MetadataKeyContextStage: "warm_memory"},
		{types.MetadataKeyContextStage: "fact_ledger"},
		{types.MetadataKeyContextStage: "compaction"},
		{types.MetadataKeyContextSnapshot: true},
		{"active_turn_compaction": true},
	} {
		history := []types.Message{
			*types.NewUserMessage("first"),
			*types.NewAssistantMessage(text), // A quoted heading is still an answer.
			{Role: "assistant", Content: text, Metadata: metadata},
		}
		cfg := adapter.RequestConfig{Messages: RuntimeMessagesToProtocolMessages(history, "gemini")}
		body := wireRequest(t, (&adapter.GeminiAdapter{}).BuildRequest(cfg))
		require.Equal(t, []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "first"}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": text}}},
		}, body["contents"], "metadata=%v", metadata)
		require.Equal(t, "assistant", history[2].Role)
	}
}

func TestGeminiStreamSignedToolCallRoundTrip(t *testing.T) {
	const thought = `{"text":"Checking.\n\n","thought":true}`
	const call = `{"functionCall":{"name":"shell","args":{"command":"pwd"},"id":"call_provider_42"},"thoughtSignature":"signature-on-call"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range []string{thought, call} {
			fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[%s]}}]}\n\n", part)
		}
		fmt.Fprintln(w, `data: {"candidates":[{"finishReason":"STOP"}]}`)
	}))
	defer server.Close()
	provider, err := NewProvider(&ProviderConfig{
		Name: "first", Type: "gemini", BaseURL: server.URL, APIPath: "/stream", DefaultModel: "gemini-4-neon-high",
	})
	require.NoError(t, err)
	req := &LLMRequest{Stream: true, Messages: []types.Message{*types.NewUserMessage("check status")}}
	resp, err := provider.Call(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, "call_provider_42", resp.ToolCalls[0].ID)
	require.Equal(t, "Checking.", resp.Reasoning)
	assistant := types.NewAssistantMessage(resp.Content)
	assistant.ToolCalls = resp.ToolCalls
	types.SetReasoningBlock(assistant.Metadata, resp.ReasoningBlock)
	req.Messages = append(req.Messages, *assistant, *types.NewToolMessage(resp.ToolCalls[0].ID, "result"))

	p := provider.(*ProviderWrapper)
	_, _, raw, _, err := p.buildStreamingBody(t.Context(), p.toChatRequest(req))
	require.NoError(t, err)
	var body struct {
		Contents []json.RawMessage `json:"contents"`
	}
	require.NoError(t, json.Unmarshal(raw, &body))
	require.Len(t, body.Contents, 3)
	assert.JSONEq(t, `{"role":"model","parts":[`+thought+`,`+call+`]}`, string(body.Contents[1]))
	assert.JSONEq(t, `{"role":"user","parts":[{"functionResponse":{
		"id":"call_provider_42","name":"shell","response":{"content":"result"}
	}}]}`, string(body.Contents[2]))

	// The next route can see the tool exchange, not the first route's
	// thought summary or signature.
	cfg := (RequestView{History: req.Messages, Protocol: "gemini", ProviderName: "second", Model: "gemini-4-neon-high"}).Project()
	require.NoError(t, cfg.ProjectionError)
	replayed := wireArrayField(t, wireRequest(t, p.adapter.BuildRequest(cfg)), "contents")
	require.Len(t, replayed, 3)
	require.JSONEq(t, `{"role":"model","parts":[{"functionCall":{
		"name":"shell","args":{"command":"pwd"},"id":"call_provider_42"
	}}]}`, wireText(replayed[1]))
	require.JSONEq(t, string(body.Contents[2]), wireText(replayed[2]))
}

func TestGeminiSignedAnswerStaysOnOriginalRoute(t *testing.T) {
	const answer = `{"text":"answer","thoughtSignature":"signature-from-A"}`
	provider, err := NewProvider(&ProviderConfig{Name: "first", Type: "gemini", BaseURL: "http://localhost"})
	require.NoError(t, err)
	p := provider.(*ProviderWrapper)
	raw := `{"candidates":[{"content":{"parts":[` + answer + `]}}]}`
	msg, err := p.adapter.HandleResponse(false, strings.NewReader(raw), adapter.StreamCallbacks{})
	require.NoError(t, err)
	msg = p.normalizeAssistantMessage("model-A", msg)
	assistant := types.NewAssistantMessage("answer")
	types.SetReasoningBlock(assistant.Metadata, ReasoningBlockFromAssistantMessage(msg))
	history := []types.Message{*types.NewUserMessage("question"), *assistant, *types.NewUserMessage("followup")}
	project := func(provider, model, scope string) string {
		t.Helper()
		cfg := (RequestView{History: history, Protocol: "gemini", ProviderName: provider, Model: model, ReplayScope: scope}).Project()
		require.NoError(t, cfg.ProjectionError)
		contents := wireArrayField(t, wireRequest(t, p.adapter.BuildRequest(cfg)), "contents")
		require.Len(t, contents, 3)
		return wireText(contents[1])
	}
	const portable = `{"role":"model","parts":[{"text":"answer"}]}`
	scope := p.nativeReplayScope("model-A")
	require.NotEmpty(t, scope)
	require.JSONEq(t, portable, project("second", "model-A", scope))
	require.JSONEq(t, portable, project("first", "model-B", scope))
	for _, other := range []string{
		"", NativeReplayScope("first", "model-A", "http://localhost", "", "", "other"),
		NativeReplayScope("first", "model-A", "http://elsewhere", "", "", ""),
	} {
		require.JSONEq(t, portable, project("first", "model-A", other))
	}
	require.JSONEq(t, `{"role":"model","parts":[`+answer+`]}`, project("first", "model-A", scope))
}

func TestGeminiStreamParallelSignaturesAndOptionalIDs(t *testing.T) {
	const parts = `[
		{"functionCall":{"name":"lookup","args":{"q":"one"}},"thoughtSignature":"sig-one"},
		{"functionCall":{"name":"lookup","args":{"q":"two"},"id":"actual-id"},"thoughtSignature":"sig-two"}
	]`
	a := &adapter.GeminiAdapter{}
	sse := `data: {"candidates":[{"content":{"parts":` + strings.ReplaceAll(parts, "\n", "") + `},"finishReason":"STOP"}]}`
	msg, err := a.HandleResponse(true, strings.NewReader(sse), adapter.StreamCallbacks{})
	require.NoError(t, err)
	calls := decodeSliceOfMaps(msg["tool_calls"])
	require.Len(t, calls, 2)
	require.Equal(t, "call_0", calls[0]["id"])
	require.Equal(t, "actual-id", calls[1]["id"])
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = []types.ToolCall{
		{ID: "call_0", Name: "lookup", Args: map[string]any{"q": "one"}},
		{ID: "actual-id", Name: "lookup", Args: map[string]any{"q": "two"}},
	}
	block := ReasoningBlockFromAssistantMessage(msg)
	require.NotNil(t, block)
	block.Provider = "first"
	block.Metadata["gemini_model"] = "model-A"
	types.SetReasoningBlock(assistant.Metadata, block)
	history := []types.Message{
		*types.NewUserMessage("parallel"), *assistant,
		*types.NewToolMessage("actual-id", "two"), *types.NewToolMessage("call_0", "one"),
	}
	// Restoring the session decodes gemini_parts as []any.
	raw, err := json.Marshal(history)
	require.NoError(t, err)
	var restored []types.Message
	require.NoError(t, json.Unmarshal(raw, &restored))
	project := func(provider, model string) []any {
		t.Helper()
		cfg := (RequestView{History: restored, Protocol: "gemini", ProviderName: provider, Model: model}).Project()
		require.NoError(t, cfg.ProjectionError)
		contents := wireArrayField(t, wireRequest(t, a.BuildRequest(cfg)), "contents")
		require.Len(t, contents, 3)
		return contents
	}
	contents := project("first", "model-A")
	// One result turn in call order, even when identical tools finish in
	// reverse order and only one of the calls has a provider ID.
	require.JSONEq(t, `{"role":"model","parts":`+parts+`}`, wireText(contents[1]))
	require.JSONEq(t, `{"role":"user","parts":[
		{"functionResponse":{"name":"lookup","response":{"content":"one"}}},
		{"functionResponse":{"id":"actual-id","name":"lookup","response":{"content":"two"}}}
	]}`, wireText(contents[2]))
	// Changing routes discards signatures, not the distinction between
	// provider IDs and local placeholders. Switching back must be lossless.
	for _, other := range [][]any{project("second", "model-A"), project("first", "model-B")} {
		require.JSONEq(t, `{"role":"model","parts":[
			{"functionCall":{"name":"lookup","args":{"q":"one"}}},
			{"functionCall":{"name":"lookup","args":{"q":"two"},"id":"actual-id"}}
		]}`, wireText(other[1]))
		require.Equal(t, contents[2], other[2])
	}
	require.Equal(t, contents, project("first", "model-A"))
	require.Equal(t, "actual-id", restored[2].ToolCallID)
	require.Equal(t, "call_0", restored[3].ToolCallID)
}

func TestGeminiUnsignedCallKeepsLocalIDOffWire(t *testing.T) {
	const call = `{"functionCall":{"name":"lookup","args":{"q":"one"}}}`
	const response = `{"candidates":[{"content":{"parts":[` + call + `]},"finishReason":"STOP"}]}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			a := &adapter.GeminiAdapter{}
			raw := response
			if stream {
				raw = "data: " + raw + "\n\n"
			}
			msg, err := a.HandleResponse(stream, strings.NewReader(raw), adapter.StreamCallbacks{})
			require.NoError(t, err)
			calls := decodeSliceOfMaps(msg["tool_calls"])
			require.Len(t, calls, 1)
			require.Equal(t, "call_0", calls[0]["id"])
			assistant := types.NewAssistantMessage("")
			assistant.ToolCalls = []types.ToolCall{{ID: "call_0", Name: "lookup", Args: map[string]any{"q": "one"}}}
			types.SetReasoningBlock(assistant.Metadata, ReasoningBlockFromAssistantMessage(msg))
			cfg := (RequestView{Protocol: "gemini", History: []types.Message{
				*types.NewUserMessage("search"), *assistant, *types.NewToolMessage("call_0", "found"),
			}}).Project()
			require.NoError(t, cfg.ProjectionError)
			contents := wireArrayField(t, wireRequest(t, a.BuildRequest(cfg)), "contents")
			require.Len(t, contents, 3)
			require.JSONEq(t, `{"role":"model","parts":[`+call+`]}`, wireText(contents[1]))
			require.JSONEq(t, `{"role":"user","parts":[{"functionResponse":{
				"name":"lookup","response":{"content":"found"}
			}}]}`, wireText(contents[2]))
		})
	}
}

func TestGeminiParallelBatchDoesNotAbsorbNextExchange(t *testing.T) {
	history := []types.Message{
		*types.NewUserMessage("start"),
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "a", Name: "first"}, {ID: "b", Name: "second"}}},
		*types.NewToolMessage("b", "two"), *types.NewToolMessage("a", "one"),
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "a", Name: "third"}}},
		*types.NewToolMessage("a", "three"),
	}
	cfg := (RequestView{History: history, Protocol: "gemini"}).Project()
	require.NoError(t, cfg.ProjectionError)
	body := wireRequest(t, (&adapter.GeminiAdapter{}).BuildRequest(cfg))
	contents := wireArrayField(t, body, "contents")
	require.Len(t, contents, 5)
	require.JSONEq(t, `{"role":"user","parts":[
		{"functionResponse":{"id":"a","name":"first","response":{"content":"one"}}},
		{"functionResponse":{"id":"b","name":"second","response":{"content":"two"}}}
	]}`, wireText(contents[2]))
	require.JSONEq(t, `{"role":"user","parts":[
		{"functionResponse":{"id":"a","name":"third","response":{"content":"three"}}}
	]}`, wireText(contents[4]))
}

func TestGeminiToolResponseIsSerializedAsFunctionResponse(t *testing.T) {
	message := providerMessageToAdapterMessage(Message{
		Role:       "tool",
		Content:    `{"ok":true}`,
		ToolCallID: "call_0",
		Metadata:   map[string]interface{}{"tool_name": "lookup"},
	}, "gemini", "mdkj_gemini", "gemini-3.8-flash", "")

	if message["role"] != "user" {
		t.Fatalf("Gemini function response role = %#v, want user", message["role"])
	}
	parts, ok := message["parts"].([]map[string]interface{})
	if !ok || len(parts) != 1 {
		t.Fatalf("Gemini function response parts = %#v", message["parts"])
	}
	response, ok := parts[0]["functionResponse"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing functionResponse part: %#v", parts[0])
	}
	if response["name"] != "lookup" {
		t.Fatalf("functionResponse.name = %#v, want lookup", response["name"])
	}
	payload, _ := response["response"].(map[string]interface{})
	if payload["content"] != `{"ok":true}` {
		t.Fatalf("functionResponse payload = %#v", payload)
	}
}

func TestGeminiToolDefinitionsUseFunctionDeclarationsContainer(t *testing.T) {
	defs := []types.ToolDefinition{{
		Name:        "lookup",
		Description: "search for a value",
		Parameters:  map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
	}}
	got, ok := BuildToolDefinitionsForRequest(defs, "gemini", "gemini-3.8-flash", nil, false).([]map[string]interface{})
	if !ok || len(got) != 1 {
		t.Fatalf("Gemini tool definitions = %#v", got)
	}
	declarations, ok := got[0]["functionDeclarations"].([]map[string]interface{})
	if !ok || len(declarations) != 1 || declarations[0]["name"] != "lookup" {
		t.Fatalf("Gemini functionDeclarations = %#v", got[0]["functionDeclarations"])
	}
}
