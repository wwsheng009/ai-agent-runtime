package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestProviderWrapperBuildURLDedupesVersionPrefixInBaseURL(t *testing.T) {
	provider := &ProviderWrapper{config: &ProviderConfig{BaseURL: "https://api.example.com/v1"}}

	assert.Equal(t, "https://api.example.com/v1/responses", provider.buildURL("/v1/responses", ""))
}

func TestProviderWrapperBuildURLExpandsGeminiModelPath(t *testing.T) {
	provider := &ProviderWrapper{config: &ProviderConfig{
		BaseURL: "https://mdkj.lol/",
		APIPath: "/v1beta/models/{model}:streamGenerateContent?alt=sse",
	}}

	assert.Equal(t,
		"https://mdkj.lol/v1beta/models/gemini-4-argon:streamGenerateContent?alt=sse",
		provider.buildURL("", "gemini-4-argon"),
	)
}

func TestProviderWrapperBuildURLRepairsLegacyGeminiAPIPath(t *testing.T) {
	provider := &ProviderWrapper{config: &ProviderConfig{
		Type:    "gemini",
		BaseURL: "https://api.pirten.com",
		APIPath: "/v1beta/models/",
	}}

	assert.Equal(t,
		"https://api.pirten.com/v1beta/models/gemini-4-neon-high:streamGenerateContent?alt=sse",
		provider.buildURL("", "gemini-4-neon-high"),
	)
}

func TestProviderWrapperCheckHealthProbesEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("health probe method = %s, want HEAD", r.Method)
		}
		w.WriteHeader(http.StatusOK)
	}))
	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)
	require.NoError(t, provider.CheckHealth(context.Background()))

	server.Close()
	err = provider.CheckHealth(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "unreachable")
}

func TestProviderWrapperCheckHealthRejectsServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)
	err = provider.CheckHealth(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "HTTP 503")
}

func TestNewProvider_WorksWithUnifiedRuntimeInterface(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"hello from wrapper"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	runtime := NewLLMRuntime(&RuntimeConfig{DefaultModel: "wrapper-model", MaxRetries: 0})
	require.NoError(t, runtime.RegisterProvider("wrapper-model", provider))

	resp, err := runtime.Call(context.Background(), &LLMRequest{
		Model: "wrapper-model",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "hello from wrapper", resp.Content)
	assert.Equal(t, "wrapper-model", resp.Model)
	if assert.NotNil(t, resp.Usage) {
		assert.Greater(t, resp.Usage.TotalTokens, 0)
	}

	assert.Greater(t, provider.CountTokens("hello world"), 0)
	assert.True(t, provider.GetCapabilities().SupportsStreaming)

	catalogProvider, ok := provider.(ModelCatalogProvider)
	require.True(t, ok)
	assert.NotEmpty(t, catalogProvider.SupportedModels())
}

func TestProviderWrapperConfiguredModelAvailabilityMatchesWireModel(t *testing.T) {
	provider, err := NewProvider(&ProviderConfig{
		Type:            "openai",
		DefaultModel:    "friendly",
		SupportedModels: []string{"verified", "listed-alias"},
		ModelMappings:   map[string]string{"friendly": "verified", "listed-alias": "blocked", "*": "verified"},
	})
	require.NoError(t, err)
	wrapper := provider.(*ProviderWrapper)
	for _, tc := range []struct {
		requested string
		wire      string
		allowed   bool
	}{
		{"", "verified", true},
		{"listed-alias", "blocked", false},
		{"other", "verified", true},
	} {
		body := wrapper.adapter.BuildRequest(wrapper.convertRequest(ChatRequest{Model: tc.requested}))
		require.Equal(t, tc.wire, body["model"], "requested %q", tc.requested)
		supported, configured := wrapper.ConfiguredModelAvailability(tc.requested)
		require.True(t, configured)
		require.Equal(t, tc.allowed, supported, "requested %q", tc.requested)
	}

	unconfigured := &ProviderWrapper{config: &ProviderConfig{Type: "openai"}}
	supported, configured := unconfigured.ConfiguredModelAvailability("gpt-4")
	require.False(t, configured, "protocol defaults are not a verified list")
	require.False(t, supported)
}

func TestProviderWrapper_OpenAIPropagatesPromptCacheKeyToWireBody(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-cache-key","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	response, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
		Metadata: map[string]interface{}{
			"prompt_cache_key": "session-cache-key",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, "session-cache-key", capturedBody["prompt_cache_key"])
}

func TestNewProvider_ReusesHTTPConnectionAcrossCalls(t *testing.T) {
	var mu sync.Mutex
	newConnections := 0
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state != http.StateNew {
			return
		}
		mu.Lock()
		newConnections++
		mu.Unlock()
	}
	server.Start()
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 0,
	})
	require.NoError(t, err)

	for i := 0; i < 2; i++ {
		resp, err := provider.Call(context.Background(), &LLMRequest{
			Model: "gpt-4o-mini",
			Messages: []types.Message{{
				Role:    "user",
				Content: "hello",
			}},
		})
		require.NoError(t, err)
		require.Equal(t, "ok", resp.Content)
	}

	mu.Lock()
	got := newConnections
	mu.Unlock()
	require.Equal(t, 1, got, "expected ProviderWrapper to reuse the same upstream connection")
}

func TestNewProvider_SharesTransportBetweenStreamingAndNonStreamingClients(t *testing.T) {
	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: "https://api.example.com",
		Timeout: 5 * time.Second,
	})
	require.NoError(t, err)

	wrapper, ok := provider.(*ProviderWrapper)
	require.True(t, ok)
	require.NotNil(t, wrapper.httpClient)
	require.NotNil(t, wrapper.streamHTTPClient)
	require.NotNil(t, wrapper.httpClient.Transport)
	require.Same(t, wrapper.httpClient.Transport, wrapper.streamHTTPClient.Transport)
	require.Equal(t, time.Duration(0), wrapper.streamHTTPClient.Timeout)
}

func TestProviderWrapper_InternalCompactRequestDisablesTools(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"compact summary"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 0,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "summarize",
		}},
		Tools: []types.ToolDefinition{{
			Name:        "list_mcp_resources",
			Description: "List resources",
			Parameters:  map[string]interface{}{"type": "object"},
		}},
		Metadata: map[string]interface{}{
			MetadataKeyInternalOperation: "compact",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "compact summary", resp.Content)
	require.Contains(t, capturedBody, "tools")
	require.Equal(t, "none", capturedBody["tool_choice"])
}

func TestProviderWrapper_InternalCompactRequestKeepsToolsWhenExplicitlyEnabled(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"compact summary"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 0,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "summarize",
		}},
		Tools: []types.ToolDefinition{{
			Name:        "list_mcp_resources",
			Description: "List resources",
			Parameters:  map[string]interface{}{"type": "object"},
		}},
		Metadata: map[string]interface{}{
			MetadataKeyInternalOperation: "compact",
			MetadataKeyDisableTools:      false,
			MetadataKeyDisableMetaTools:  false,
			"tool_choice":                "none",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "compact summary", resp.Content)
	tools, ok := capturedBody["tools"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, tools)
	require.Equal(t, "none", capturedBody["tool_choice"])
}

