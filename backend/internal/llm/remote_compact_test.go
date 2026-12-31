package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestResolveCompactURLDedupesVersionPrefixInBaseURL(t *testing.T) {
	got := resolveCompactURL("https://api.example.com/v1", "", "/v1/responses/compact")

	assert.Equal(t, "https://api.example.com/v1/responses/compact", got)
}

func TestRequestViewNativeCheckpointReplayScope(t *testing.T) {
	r, err := decodeCodexRemoteCompactResponse(remoteCompactTestHistory(), []byte(`{
		"output":[{"type":"compaction","encrypted_content":"private-item"}]
	}`))
	require.NoError(t, err)
	scope := NativeReplayScope("a", "m", "endpoint", "", "", "one")
	other := NativeReplayScope("a", "m", "endpoint", "", "", "two")
	view := RequestView{Model: "m", History: r.ReplacementHistory, Protocol: "codex"}
	require.ErrorContains(t, view.Project().ProjectionError, "no portable summary")
	r.bindReplayScope(scope)
	view.ReplayScope = other
	require.ErrorContains(t, view.Project().ProjectionError, "no portable summary")
	msg := &r.ReplacementHistory[len(r.ReplacementHistory)-1]
	msg.Content = "portable text"
	msg.Metadata["portable_checkpoint"] = true
	for _, protocol := range []string{"codex", "openai", "gemini", "anthropic", "codex"} {
		view.Protocol = protocol
		if protocol == "openai" {
			view.ReplayScope = scope
		}
		cfg := view.Project()
		require.NoError(t, cfg.ProjectionError)
		a, err := adapter.NewAdapter(protocol)
		require.NoError(t, err)
		body, err := json.Marshal(a.BuildRequest(cfg))
		require.NoError(t, err)
		if protocol == "codex" && scope == view.ReplayScope {
			require.Contains(t, string(body), "private-item")
			require.NotContains(t, string(body), "portable text")
		} else {
			require.NotContains(t, string(body), "private-item")
			require.Contains(t, string(body), "portable text")
		}
		require.NotContains(t, string(body), scope)
	}
}

