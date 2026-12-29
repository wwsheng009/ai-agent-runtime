package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCodexTurnDirectAndGateway(t *testing.T) {
	for _, gateway := range []bool{false, true} {
		t.Run(fmt.Sprintf("gateway=%t", gateway), func(t *testing.T) {
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := count.Add(1)
				want := ""
				if n == 2 || n == 3 {
					want = "route-1"
				}
				if got := r.Header.Get(codexTurnHeader); got != want {
					t.Errorf("request %d: token = %q, want %q", n, got, want)
				}
				body, _ := io.ReadAll(r.Body)
				if !strings.HasPrefix(string(body), `{"model":"gpt-test","stream":`) || strings.Contains(string(body), "route-") {
					t.Errorf("unexpected body: %s", body)
				}
				var wire struct {
					Key string `json:"prompt_cache_key"`
				}
				if err := json.Unmarshal(body, &wire); err != nil || wire.Key == "" || r.Header.Get("Session-Id") != wire.Key || gateway != strings.HasPrefix(wire.Key, "gw_") {
					t.Errorf("wrong session affinity: gateway=%t, key=%q, header=%q", gateway, wire.Key, r.Header.Get("Session-Id"))
				}
				if !gateway || n != 1 {
					w.Header().Set(codexTurnHeader, fmt.Sprintf("route-%d", n))
				}
				const result = `{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
				if strings.Contains(string(body), `"stream":true`) {
					w.Header().Set("Content-Type", "text/event-stream")
					if gateway {
						fmt.Fprintf(w, "data: {\"type\":\"codex.response.metadata\",\"headers\":{\"x-codex-turn-state\":\"route-%d\"}}\n\n", n)
					}
					fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", result)
				} else {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, result)
				}
			}))
			defer server.Close()
			provider, err := NewProvider(&ProviderConfig{Name: "p", Type: "codex", BaseURL: server.URL, APIKey: "test", DefaultModel: "gpt-test"})
			require.NoError(t, err)
			call := provider.Call
			if gateway {
				selected := &SelectedResource{Model: "gpt-test", KeyValue: "test", Provider: &ProviderResource{Name: "p", Type: "codex", BaseURL: server.URL}}
				call = NewGatewayClient(staticGatewayResourceManager{selected}, "gpt-test").Call
			}
			var turn, next CodexTurnState
			for _, state := range []*CodexTurnState{&turn, &turn, &turn, &next} {
				ctx := state.WithContext(context.Background())
				resp, err := call(ctx, &LLMRequest{
					Model: "gpt-test", Messages: []types.Message{{Role: "user", Content: "hello"}}, Stream: count.Load() != 1,
					Metadata: map[string]interface{}{"prompt_cache_key": "cache-key"},
				})
				require.NoError(t, err)
				require.Equal(t, "ok", resp.Content)
			}
			require.EqualValues(t, 4, count.Load())
		})
	}
}

func TestCodexTurnMetadataFrames(t *testing.T) {
	var turn CodexTurnState
	route := codexTurnRoute{state: &turn}
	frame, kind := route.webSocketEventFrame([]byte(`{"type":"response.metadata","headers":{"X-Codex-Turn-State":"bad\r\nheader","other":"keep"}}`))
	require.Equal(t, "response.metadata", kind)
	require.Empty(t, route.token())
	require.NotContains(t, frame, "bad")
	require.Contains(t, frame, "keep")
	frame, _ = route.webSocketEventFrame([]byte(`{"type":"codex.response.metadata","headers":{"x-codex-turn-state":"ws-route"}}`))
	require.Equal(t, "ws-route", route.token())
	require.NotContains(t, frame, "ws-route")

	large := "data: " + strings.Repeat("z", 128*1024) + "\n\n"
	const notMetadata = "data: {\"type\":\"response.function_call_arguments.delta\",\"headers\":{\"x-codex-turn-state\":\"ignored\"}}\n\n"
	const metadata = "event: response.metadata\r\ndata: {\"headers\":\r\ndata: {\"x-codex-turn-state\":\"sse-route\",\"other\":\"keep\"}}\r\n\r\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		io.WriteString(w, notMetadata+large+metadata+"data: [DONE]")
	}))
	defer server.Close()
	req, err := http.NewRequestWithContext(turn.WithContext(context.Background()), http.MethodPost, server.URL, nil)
	require.NoError(t, err)
	httpRoute := codexRouteFor(req, "codex", "p", "m")
	resp, err := httpRoute.client(server.Client(), req).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "sse-route", httpRoute.token())
	require.NotContains(t, string(data), "sse-route")
	require.True(t, strings.HasPrefix(string(data), notMetadata+large))
	require.True(t, strings.HasSuffix(string(data), "event: response.metadata\ndata: {\"headers\":{\"other\":\"keep\"}}\n\ndata: [DONE]"))
}

func TestCodexTurnIsolation(t *testing.T) {
	var turn CodexTurnState
	ctx := turn.WithContext(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.org/responses", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer test")
	route := codexRouteFor(req, "codex", "p", "m")
	response := &http.Response{StatusCode: 400, Header: http.Header{codexTurnHeader: {"one"}}}
	route.capture(response)
	require.Empty(t, route.token())
	response.StatusCode = 200
	route.capture(response)
	require.Equal(t, "one", route.token())
	for _, protocol := range []string{"openai", "anthropic", "gemini"} {
		require.Empty(t, codexRouteFor(req, protocol, "p", "m").token())
	}
	require.Empty(t, codexRouteFor(req, "codex", "p2", "m").token())
	require.Empty(t, codexRouteFor(req, "codex", "p", "m2").token())
	require.Empty(t, codexRouteFor(req.WithContext(context.Background()), "codex", "p", "m").token())
	other := req.Clone(ctx)
	other.URL.Path = "/another/responses"
	require.Empty(t, codexRouteFor(other, "codex", "p", "m").token())
	req.Header.Set("Authorization", "Bearer alternate")
	require.Empty(t, codexRouteFor(req, "codex", "p", "m").token())
}

func TestCodexTurnWebSocketHandshakeAndFrame(t *testing.T) {
	var count atomic.Int32
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := count.Add(1)
		want := ""
		if n == 2 {
			want = "sticky"
		}
		if got := r.Header.Get(codexTurnHeader); got != want {
			t.Errorf("handshake %d: got %q, want %q", n, got, want)
		}
		conn, err := upgrader.Upgrade(w, r, http.Header{codexTurnHeader: {"sticky"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, frame, err := conn.ReadMessage()
		if err != nil || !strings.HasPrefix(string(frame), `{"type":"response.create","model":"m","stream":true`) {
			t.Errorf("frame: %s, err: %v", frame, err)
		}
		var request struct {
			Metadata map[string]string `json:"client_metadata"`
		}
		if err := json.Unmarshal(frame, &request); err != nil || request.Metadata["x-codex-turn-state"] != "sticky" || request.Metadata["keep"] != "yes" {
			t.Errorf("metadata: %#v, err: %v", request.Metadata, err)
		}
		_ = conn.WriteJSON(map[string]interface{}{"type": "response.completed"})
	}))
	defer server.Close()
	prefer := true
	provider, err := NewProvider(&ProviderConfig{Type: "codex", BaseURL: server.URL, ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {PreferWebsockets: &prefer}}})
	require.NoError(t, err)
	var turn CodexTurnState
	for i := 0; i < 2; i++ {
		req, err := http.NewRequestWithContext(turn.WithContext(context.Background()), http.MethodPost, server.URL, nil)
		require.NoError(t, err)
		resp, err := provider.(*ProviderWrapper).doStreamingRequest(server.Client(), req, []byte(`{"input":[],"stream":true,"model":"m","client_metadata":{"keep":"yes"}}`), "m")
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		require.NoError(t, err)
		require.Empty(t, req.Header.Get(codexTurnHeader))
	}
	require.EqualValues(t, 2, count.Load())
}

func TestCodexTurnHistoryRejectionIsTerminal(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch count.Add(1) {
		case 3:
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"type\":\"error\",\"error\":{\"code\":\"invalid_vault_reference\",\"message\":\"history rejected\"}}\n\n")
		case 4, 5:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"code":400,"error":{"code":"invalid_vault_reference","message":"history rejected"}}`)
		default:
			http.Error(w, `{"error":{"code":"invalid_vault_reference","type":"invalid_request_error"}}`, http.StatusBadRequest)
		}
	}))
	defer server.Close()
	provider, err := NewProvider(&ProviderConfig{Type: "codex", BaseURL: server.URL, MaxRetries: 3})
	require.NoError(t, err)
	for i, stream := range []bool{true, false, true, false, true} {
		_, err = provider.Call(context.Background(), &LLMRequest{Model: "gpt-test", Messages: []types.Message{{Role: "user", Content: "hello"}}, Stream: stream})
		require.Error(t, err)
		require.EqualValues(t, i+1, count.Load())
		require.NotContains(t, err.Error(), "after retries")
		d := DiagnoseFailure(err)
		require.Equal(t, "UPSTREAM_HISTORY_REFERENCE_INVALID", d.ErrorCode)
		require.False(t, d.Retryable)
		require.Contains(t, d.NextAction, "new session")
		require.Equal(t, FailureCategoryProviderError, FailureCategoryFromErrorCode(d.ErrorCode))
	}
	require.False(t, IsHistoryRejection(fmt.Errorf(`HTTP 400: {"error":{"code":"invalid_encrypted_content"}}`)))
}