func TestProviderWrapper_CallPreservesCustomReasoningEffortFromCapability(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"z-ai/glm4.7","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 0,
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"*": {
				ReasoningModel:   true,
				ReasoningEfforts: []string{"minimal", "low", "medium", "high"},
			},
		},
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model:           "z-ai/glm4.7",
		ReasoningEffort: "max",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, "max", capturedBody["reasoning_effort"])
}

func TestProviderWrapper_ConvertRequestUsesNVIDIAFallbackCapability(t *testing.T) {
	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: "https://integrate.api.nvidia.com",
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"z-ai/glm-5.1": {
				ReasoningModel:   true,
				ReasoningEfforts: []string{"minimal", "low", "medium", "high"},
			},
		},
	})
	require.NoError(t, err)
	wrapper := provider.(*ProviderWrapper)

	cfg := wrapper.convertRequest(ChatRequest{
		Model:           "z-ai/glm4.7",
		ReasoningEffort: "max",
		Messages: []Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	if cfg.ReasoningEffort != "max" {
		t.Fatalf("expected custom nvidia reasoning_effort to be preserved, got %q", cfg.ReasoningEffort)
	}

	body := wrapper.adapter.BuildRequest(cfg)
	assert.Equal(t, "max", body["reasoning_effort"])
}

func TestProviderWrapper_ConvertRequestUsesSensenovaFallbackCapability(t *testing.T) {
	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: "https://token.sensenova.cn/v1",
	})
	require.NoError(t, err)
	wrapper := provider.(*ProviderWrapper)

	cfg := wrapper.convertRequest(ChatRequest{
		Model:           "sensenova-6.7-flash-lite",
		ReasoningEffort: "max",
		Messages: []Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	if cfg.ReasoningEffort != "max" {
		t.Fatalf("expected custom sensenova reasoning_effort to be preserved, got %q", cfg.ReasoningEffort)
	}

	body := wrapper.adapter.BuildRequest(cfg)
	assert.Equal(t, "max", body["reasoning_effort"])

	cfg = wrapper.convertRequest(ChatRequest{
		Model:           "sensenova-6.7-flash-lite",
		ReasoningEffort: "xhigh",
		Messages: []Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	if cfg.ReasoningEffort != "xhigh" {
		t.Fatalf("expected custom sensenova reasoning_effort xhigh to be preserved, got %q", cfg.ReasoningEffort)
	}

	cfg = wrapper.convertRequest(ChatRequest{
		Model:           "sensenova-6.7-flash-lite",
		ReasoningEffort: "high",
		Messages: []Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	if cfg.ReasoningEffort != "high" {
		t.Fatalf("expected supported sensenova reasoning_effort high, got %q", cfg.ReasoningEffort)
	}
}

func TestProviderWrapper_ConvertRequestSanitizesSensenovaMessageCompatibility(t *testing.T) {
	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: "https://token.sensenova.cn/v1",
	})
	require.NoError(t, err)
	wrapper := provider.(*ProviderWrapper)

	cfg := wrapper.convertRequest(ChatRequest{
		Model: "sensenova-6.7-flash-lite",
		Messages: []Message{
			{Role: "system", Content: "first"},
			{Role: "system", Content: "second"},
			{Role: "user", Content: "ls"},
			{
				Role:    "assistant",
				Content: "\n\n",
				ToolCalls: []ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: ToolCallFunc{
						Name:      "ls",
						Arguments: "null",
					},
				}},
			},
			{Role: "tool", Content: "ok", ToolCallID: "call_1"},
		},
	})

	require.Len(t, cfg.Messages, 4)
	assert.Equal(t, "system", cfg.Messages[0]["role"])
	assert.Equal(t, "first\n\nsecond", cfg.Messages[0]["content"])

	toolCalls, ok := cfg.Messages[2]["tool_calls"].([]map[string]interface{})
	require.True(t, ok)
	require.Len(t, toolCalls, 1)
	function, ok := toolCalls[0]["function"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "{}", function["arguments"])
}

func TestProviderWrapper_ProjectionDefaultsNilToolArgumentsToObject(t *testing.T) {
	wrapper := &ProviderWrapper{config: &ProviderConfig{Type: "openai"}}

	req := wrapper.toChatRequest(&LLMRequest{
		Messages: []types.Message{{
			Role: "assistant",
			ToolCalls: []types.ToolCall{{
				ID:   "call_1",
				Name: "ls",
			}},
		}, *types.NewToolMessage("call_1", "done")},
	})

	projected := wrapper.convertRequest(req)
	require.Len(t, projected.Messages, 2)
	calls := projected.Messages[0]["tool_calls"].([]map[string]any)
	require.Len(t, calls, 1)
	assert.Equal(t, "{}", calls[0]["function"].(map[string]any)["arguments"])
}

func TestProviderWrapper_CallRejectsEmptyChoices(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-empty","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":null,"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 0,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.Error(t, err)
	require.Nil(t, resp)
	require.Contains(t, err.Error(), "empty_provider_choices")
}

// TestProviderWrapper_CallRetriesTransientHTTP400 复现网关把上游瞬时故障包在
// 400 里的场景：报文带 "bad gateway" 时第一次尝试必须重试，而不是直接终态。
func TestProviderWrapper_CallRetriesTransientHTTP400(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"type":"server_error","message":"bad gateway: upstream connect error"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"chatcmpl-retry","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, 2, requests, "a transient 400 must be retried instead of failing the call")
}

// TestProviderWrapper_CallRetriesEmptyProviderChoices 验证 200 + 空 choices 的
// 退化采样会被重试（短退避），而不是当次直接失败。
func TestProviderWrapper_CallRetriesEmptyProviderChoices(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			fmt.Fprint(w, `{"id":"chatcmpl-empty","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":null,"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
			return
		}
		fmt.Fprint(w, `{"id":"chatcmpl-retry","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, 2, requests, "an empty choices reply must be retried as a degenerate sample")
}

func TestNewProvider_UsesConfiguredAPIPathOverride(t *testing.T) {
	var capturedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"deepseek-v4-pro","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
		APIPath: "/v1/completions",
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "deepseek-v4-pro",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, "/v1/completions", capturedPath)
}

func TestProviderWrapper_StreamImplementsUnifiedInterface(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"hello "}}]}

`)
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"world"},"finish_reason":"stop"}]}

`)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	stream, err := provider.Stream(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stream this",
		}},
		Stream: true,
	})
	require.NoError(t, err)

	var builder strings.Builder
	var sawDone bool
	for chunk := range stream {
		if chunk.Type == EventTypeText {
			builder.WriteString(chunk.Content)
		}
		if chunk.Type == EventTypeDone && chunk.Done {
			sawDone = true
		}
		if chunk.Type == EventTypeError {
			t.Fatalf("unexpected stream error: %s", chunk.Error)
		}
	}

	assert.Equal(t, "hello world", builder.String())
	assert.True(t, sawDone)
}