func TestProviderWrapperRemoteCompactCodexUsesCompactEndpointAndBuildsReplayableHistory(t *testing.T) {
	var capturedPath string
	var capturedBody map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"output": [
				{
					"type": "compaction",
					"encrypted_content": "opaque-token-1"
				}
			]
		}`)
	}))
	defer server.Close()

	provider := &ProviderWrapper{
		config: &ProviderConfig{
			Type:    "codex",
			APIKey:  "test-key",
			BaseURL: server.URL,
			Timeout: 5 * time.Second,
		},
		adapter:   &adapter.CodexAdapter{},
		tokenizer: NewTokenizer("openai"),
	}

	response, err := provider.RemoteCompact(context.Background(), RemoteCompactRequest{
		SessionID: "session-remote-compact-1",
		Model:     "gpt-5.4",
		History:   remoteCompactTestHistory(),
	})
	require.NoError(t, err)
	require.NotNil(t, response)

	assert.Equal(t, "/v1/responses/compact", capturedPath)
	assert.Equal(t, "gpt-5.4", capturedBody["model"])
	assert.Equal(t, "session-remote-compact-1", capturedBody["prompt_cache_key"])
	assert.False(t, capturedBody["parallel_tool_calls"].(bool))
	require.Empty(t, decodeSliceOfMaps(capturedBody["tools"]))

	require.Len(t, response.ReplacementHistory, 2)
	assert.Equal(t, "system", response.ReplacementHistory[0].Role)
	assert.Equal(t, "assistant", response.ReplacementHistory[1].Role)
	assert.Equal(t, remoteCompactPlaceholder, response.ReplacementHistory[1].Content)
	assert.Equal(t, "compaction", response.ReplacementHistory[1].Metadata["context_stage"])
	assert.Equal(t, "native", response.ReplacementHistory[1].Metadata["compact_mode"])

	reasoning := types.GetReasoningBlock(response.ReplacementHistory[1].Metadata)
	require.NotNil(t, reasoning)
	assert.Equal(t, "openai_responses", reasoning.Format)
	assert.True(t, reasoning.ReplayRequired)
	assert.True(t, reasoning.Streamable)
	assert.Equal(t, types.ReasoningVisibilityOpaque, reasoning.Visibility)

	outputItems := canonicalizeCodexOutputItems(reasoning.Metadata[reasoningMetadataCodexOutputItemsKey])
	require.Len(t, outputItems, 1)
	assert.Equal(t, "compaction", outputItems[0]["type"])
	assert.Equal(t, "opaque-token-1", outputItems[0]["encrypted_content"])
}

func TestRemoteCompactReplayFeedsCompactionItemBackIntoCodexInput(t *testing.T) {
	response, err := decodeCodexRemoteCompactResponse(remoteCompactTestHistory(), []byte(`{
		"output": [
			{
				"type": "compaction",
				"encrypted_content": "opaque-token-2"
			}
		]
	}`))
	require.NoError(t, err)
	require.NotNil(t, response)

	req := RemoteCompactRequest{History: response.ReplacementHistory, SessionID: "session-remote-compact-2"}
	_, err = req.buildBody("gpt-5.4", "", adapter.CodexIdentityMetadata{}, true)
	require.ErrorContains(t, err, "no portable summary")
	scope := NativeReplayScope("a", "gpt-5.4", "endpoint", "", "", "one")
	response.bindReplayScope(scope)
	request, err := req.buildBody("gpt-5.4", scope, adapter.CodexIdentityMetadata{}, true)
	require.NoError(t, err)
	inputItems := decodeSliceOfMaps(request["input"])
	require.Len(t, inputItems, 1)
	assert.Equal(t, "compaction", inputItems[0]["type"])
	assert.Equal(t, "opaque-token-2", inputItems[0]["encrypted_content"])
	assert.Equal(t, "session-remote-compact-2", request["prompt_cache_key"])
}

func TestCodexRemoteCompactPreservesNativeCheckpointOnlyForResponses(t *testing.T) {
	for _, kind := range []string{"compaction", "compaction_summary", "context_compaction"} {
		t.Run(kind, func(t *testing.T) {
			body := fmt.Sprintf(`{"output":[
				{"type":"%s","id":"cmp_original","encrypted_content":"opaque-checkpoint","internal_chat_message_metadata_passthrough":{"turn_id":"native-turn","content_token_count":100}},
				{"type":"message","id":"msg_original","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"visible"}]}
			]}`, kind)
			response, err := decodeCodexRemoteCompactResponse(remoteCompactTestHistory(), []byte(body))
			require.NoError(t, err)
			scope := NativeReplayScope("a", "gpt-test", "endpoint", "", "", "one")
			response.bindReplayScope(scope)
			history := response.ReplacementHistory
			req := RemoteCompactRequest{History: history, SessionID: "session"}
			filtered, err := req.buildBody("gpt-test", scope, adapter.CodexIdentityMetadata{}, false)
			require.NoError(t, err)
			checkpoint := decodeSliceOfMaps(filtered["input"])[0]
			require.NotContains(t, checkpoint, "internal_chat_message_metadata_passthrough")
			require.Equal(t, "opaque-checkpoint", checkpoint["encrypted_content"])
			request, err := req.buildBody("gpt-test", scope, adapter.CodexIdentityMetadata{}, true)
			require.NoError(t, err)
			input := decodeSliceOfMaps(request["input"])
			require.Len(t, input, 2)
			want := kind
			if kind == "compaction_summary" {
				want = "compaction"
			}
			assert.Equal(t, want, input[0]["type"])
			assert.Equal(t, "cmp_original", input[0]["id"])
			assert.Equal(t, "opaque-checkpoint", input[0]["encrypted_content"])
			assert.Equal(t, map[string]interface{}{"turn_id": "native-turn"}, input[0]["internal_chat_message_metadata_passthrough"])
			assert.Equal(t, "msg_original", input[1]["id"])
			assert.Equal(t, "commentary", input[1]["phase"])
			// Switch protocols on a new user request, not an assistant prefill
			// (Anthropic deliberately removes the latter).
			history = append(history, *types.NewUserMessage("continue"))
			for _, protocol := range []string{"openai", "anthropic", "gemini"} {
				wire, err := json.Marshal(RuntimeMessagesToProtocolMessages(history, protocol))
				require.NoError(t, err)
				assert.Contains(t, string(wire), "visible", protocol)
				for _, native := range []string{"cmp_original", "msg_original", "opaque-checkpoint", "native-turn"} {
					assert.NotContains(t, string(wire), native, protocol)
				}
			}
		})
	}
	_, err := decodeCodexRemoteCompactResponse(remoteCompactTestHistory(), []byte(`{"output":[{"type":"context_compaction","id":"cmp_empty"}]}`))
	require.ErrorContains(t, err, "no replayable messages")
}

func TestBuildCodexRemoteCompactRequestOmitsEmptyPromptCacheKey(t *testing.T) {
	req := RemoteCompactRequest{History: remoteCompactTestHistory(), PromptCacheKey: "  "}
	request, err := req.buildBody("gpt-5.4", "", adapter.CodexIdentityMetadata{}, true)
	require.NoError(t, err)
	_, hasKey := request["prompt_cache_key"]
	assert.False(t, hasKey)
}

func TestCodexRemoteCompactRejectsPartialHistory(t *testing.T) {
	result, err := decodeCodexRemoteCompactResponse(remoteCompactTestHistory(), []byte(`{
		"status":"incomplete",
		"output":[{"type":"message","role":"user","content":[{"type":"input_text","text":"partial"}]}]
	}`))
	require.ErrorContains(t, err, "not completed")
	require.Nil(t, result)
}

func TestCodexRemoteCompactRespectsSelectedModelOptOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected native request %s", r.URL.Path)
	}))
	defer server.Close()
	cards := map[string]agentconfig.ModelCapabilitySpec{
		"alias":  {SupportsRemoteCompact: new(true)},
		"target": {SupportsRemoteCompact: new(false)},
	}
	provider := &ProviderWrapper{config: &ProviderConfig{
		Type: "codex", BaseURL: server.URL, ModelCapabilities: cards,
		ModelMappings: map[string]string{"alias": "target"},
	}, adapter: &adapter.CodexAdapter{}}
	gateway := NewGatewayClient(&gatewayTestResourceManager{selected: &SelectedResource{
		Provider: &ProviderResource{Type: "codex", BaseURL: server.URL, ModelCapabilities: cards},
		Model:    "target",
	}}, "alias")
	req := RemoteCompactRequest{Model: "alias", History: remoteCompactTestHistory()}
	_, err := provider.RemoteCompact(context.Background(), req)
	require.ErrorIs(t, err, ErrRemoteCompactUnsupported)
	_, err = gateway.RemoteCompact(context.Background(), req)
	require.ErrorIs(t, err, ErrRemoteCompactUnsupported)
	_, card, ok := provider.ResolveModelCapability("alias")
	require.True(t, ok)
	require.Equal(t, new(false), card.SupportsRemoteCompact)

	// Gateway resolution prefers the wire model; it must not drop a denial
	// on the requested name when returning the wire model to the runtime.
	cards["alias"], cards["target"] = cards["target"], cards["alias"]
	resolved, card, ok := gateway.ResolveModelCapability("alias")
	require.True(t, ok)
	require.Equal(t, "target", resolved)
	require.Equal(t, new(false), card.SupportsRemoteCompact)
}

func TestGatewayClientRemoteCompactCodexUsesSelectedProviderCompactEndpoint(t *testing.T) {
	var capturedPath string
	var capturedSession string
	var capturedBody map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedSession = r.Header.Get("Session-Id")
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"output": [
				{
					"type": "compaction",
					"encrypted_content": "opaque-token-3"
				}
			]
		}`)
	}))
	defer server.Close()

	rm := &gatewayTestResourceManager{
		selected: &SelectedResource{
			Provider: &ProviderResource{
				Name:    "codex_ee",
				Type:    "codex",
				BaseURL: server.URL,
				APIPath: "/custom/responses",
			},
			KeyValue: "test-key",
			Model:    "gpt-5.4-mini",
		},
	}
	client := NewGatewayClient(rm, "gpt-5.4-mini")

	response, err := client.RemoteCompact(context.Background(), RemoteCompactRequest{
		SessionID: "session-gateway-remote-compact",
		Model:     "gpt-5.4",
		History:   remoteCompactTestHistory(),
	})
	require.NoError(t, err)
	require.NotNil(t, response)

	assert.Equal(t, 1, rm.selectCalls)
	require.Len(t, rm.results, 1)
	assert.True(t, rm.results[0].success)
	assert.Equal(t, 200, rm.results[0].statusCode)

	assert.Equal(t, "/custom/responses/compact", capturedPath)
	assert.Equal(t, "gpt-5.4-mini", capturedBody["model"])
	assert.Regexp(t, `^gw_[0-9a-f]{60}$`, capturedSession)
	assert.Equal(t, capturedSession, capturedBody["prompt_cache_key"])
	require.Len(t, response.ReplacementHistory, 2)
	reasoning := types.GetReasoningBlock(response.ReplacementHistory[1].Metadata)
	require.NotNil(t, reasoning)
	outputItems := canonicalizeCodexOutputItems(reasoning.Metadata[reasoningMetadataCodexOutputItemsKey])
	require.Len(t, outputItems, 1)
	assert.Equal(t, "opaque-token-3", outputItems[0]["encrypted_content"])
}