func TestCodexNativeHistoryRoundTripAndProtocolSwitch(t *testing.T) {
	const snapshot = `data: {"type":"response.completed","response":{"status":"completed","output":[` +
		`{"type":"reasoning","id":"rs_original","summary":[],"encrypted_content":"opaque-ref","internal_chat_message_metadata_passthrough":{"turn_id":"native-turn","create_time":1.5,"content_token_count":5}},` +
		`{"type":"function_call","id":"fc_server","call_id":"call_a","name":"view","arguments":"{}","namespace":"files","encrypted_function_args":["secret-arg"]},` +
		`{"type":"message","id":"msg_original","phase":"commentary","role":"assistant","content":[{"type":"output_text","text":"checking"}]},` +
		`{"type":"custom_tool_call","id":"ctc_server","call_id":"call_b","name":"patch","input":"patch text"}]}}`
	a := &adapter.CodexAdapter{}
	msg, err := a.HandleResponse(true, strings.NewReader(snapshot+"\n\n"), adapter.StreamCallbacks{})
	require.NoError(t, err)
	assistant := types.Message{Role: "assistant", Content: "checking", Metadata: types.NewMetadata(), ToolCalls: []types.ToolCall{
		{ID: "call_a", Name: "view", Args: map[string]interface{}{}},
		{ID: "call_b", Name: "patch", Args: map[string]interface{}{"input": "patch text"}},
	}}
	types.SetReasoningBlock(assistant.Metadata, ReasoningBlockFromAssistantMessage(msg))
	history := []types.Message{assistant, *types.NewToolMessage("call_b", "done"), *types.NewToolMessage("call_a", "ok")}
	for _, protocol := range []string{"openai", "anthropic", "gemini"} {
		converted, err := json.Marshal(RuntimeMessagesToProtocolMessages(history, protocol))
		require.NoError(t, err)
		for _, forbidden := range []string{"opaque-ref", "msg_original", "fc_server", "ctc_server", "response_output_items", "native-turn", "secret-arg"} {
			require.NotContains(t, string(converted), forbidden, protocol)
		}
		require.Contains(t, string(converted), "view", protocol)
	}
	request := a.BuildRequest(adapter.RequestConfig{Messages: RuntimeMessagesToProtocolMessages(history, "codex")})
	input := request["input"].([]map[string]interface{})
	require.Len(t, input, 6)
	for i, want := range []string{"rs_original", "fc_server", "msg_original", "ctc_server", "ctco_b", "fco_a"} {
		require.Equal(t, want, input[i]["id"], "input[%d]", i)
	}
	require.Equal(t, "opaque-ref", input[0]["encrypted_content"])
	require.Equal(t, map[string]interface{}{"turn_id": "native-turn", "create_time": 1.5}, input[0]["internal_chat_message_metadata_passthrough"])
	require.Equal(t, []interface{}{"secret-arg"}, input[1]["encrypted_function_args"])
	require.Equal(t, "files", input[1]["namespace"])
	require.Equal(t, "commentary", input[2]["phase"])
	require.NoError(t, adapter.ValidateCodexToolCallTrace(input))
}