func TestProviderWrapper_StreamRejectsNullFinishReasonWithoutDone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`+"\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	stream, err := provider.Stream(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stream this",
		}},
		Stream: true,
	})
	require.NoError(t, err)

	var content strings.Builder
	var streamErr string
	var sawDone bool
	for chunk := range stream {
		switch chunk.Type {
		case EventTypeText:
			content.WriteString(chunk.Content)
		case EventTypeError:
			streamErr = chunk.Error
		case EventTypeDone:
			sawDone = true
		}
	}

	assert.Equal(t, "partial", content.String())
	assert.Contains(t, streamErr, "stream disconnected before completion")
	assert.False(t, sawDone)
}

func TestProviderWrapper_OpenAICall_ParsesToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"chatcmpl-tool-test",
			"object":"chat.completion",
			"created":1,
			"model":"z-ai/glm5",
			"choices":[
				{
					"index":0,
					"message":{
						"role":"assistant",
						"content":"",
						"tool_calls":[
							{
								"id":"call_1",
								"type":"function",
								"function":{
									"name":"spawn_team",
									"arguments":"{\"teammates\":[{\"name\":\"executor\"}],\"tasks\":[{\"title\":\"task-1\"}]}"
								}
							}
						]
					},
					"finish_reason":"tool_calls"
				}
			],
			"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "openai",
		BaseURL:      server.URL,
		DefaultModel: "z-ai/glm5",
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "z-ai/glm5",
		Messages: []types.Message{{
			Role:    "user",
			Content: "Create a team now.",
		}},
	})
	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, "spawn_team", resp.ToolCalls[0].Name)
	assert.Equal(t, "call_1", resp.ToolCalls[0].ID)
	assert.Empty(t, resp.Content)
}

func TestProviderWrapper_OpenAICall_PreservesEmptyRequiredArrayInToolSchema(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"deepseek-v4-pro","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "openai",
		BaseURL:      server.URL,
		DefaultModel: "deepseek-v4-pro",
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "deepseek-v4-pro",
		Messages: []types.Message{{
			Role:    "user",
			Content: "classify commits",
		}},
		Tools: []types.ToolDefinition{{
			Name:        "ls",
			Description: "列出目录内容",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":  map[string]interface{}{"type": "string"},
					"depth": map[string]interface{}{"type": "integer"},
				},
				"required": []string{},
			},
		}},
	})
	require.NoError(t, err)
	require.Equal(t, "ok", resp.Content)

	tools, ok := capturedBody["tools"].([]interface{})
	require.True(t, ok)
	var toolMap map[string]interface{}
	for _, rawTool := range tools {
		candidate, ok := rawTool.(map[string]interface{})
		if !ok {
			continue
		}
		functionMap, ok := candidate["function"].(map[string]interface{})
		if !ok {
			continue
		}
		if functionMap["name"] == "ls" {
			toolMap = candidate
			break
		}
	}
	require.NotNil(t, toolMap)
	functionMap, ok := toolMap["function"].(map[string]interface{})
	require.True(t, ok)
	params, ok := functionMap["parameters"].(map[string]interface{})
	require.True(t, ok)

	rawRequired, exists := params["required"]
	require.True(t, exists, "expected required key to be present")
	required, ok := rawRequired.([]interface{})
	require.True(t, ok, "expected required to remain an empty array, got %T (%#v)", rawRequired, rawRequired)
	require.Len(t, required, 0)
}

func TestProviderWrapper_CallUsesConfiguredHTTPProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Proxy-Seen") != "true" {
			http.Error(w, "direct request not expected", http.StatusBadGateway)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-proxy-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"hello via proxy"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer upstream.Close()

	directTransport := http.DefaultTransport.(*http.Transport).Clone()
	directTransport.Proxy = nil

	var proxyHits int
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++

		targetURL := r.URL.String()
		require.NotEmpty(t, targetURL)

		proxyReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, r.Body)
		require.NoError(t, err)
		proxyReq.Header = r.Header.Clone()
		proxyReq.Header.Set("X-Proxy-Seen", "true")

		proxyResp, err := directTransport.RoundTrip(proxyReq)
		require.NoError(t, err)
		defer proxyResp.Body.Close()

		for key, values := range proxyResp.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(proxyResp.StatusCode)
		_, copyErr := io.Copy(w, proxyResp.Body)
		require.NoError(t, copyErr)
	}))
	defer proxyServer.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: upstream.URL,
		Proxy: &agentconfig.ProxyConfig{
			Enabled: true,
			HTTP:    proxyServer.URL,
		},
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello through proxy",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "hello via proxy", resp.Content)
	assert.Greater(t, proxyHits, 0)
}

func TestProviderWrapper_CallUsesProviderReportedUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, 3, resp.Usage.PromptTokens)
	assert.Equal(t, 4, resp.Usage.CompletionTokens)
	assert.Equal(t, 7, resp.Usage.TotalTokens)
	assert.Equal(t, usageSourceProviderReported, resp.Metadata["usage_source"])
}

func TestProviderWrapper_CodexCall_SendsAndParsesToolCalls(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"resp_tool_1",
			"model":"gpt-5.2-codex",
			"stop_reason":"tool_call",
			"output":[
				{
					"type":"function_call",
					"call_id":"call_1",
					"name":"spawn_team",
					"arguments":"{\"teammates\":[{\"name\":\"executor\"}],\"tasks\":[{\"title\":\"task-1\",\"goal\":\"run the task\"}]}"
				}
			],
			"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.2-codex",
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.2-codex",
		Messages: []types.Message{{
			Role:    "user",
			Content: "Create a team now.",
		}},
		Tools: []types.ToolDefinition{{
			Name:        "spawn_team",
			Description: "Create a team with teammates and tasks.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"teammates": map[string]interface{}{"type": "array"},
					"tasks":     map[string]interface{}{"type": "array"},
				},
			},
		}},
	})
	require.NoError(t, err)

	tools, ok := capturedBody["tools"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, tools)

	var sawSpawnTeam bool
	for _, tool := range tools {
		toolMap, ok := tool.(map[string]interface{})
		require.True(t, ok)
		if toolMap["name"] == "spawn_team" {
			sawSpawnTeam = true
			break
		}
	}
	assert.True(t, sawSpawnTeam, "expected spawn_team in outgoing codex tools payload")
	assert.Equal(t, "auto", capturedBody["tool_choice"])

	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, "spawn_team", resp.ToolCalls[0].Name)
	assert.Equal(t, "call_1", resp.ToolCalls[0].ID)
	assert.Empty(t, resp.Content)
}

func TestProviderWrapper_CodexCall_SavesGeneratedImagesAndReturnsMetadata(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"resp_image_1",
			"model":"gpt-5.4",
			"stop_reason":"end_turn",
			"output":[
				{
					"type":"image_generation_call",
					"id":"img:1",
					"status":"completed",
					"revised_prompt":"draw a red square",
					"result":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVQIHWP4////fwAJ+wP9KobjigAAAABJRU5ErkJggg=="
				}
			],
			"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}
		}`)
	}))
	defer server.Close()

	outputDir := t.TempDir()
	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.4",
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5.4": {
				InputModalities: []string{"text", "image"},
				NativeTools: agentconfig.NativeToolCapabilities{
					ImageGeneration: true,
				},
			},
		},
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4",
		Messages: []types.Message{{
			Role:    "user",
			Content: "Draw me a red square.",
		}},
		Metadata: map[string]interface{}{
			MetadataKeyGeneratedImageOutputDir: outputDir,
		},
	})
	require.NoError(t, err)
	require.Equal(t, GeneratedImageSummary([]GeneratedImage{{SavedPath: filepath.Join(outputDir, "img_1.png")}}), resp.Content)

	tools, ok := capturedBody["tools"].([]interface{})
	require.True(t, ok)
	var sawImageGeneration bool
	for _, raw := range tools {
		tool, ok := raw.(map[string]interface{})
		require.True(t, ok)
		if tool["type"] == "image_generation" {
			sawImageGeneration = true
			require.Equal(t, "png", tool["output_format"])
		}
	}
	require.True(t, sawImageGeneration, "expected native image_generation tool in request")

	generated := decodeSliceOfMaps(resp.Metadata[MetadataKeyGeneratedImages])
	require.Len(t, generated, 1)
	require.Equal(t, filepath.Join(outputDir, "img_1.png"), generated[0]["saved_path"])
	_, statErr := os.Stat(filepath.Join(outputDir, "img_1.png"))
	require.NoError(t, statErr)
}