func TestGatewayRemoteCompactFailureSingleSelection(t *testing.T) {
	requests := make(chan identityWire, 4)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		assert.Equal(t, "/selected/responses/compact", req.URL.Path)
		request := identityWire{Header: req.Header.Clone()}
		assert.NoError(t, json.NewDecoder(req.Body).Decode(&request))
		requests <- request
		http.Error(writer, `{"error":{"message":"temporarily unavailable"}}`, http.StatusServiceUnavailable)
	}))
	defer server.Close()
	resources := &gatewayTestResourceManager{selected: &SelectedResource{Model: "target", Provider: &ProviderResource{
		Name: "chosen", Type: "codex", BaseURL: server.URL, APIPath: "/selected/responses",
		Config: &agentconfig.Provider{Codex: agentconfig.CodexConfig{IdentityMode: "full"}},
	}}}
	session := SessionForTurn("thread", "turn", nil, SessionContext{}).AtEpoch(4)
	session.Compaction = CompactionContext{Trigger: "automatic", Implementation: "native", Phase: "mid_turn", Reason: "context_limit"}
	_, err := NewGatewayClient(resources, "alias").RemoteCompact(t.Context(), RemoteCompactRequest{
		SessionID: "thread", Session: session, Model: "alias", History: remoteCompactTestHistory(),
	})
	require.Error(t, err)
	require.Equal(t, 1, resources.selectCalls)
	require.Len(t, resources.results, 1)
	require.Equal(t, http.StatusServiceUnavailable, resources.results[0].statusCode)
	require.Len(t, requests, 1)
	request := <-requests
	require.Regexp(t, `^gw_[0-9a-f]{60}$`, request.Key)
	require.Equal(t, request.Key, request.Header.Get("Session-Id"))
	require.Equal(t, "thread:4", request.Header.Get("X-Codex-Window-Id"))
	require.Equal(t, "turn", request.Client["turn_id"])
	require.JSONEq(t, request.Client["x-codex-turn-metadata"], request.Header.Get("X-Codex-Turn-Metadata"))
}

func remoteCompactTestHistory() []types.Message {
	return []types.Message{
		*types.NewSystemMessage("You are a helpful assistant."),
		*types.NewUserMessage("Inspect the runtime wiring."),
		*types.NewAssistantMessage("I will review the provider integration."),
	}
}