func TestProviderWrapper_CodexCall_FollowUpIncludesFunctionCallAndOutput(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"resp_follow_up_1",
			"model":"gpt-5.2-codex",
			"stop_reason":"end_turn",
			"output":[
				{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}
			],
			"usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.2-codex",
	})
	require.NoError(t, err)

	_, err = provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.2-codex",
		Messages: []types.Message{
			{
				Role:    "user",
				Content: "Create a team now.",
			},
			{
				Role: "assistant",
				ToolCalls: []types.ToolCall{{
					ID:   "call_1",
					Name: "spawn_team",
					Args: map[string]interface{}{
						"teammates": []map[string]interface{}{{"name": "executor"}},
						"tasks":     []map[string]interface{}{{"title": "task-1", "goal": "run the task"}},
					},
				}},
			},
			{
				Role:       "tool",
				ToolCallID: "call_1",
				Content:    `{"team_id":"team_1"}`,
			},
		},
	})
	require.NoError(t, err)

	input, ok := capturedBody["input"].([]interface{})
	require.True(t, ok)

	var sawFunctionCall bool
	var sawFunctionCallOutput bool
	for _, item := range input {
		itemMap, ok := item.(map[string]interface{})
		require.True(t, ok)
		switch itemMap["type"] {
		case "function_call":
			if itemMap["name"] == "spawn_team" && itemMap["call_id"] == "call_1" {
				sawFunctionCall = true
			}
		case "function_call_output":
			if itemMap["call_id"] == "call_1" {
				sawFunctionCallOutput = true
			}
		}
	}

	assert.True(t, sawFunctionCall, "expected follow-up request to include original function_call item")
	assert.True(t, sawFunctionCallOutput, "expected follow-up request to include function_call_output item")
}

func TestProviderWrapper_CallReportsHTTPDebugPayload(t *testing.T) {
	var events []HTTPDebugEvent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"resp_ok_1",
			"model":"gpt-5.2-codex",
			"stop_reason":"end_turn",
			"output":[
				{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}
			],
			"usage":{"input_tokens":8,"output_tokens":2,"total_tokens":10}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.2-codex",
	})
	require.NoError(t, err)

	ctx := WithHTTPDebugReporter(context.Background(), func(event HTTPDebugEvent) {
		events = append(events, event)
	})
	_, err = provider.Call(ctx, &LLMRequest{
		Model: "gpt-5.2-codex",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
		Metadata: map[string]interface{}{
			"trace_id": "trace-1",
			"tool_availability": map[string]interface{}{
				"requires_active_team_run": []string{"team_task_spec"},
			},
		},
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, "provider_wrapper", events[0].Source)
	assert.Equal(t, "request", events[0].Phase)
	assert.Equal(t, "codex", events[0].Protocol)
	assert.Equal(t, "gpt-5.2-codex", events[0].Model)
	assert.Equal(t, http.MethodPost, events[0].Method)
	assert.Contains(t, events[0].URL, "/v1/responses")
	assert.Greater(t, events[0].RequestBodyBytes, 0)
	assert.Equal(t, "trace-1", events[0].RequestMetadata["trace_id"])
	availability, ok := events[0].RequestMetadata["tool_availability"].(map[string]interface{})
	require.True(t, ok)
	requires, ok := availability["requires_active_team_run"].([]string)
	require.True(t, ok)
	require.Len(t, requires, 1)
	assert.Equal(t, "team_task_spec", requires[0])
	assert.Contains(t, events[0].RequestBody, `"model":"gpt-5.2-codex"`)
	assert.Contains(t, events[0].RequestBody, `"input"`)
	assert.Contains(t, events[0].RequestBody, `"hello"`)
	assert.Contains(t, string(events[0].RequestBodyRaw), `"hello"`)
	assert.Equal(t, "response", events[1].Phase)
	assert.Equal(t, 200, events[1].ResponseStatusCode)
	assert.Contains(t, events[1].ResponseBodyPreview, `"resp_ok_1"`)
	assert.Contains(t, string(events[1].ResponseBodyRaw), `"resp_ok_1"`)
}

func TestProviderWrapper_CallRetryKeepsCodexWireToolsAndCacheKeyStable(t *testing.T) {
	var bodies []map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		bodies = append(bodies, body)

		if len(bodies) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":{"message":"temporary upstream failure","type":"server_error"}}`)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"resp_retry_ok",
			"model":"gpt-5.2-codex",
			"stop_reason":"end_turn",
			"output":[
				{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}
			],
			"usage":{"input_tokens":8,"output_tokens":2,"total_tokens":10}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.2-codex",
		MaxRetries:   1,
		RetryRules: []RetryRule{{
			Name:       "http_5xx_retry",
			Enabled:    true,
			MaxRetries: 2,
			StatusCode: RetryStatusCodeMatcher{Range: "500-504"},
		}},
		RetryTuning: RetryTuning{
			BaseDelay:     time.Millisecond,
			MaxDelay:      time.Millisecond,
			Randomization: 0,
		},
	})
	require.NoError(t, err)

	response, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.2-codex",
		Messages: []types.Message{{
			Role:    "user",
			Content: "inspect the repository",
		}},
		Tools: []types.ToolDefinition{
			{
				Name:        "view",
				Description: "Read a file without modifying it.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"file_path": map[string]interface{}{"type": "string"},
					},
					"required": []interface{}{"file_path"},
				},
			},
			{
				Name:        "grep",
				Description: "Search file contents.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"pattern": map[string]interface{}{"type": "string"},
						"path":    map[string]interface{}{"type": "string"},
					},
				},
			},
		},
		Metadata: map[string]interface{}{
			"prompt_cache_key": "session-stable-generation",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, "ok", response.Content)
	require.Len(t, bodies, 2)

	firstTools, ok := bodies[0]["tools"].([]interface{})
	require.True(t, ok)
	secondTools, ok := bodies[1]["tools"].([]interface{})
	require.True(t, ok)
	require.Len(t, firstTools, 2)
	assert.Equal(t, firstTools, secondTools, "provider retries must reuse the exact wire tool order and schemas")
	assert.Equal(t, "view", firstTools[0].(map[string]interface{})["name"])
	assert.Equal(t, "grep", firstTools[1].(map[string]interface{})["name"])
	assert.Equal(t, "session-stable-generation", bodies[0]["prompt_cache_key"])
	assert.Equal(t, bodies[0]["prompt_cache_key"], bodies[1]["prompt_cache_key"])
}

func TestProviderWrapper_CallReportsStreamDeltasFromSSEResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"hello "}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"world"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	var deltas []string
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		if chunk.Type == EventTypeText {
			deltas = append(deltas, chunk.Content)
		}
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stream this",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "hello world", resp.Content)
	assert.Equal(t, []string{"hello ", "world"}, deltas)
}

func TestProviderWrapper_CallReportsTextDeltasPreserveWhitespaceFromOpenAIStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"Hello"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":" world."},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	var deltas []string
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		if chunk.Type == EventTypeText {
			deltas = append(deltas, chunk.Content)
		}
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stream this",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "Hello world.", resp.Content)
	assert.Equal(t, []string{"Hello", " world."}, deltas)
}

func TestProviderWrapper_CallReportsReasoningDeltasFromSSEResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"reasoning_content":"先看目录。"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"我来查看目录。"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	var chunks []StreamChunk
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		chunks = append(chunks, chunk)
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stream this",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "我来查看目录。", resp.Content)
	assert.Equal(t, "先看目录。", resp.Reasoning)
	require.Len(t, chunks, 2)
	assert.Equal(t, EventTypeReasoning, chunks[0].Type)
	assert.Equal(t, "先看目录。", chunks[0].Content)
	assert.Equal(t, EventTypeText, chunks[1].Type)
	assert.Equal(t, "我来查看目录。", chunks[1].Content)
}

func TestProviderWrapper_CallWithStreamReportsRawResponseBody(t *testing.T) {
	var events []HTTPDebugEvent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"hello "}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"world"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	ctx := WithHTTPDebugReporter(context.Background(), func(event HTTPDebugEvent) {
		events = append(events, event)
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stream this",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "hello world", resp.Content)
	require.Len(t, events, 2)
	assert.Equal(t, "request", events[0].Phase)
	assert.Equal(t, "response", events[1].Phase)
	assert.Contains(t, string(events[1].ResponseBodyRaw), `"content":"hello "`)
	assert.Contains(t, string(events[1].ResponseBodyRaw), `[DONE]`)
}

func TestProviderWrapper_CallReplaysDeepSeekEmptyReasoningContentForToolCalls(t *testing.T) {
	var capturedBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"deepseek-v4-flash","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "deepseek-v4-flash",
		Messages: []types.Message{
			{
				Role:    "assistant",
				Content: "",
				ToolCalls: []types.ToolCall{
					{ID: "call_view", Name: "view"},
				},
				Metadata: types.NewMetadata(),
			},
			{
				Role:       "tool",
				Content:    "diff preview",
				ToolCallID: "call_view",
				Metadata:   types.NewMetadata(),
			},
			{
				Role:     "user",
				Content:  "继续",
				Metadata: types.NewMetadata(),
			},
		},
		ReasoningEffort: "high",
		Metadata: map[string]interface{}{
			"thinking": map[string]interface{}{"type": "enabled"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)

	messages, ok := capturedBody["messages"].([]interface{})
	require.True(t, ok)
	require.Len(t, messages, 3)

	assistantPayload, ok := messages[0].(map[string]interface{})
	require.True(t, ok)
	got, exists := assistantPayload["reasoning_content"]
	require.True(t, exists, "expected reasoning_content to be present in replay payload")
	assert.Equal(t, "", got)
}

func TestProviderWrapper_CallPreservesExplicitEmptyReasoningContentInResponseMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":null,"reasoning_content":""}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "deepseek-v4-flash",
		Messages: []types.Message{{
			Role:    "user",
			Content: "继续",
		}},
		Stream: true,
		Metadata: map[string]interface{}{
			"thinking": map[string]interface{}{"type": "enabled"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)

	got, exists := resp.Metadata["reasoning_content"]
	require.True(t, exists, "expected empty reasoning_content to survive stream aggregation")
	assert.Equal(t, "", got)
}

func TestProviderWrapper_StreamEmitsReasoningChunks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"reasoning_content":"先整理上下文。"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"开始处理。"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:    "openai",
		BaseURL: server.URL,
	})
	require.NoError(t, err)

	stream, err := provider.Stream(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stream this",
		}},
		Stream: true,
	})
	require.NoError(t, err)

	var got []StreamChunk
	for chunk := range stream {
		got = append(got, chunk)
		if chunk.Type == EventTypeError && chunk.Error != "" {
			t.Fatalf("unexpected stream error: %s", chunk.Error)
		}
	}

	require.Len(t, got, 3)
	assert.Equal(t, EventTypeReasoning, got[0].Type)
	assert.Equal(t, "先整理上下文。", got[0].Content)
	assert.Equal(t, EventTypeText, got[1].Type)
	assert.Equal(t, "开始处理。", got[1].Content)
	assert.Equal(t, EventTypeDone, got[2].Type)
}

func TestProviderWrapper_CodexCall_WithStreamAggregatesSSEResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			"event: response.created",
			`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5.4"}}`,
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant","content":[]}}`,
			"",
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","output_index":0,"delta":"Hello"}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","stop_reason":"end_turn"}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.4",
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "Hello", resp.Content)
	assert.Empty(t, resp.ToolCalls)
}

func TestProviderWrapper_CodexCall_WithStreamPreservesWhitespaceAcrossTextDeltas(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			"event: response.created",
			`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5.4"}}`,
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant","content":[]}}`,
			"",
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","output_index":0,"delta":"Hello"}`,
			"",
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","output_index":0,"delta":" world."}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","stop_reason":"end_turn"}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.4",
	})
	require.NoError(t, err)

	var deltas []string
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		if chunk.Type == EventTypeText {
			deltas = append(deltas, chunk.Content)
		}
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-5.4",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "Hello world.", resp.Content)
	assert.Equal(t, []string{"Hello", " world."}, deltas)
}

func TestProviderWrapper_CodexCall_PropagatesPromptCacheFieldsFromMetadata(t *testing.T) {
	var capturedBody map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/responses", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			"event: response.created",
			`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5.4"}}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","stop_reason":"end_turn"}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.4",
	})
	require.NoError(t, err)

	_, err = provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
		Metadata: map[string]interface{}{
			"session_id": "session-123",
		},
	})
	require.NoError(t, err)

	assert.Equal(t, "session-123", capturedBody["prompt_cache_key"])
}

func TestProviderWrapper_CodexCall_StripsMaxOutputTokensWhenProviderDisablesIt(t *testing.T) {
	var capturedBody map[string]interface{}
	disabled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/responses", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			"event: response.created",
			`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5.4"}}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","stop_reason":"end_turn"}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:                    "codex",
		BaseURL:                 server.URL,
		DefaultModel:            "gpt-5.4",
		SupportsMaxOutputTokens: &disabled,
	})
	require.NoError(t, err)

	_, err = provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)

	_, exists := capturedBody["max_output_tokens"]
	assert.False(t, exists, "max_output_tokens should not be forwarded")
}

func TestProviderWrapper_CodexCall_WithStreamReturnsProviderFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			"event: response.created",
			`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5.4"}}`,
			"",
			"event: error",
			`data: {"type":"error","code":"internal_server_error","message":"connection reset by peer"}`,
			"",
			"event: response.failed",
			`data: {"status":"failed","error":{"message":"no available resource: no available key/provider"}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.4",
	})
	require.NoError(t, err)

	_, err = provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
		Stream: true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to handle stream response")
	assert.Contains(t, err.Error(), "no available resource: no available key/provider")
}

func TestProviderWrapper_CodexCall_RetriesSSEErrorBeforeOutput(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, "event: error\n"+`data: {"error":{"message":"Upstream request failed","type":"upstream_error"}}`+"\n\n")
			return
		}
		fmt.Fprint(w, strings.Join([]string{
			"event: response.output_text.done",
			`data: {"type":"response.output_text.done","text":"ok"}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"status":"completed"}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{Type: "codex", BaseURL: server.URL, DefaultModel: "gpt-5.4", MaxRetries: 2})
	require.NoError(t, err)
	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4", Stream: true,
		Messages: []types.Message{{Role: "user", Content: "continue"}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, 2, requests)
}

func TestProviderWrapper_CodexCallRejectsUnpairedToolCallBeforeHTTP(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.4",
		MaxRetries:   3,
	})
	require.NoError(t, err)

	_, err = provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4",
		Messages: []types.Message{
			{Role: "user", Content: "run the command"},
			{
				Role: "assistant",
				ToolCalls: []types.ToolCall{{
					ID:   "call_orphan",
					Type: "function",
					Name: "shell",
					Args: map[string]interface{}{"command": "pwd"},
				}},
			},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tool_output_missing")
	assert.Equal(t, 0, requests, "invalid tool history must be rejected before provider retry/HTTP")
}

// Partial-output replay policy: transient SSE errors keep retrying even after
// user-visible text was emitted; duplicated partial output is accepted.
func TestProviderWrapper_CodexCall_RetriesTransientSSEErrorAfterText(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, strings.Join([]string{
				"event: response.output_text.delta",
				`data: {"type":"response.output_text.delta","delta":"partial"}`,
				"",
				"event: error",
				`data: {"error":{"message":"Upstream request failed","type":"upstream_error"}}`,
				"",
			}, "\n"))
			return
		}
		fmt.Fprint(w, strings.Join([]string{
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","delta":"recovered"}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"output":[{"content":[{"type":"output_text","text":"recovered"}]}]}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{Type: "codex", BaseURL: server.URL, DefaultModel: "gpt-5.4", MaxRetries: 2})
	require.NoError(t, err)
	var deltas []string
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		if chunk.Type == EventTypeText {
			deltas = append(deltas, chunk.Content)
		}
	})
	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-5.4", Stream: true,
		Messages: []types.Message{{Role: "user", Content: "continue"}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "recovered", resp.Content)
	assert.Equal(t, 2, requests)
	assert.Equal(t, []string{"partial", "recovered"}, deltas)
}

func TestProviderWrapper_Call_RetryRuleOverridesMaxRetriesForHTTP503(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":{"message":"temporary upstream failure"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 1,
		RetryRules: []RetryRule{
			{
				Name:       "http_5xx_retry",
				Enabled:    true,
				MaxRetries: 2,
				StatusCode: RetryStatusCodeMatcher{Range: "500-504"},
			},
		},
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, 2, requests)
}

func TestProviderWrapper_Call_UsesRetryAfterHeaderAndReportsRetryDebugEvent(t *testing.T) {
	requests := 0
	var events []HTTPDebugEvent
	var retryEvents []RetryEvent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			w.Header().Set("Retry-After", "0.025")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"rate limit reached"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	ctx := WithHTTPDebugReporter(context.Background(), func(event HTTPDebugEvent) {
		events = append(events, event)
	})
	ctx = WithRetryEventReporter(ctx, func(event RetryEvent) {
		retryEvents = append(retryEvents, event)
	})
	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, 2, requests)

	require.Len(t, events, 5)
	assert.Equal(t, "request", events[0].Phase)
	assert.Equal(t, 1, events[0].Attempt)
	assert.Equal(t, 2, events[0].MaxAttempts)
	assert.Equal(t, "response", events[1].Phase)
	assert.Equal(t, 429, events[1].ResponseStatusCode)
	assert.Equal(t, 1, events[1].Attempt)
	assert.Equal(t, "retry", events[2].Phase)
	assert.Equal(t, 1, events[2].Attempt)
	assert.Equal(t, 2, events[2].MaxAttempts)
	assert.Equal(t, "rate_limit", events[2].RetryReason)
	assert.EqualValues(t, 25, events[2].RetryDelayMS)
	assert.Contains(t, events[2].Error, "HTTP 429")
	assert.Equal(t, "request", events[3].Phase)
	assert.Equal(t, 2, events[3].Attempt)
	assert.Equal(t, "response", events[4].Phase)
	assert.Equal(t, 200, events[4].ResponseStatusCode)
	assert.Equal(t, 2, events[4].Attempt)

	require.Len(t, retryEvents, 1)
	assert.Equal(t, "provider_wrapper", retryEvents[0].Source)
	assert.Equal(t, "openai", retryEvents[0].Protocol)
	assert.Equal(t, "gpt-4o-mini", retryEvents[0].Model)
	assert.Equal(t, 1, retryEvents[0].Attempt)
	assert.Equal(t, 2, retryEvents[0].MaxAttempts)
	assert.Equal(t, "rate_limit", retryEvents[0].RetryReason)
	assert.EqualValues(t, 25, retryEvents[0].RetryDelayMS)
	assert.Contains(t, retryEvents[0].Error, "HTTP 429")
}

func TestProviderWrapper_CallWithStream_RetriesIncompleteStreamBeforeFirstDelta(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{}}]}`+"\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	var deltas []string
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		if chunk.Type == EventTypeText {
			deltas = append(deltas, chunk.Content)
		}
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "retry this stream",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "hello", resp.Content)
	assert.Equal(t, 2, requests)
	assert.Equal(t, []string{"hello"}, deltas)
}

// Partial-output replay policy: transient stream interruption (missing DONE)
// keeps retrying even after user-visible text was emitted; duplicated partial
// output is accepted and the final reply comes from the successful attempt.
func TestProviderWrapper_CallWithStream_RetriesTransientFailureAfterTextDelta(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"hello"}}]}`+"\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"recovered"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	var deltas []string
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		if chunk.Type == EventTypeText {
			deltas = append(deltas, chunk.Content)
		}
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "retry this stream",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "recovered", resp.Content)
	assert.Equal(t, 2, requests)
	assert.Equal(t, []string{"hello", "recovered"}, deltas)
}

// Partial-output replay policy: transient in-stream SSE errors keep retrying
// even after user-visible text was emitted; duplicated partial output is
// accepted and the final reply comes from the successful attempt.
func TestProviderWrapper_CallWithStream_RetriesSSEErrorAfterTextDelta(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, strings.Join([]string{
				`data: {"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`,
				"",
				"event: error",
				`data: {"error":{"message":"Upstream request failed","type":"upstream_error"}}`,
				"",
			}, "\n"))
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"recovered"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	var deltas []string
	ctx := WithStreamReporter(context.Background(), func(chunk StreamChunk) {
		if chunk.Type == EventTypeText {
			deltas = append(deltas, chunk.Content)
		}
	})

	resp, err := provider.Call(ctx, &LLMRequest{
		Model: "grok-4.5",
		Messages: []types.Message{{
			Role:    "user",
			Content: "continue",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "recovered", resp.Content)
	assert.Equal(t, 2, requests)
	assert.Equal(t, []string{"partial", "recovered"}, deltas)
}

func TestProviderWrapper_CallWithStream_RetriesSSEErrorBeforeOutput(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, "event: error\n"+`data: {"error":{"message":"Upstream request failed","type":"upstream_error"}}`+"\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{Type: "openai", BaseURL: server.URL, MaxRetries: 2})
	require.NoError(t, err)
	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "grok-4.5", Stream: true,
		Messages: []types.Message{{Role: "user", Content: "continue"}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, 2, requests)
}

// TestProviderWrapper_CallWithStream_ReasoningOnlyStopIsNotResampled 固化 stop 型
// 分流：模型只输出思维链且 finish_reason=stop（自认为已答完）时，provider 内层不再
// 做同 prompt 重采样（重放只会复现同一个退化样本、把 attempt 预算烧在相同请求上），
// 原始错误连同 finish_reason 取证直接交回上层，由 agent loop 的反馈回注改写 prompt
// 后再请求。
func TestProviderWrapper_CallWithStream_ReasoningOnlyStopIsNotResampled(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"reasoning_content":"先确认上下文。"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "retry reasoning only",
		}},
		Stream: true,
	})
	require.Error(t, err)
	require.Nil(t, resp)
	require.Contains(t, err.Error(), "reasoning_only_empty_reply")
	require.Contains(t, err.Error(), "finish_reason=stop")
	assert.Equal(t, 1, requests, "stop 型不再由 provider 内层重采样")
}

// TestProviderWrapper_CallWithStream_RetriesAfterReasoningOnlyLengthDelta 固化 length
// 型仍走重采样：预算被思维链吃满时，换一次采样 + 扩大 max_tokens 才是杠杆。
func TestProviderWrapper_CallWithStream_RetriesAfterReasoningOnlyLengthDelta(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"reasoning_content":"先确认上下文。"},"finish_reason":"length"}]}`+"\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-4o-mini",
		Messages: []types.Message{{
			Role:    "user",
			Content: "retry reasoning only",
		}},
		Stream: true,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "hello", resp.Content)
	assert.Equal(t, 2, requests)
}

func TestProviderWrapper_Call_RetriesAfterReasoningOnlyEmptyReplyWithoutContent(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			fmt.Fprint(w, `{
				"id":"chatcmpl-reasoning-only",
				"object":"chat.completion",
				"created":1,
				"model":"deepseek-v4-pro",
				"choices":[
					{
						"index":0,
						"message":{
							"role":"assistant",
							"content":"",
							"reasoning_content":"先整理上下文。"
						},
						"finish_reason":"length"
					}
				],
				"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}
			}`)
			return
		}
		fmt.Fprint(w, `{
			"id":"chatcmpl-reasoning-only",
			"object":"chat.completion",
			"created":1,
			"model":"deepseek-v4-pro",
			"choices":[
				{
					"index":0,
					"message":{
						"role":"assistant",
						"content":"ok"
					},
					"finish_reason":"stop"
				}
			],
			"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "deepseek-v4-pro",
		Messages: []types.Message{{
			Role:    "user",
			Content: "retry reasoning only",
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, 2, requests)
}

// TestProviderWrapper_Call_ReasoningOnlyStopIsNotResampled 固化非流式路径的同一条
// 分流：finish_reason=stop 的 reasoning-only 只发一次请求就带着取证冒泡（不再由内层
// 重采样），错误文本同时携带 token 记账，供上层在「扩预算」与「改写 prompt」之间
// 选择恢复杠杆。
func TestProviderWrapper_Call_ReasoningOnlyStopIsNotResampled(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"chatcmpl-reasoning-only-stop",
			"object":"chat.completion",
			"created":1,
			"model":"deepseek-v4-pro",
			"choices":[
				{
					"index":0,
					"message":{
						"role":"assistant",
						"content":"",
						"reasoning_content":"先整理上下文。"
					},
					"finish_reason":"stop"
				}
			],
			"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "deepseek-v4-pro",
		Messages: []types.Message{{
			Role:    "user",
			Content: "retry reasoning only",
		}},
	})
	require.Error(t, err)
	require.Nil(t, resp)
	require.Contains(t, err.Error(), "reasoning_only_empty_reply")
	require.Contains(t, err.Error(), "finish_reason=stop")
	require.Contains(t, err.Error(), "completion_tokens=4")
	assert.Equal(t, 1, requests, "stop 型不再由 provider 内层重采样")
}

// TestProviderWrapper_Call_StopsAfterConsecutiveDegenerateReplies pins the
// fast-fail bound end to end: with a generous retry budget, a call whose every
// sample returns reasoning only (finish_reason=length, empty content) must stop
// after the streak bound instead of replaying the identical request for the
// whole budget (observed live: ~64s per attempt across 10 attempts). The
// surfaced error must stay terminal for the outer retry loop.
func TestProviderWrapper_Call_StopsAfterConsecutiveDegenerateReplies(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id":"chatcmpl-degenerate",
			"object":"chat.completion",
			"created":1,
			"model":"deepseek-v4-pro",
			"choices":[
				{
					"index":0,
					"message":{
						"role":"assistant",
						"content":"",
						"reasoning_content":"继续思考。"
					},
					"finish_reason":"length"
				}
			],
			"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}
		}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 9,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "deepseek-v4-pro",
		Messages: []types.Message{{
			Role:    "user",
			Content: "stay degenerate",
		}},
	})
	require.Error(t, err)
	require.Nil(t, resp)
	assert.Equal(t, degenerateOutputReplyMaxStreak, requests,
		"the loop must stop at the streak bound instead of burning the whole retry budget")
	assert.Contains(t, err.Error(), "aborted after repeated degenerate replies")
	assert.False(t, isHandoffEligibleError(err),
		"a stopped degenerate streak must not be handed to the outer retry loop")
}

func TestProviderWrapper_Call_StreamRetriesTruncatedToolCallMarkup(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			`data: {"choices":[{"index":0,"delta":{"content":"<tool_call>write<arg_key>file_path</arg_key><arg_value>C:\\temp\\chapter7.md</arg_value><arg_key>content</arg_key><arg_value># 第7章"},"finish_reason":"length"}]}`,
			"",
			`data: [DONE]`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model:  "z-ai/glm4.7",
		Stream: true,
		Messages: []types.Message{{
			Role:    "user",
			Content: "写入文件",
		}},
	})
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Contains(t, err.Error(), "truncated_tool_call")
	assert.Greater(t, requests, 1,
		"a truncated tool call is retryable: the next sample may complete the call")
	assert.LessOrEqual(t, requests, degenerateOutputReplyMaxStreak,
		"the consecutive-degenerate bound still caps the replay of the same truncated sample")
}

func TestProviderWrapper_Call_StreamRecoversTruncatedToolCallWithWidenedBudget(t *testing.T) {
	requests := 0
	var secondMaxTokens float64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, strings.Join([]string{
				`data: {"choices":[{"index":0,"delta":{"content":"<tool_call>write<arg_key>file_path</arg_key><arg_value>C:\\temp\\chapter7.md</arg_value><arg_key>content</arg_key><arg_value># 第7章"},"finish_reason":"length"}]}`,
				"",
				`data: [DONE]`,
				"",
			}, "\n"))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var payload map[string]interface{}
		_ = json.Unmarshal(body, &payload)
		secondMaxTokens, _ = payload["max_tokens"].(float64)
		fmt.Fprint(w, strings.Join([]string{
			`data: {"choices":[{"index":0,"delta":{"content":"<tool_call>write<arg_key>file_path</arg_key><arg_value>C:\\temp\\chapter7.md</arg_value><arg_key>content</arg_key><arg_value># 第7章</arg_value></tool_call>"},"finish_reason":"tool_calls"}]}`,
			"",
			`data: [DONE]`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:       "openai",
		BaseURL:    server.URL,
		MaxRetries: 2,
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model:     "z-ai/glm4.7",
		Stream:    true,
		MaxTokens: 2048,
		Messages: []types.Message{{
			Role:    "user",
			Content: "写入文件",
		}},
	})
	require.NoError(t, err, "the retry must recover once the model completes the tool call")
	require.NotNil(t, resp)
	assert.Equal(t, 2, requests)
	assert.Equal(t, float64(4096), secondMaxTokens,
		"the retry must carry the widened output budget")
	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, "write", resp.ToolCalls[0].Name)
}

func TestProviderWrapper_Call_StreamPreservesLengthFinishReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			`data: {"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":"length"}]}`,
			"",
			"data: [DONE]",
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{Type: "openai", BaseURL: server.URL})
	require.NoError(t, err)
	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model:    "gpt-4o-mini",
		Stream:   true,
		Messages: []types.Message{{Role: "user", Content: "long answer"}},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "length", resp.FinishReason)
	assert.Equal(t, "length", resp.Metadata["finish_reason"])
}

func TestProviderWrapper_AnthropicCall_PropagatesThinkingToBodyAndHeader(t *testing.T) {
	var capturedBody map[string]interface{}
	var capturedBeta string
	budget := 8192

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedBeta = r.Header.Get("anthropic-beta")
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}]}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "anthropic",
		BaseURL:      server.URL,
		DefaultModel: "claude-sonnet-4-6",
	})
	require.NoError(t, err)

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "claude-sonnet-4-6",
		Thinking: &ThinkingConfig{
			Type:         "enabled",
			BudgetTokens: &budget,
		},
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)

	rawThinking, ok := capturedBody["thinking"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "enabled", rawThinking["type"])
	assert.Equal(t, float64(8192), rawThinking["budget_tokens"])
	assert.Equal(t, "interleaved-thinking-2025-05-14", capturedBeta)
}

func TestProviderWrapper_OpenAICall_PropagatesExplicitThinking(t *testing.T) {
	var capturedBody map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "openai",
		BaseURL:      server.URL,
		DefaultModel: "gpt-5.4",
	})
	require.NoError(t, err)

	budget := 32000
	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-5.4",
		Thinking: &ThinkingConfig{
			Type:         "enabled",
			BudgetTokens: &budget,
		},
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	rawThinking, ok := capturedBody["thinking"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "enabled", rawThinking["type"])
	assert.Equal(t, float64(32000), rawThinking["budget_tokens"])
	assert.Nil(t, capturedBody["reasoning_effort"])
}

func TestProviderWrapper_CodexCall_RecoversFromInvalidEncryptedContentOnce(t *testing.T) {
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"The encrypted content for item rs_0d80d06281e34ae1016ab895fba8148190b1357911c4ad8bcc could not be verified. Reason: Encrypted content could not be decrypted or parsed.","type":"invalid_request_error","param":"","code":"invalid_encrypted_content"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			"event: response.created",
			`data: {"type":"response.created","response":{"id":"resp_2","model":"gpt-6-astra"}}`,
			"",
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","output_index":0,"delta":"ok"}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"id":"resp_2","status":"completed","stop_reason":"end_turn"}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-6-astra",
		RetryRules: []RetryRule{{
			Name:       "invalid_encrypted_content_strip_client_state",
			Enabled:    true,
			Action:     RetryRuleActionStripClientState,
			MaxRetries: 1,
			ErrorCode:  RetryErrorCodeMatcher{Codes: []string{"invalid_encrypted_content"}},
		}},
	})
	require.NoError(t, err)

	replayedBlob := "gAAAAABquJYDGUPdW66iUaQWDlGBD3aiZMIvQkluj4lUQpMin3Dbqxvx"
	metadata := types.NewMetadata()
	metadata["reasoning_details"] = (&types.ReasoningBlock{
		Format:     "openai_responses",
		Streamable: true,
		Visibility: types.ReasoningVisibilityOpaque,
		Metadata: map[string]interface{}{
			"native_replay_scope": provider.(*ProviderWrapper).nativeReplayScope("gpt-6-astra"),
			"response_output_items": []map[string]interface{}{
				{
					"id":                "rs_0d80d06281e34ae1016ab895fba8148190b1357911c4ad8bcc",
					"type":              "reasoning",
					"summary":           []map[string]interface{}{},
					"encrypted_content": replayedBlob,
				},
				{
					"type": "message",
					"role": "assistant",
					"content": []map[string]interface{}{{
						"type": "output_text",
						"text": "继续执行。",
					}},
				},
			},
		},
	}).ToMap()

	resp, err := provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-6-astra",
		Messages: []types.Message{
			{Role: "user", Content: "继续"},
			{Role: "assistant", Content: "继续执行。", Metadata: metadata},
		},
		Stream: true,
	})
	require.NoError(t, err)
	require.Equal(t, "ok", resp.Content)

	require.Len(t, bodies, 2, "recovery must retry exactly once")
	assert.Contains(t, bodies[0], `"encrypted_content":"`+replayedBlob)
	assert.NotContains(t, bodies[1], `"encrypted_content":"`+replayedBlob,
		"the retry must not resend the unverifiable ciphertext")
	assert.Contains(t, bodies[1], "继续执行。",
		"the rest of the transcript must survive the client-state strip")
}

func TestProviderWrapper_CodexCall_InvalidEncryptedContentWithoutRecoveryIsTerminal(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"The encrypted content for item rs_1 could not be verified. Reason: Encrypted content could not be decrypted or parsed.","type":"invalid_request_error","param":"","code":"invalid_encrypted_content"}}`)
	}))
	defer server.Close()

	provider, err := NewProvider(&ProviderConfig{
		Type:         "codex",
		BaseURL:      server.URL,
		DefaultModel: "gpt-6-astra",
	})
	require.NoError(t, err)

	_, err = provider.Call(context.Background(), &LLMRequest{
		Model: "gpt-6-astra",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
		Stream: true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_encrypted_content")
	assert.Equal(t, 1, requests, "without the recovery rule the error stays terminal")
}
