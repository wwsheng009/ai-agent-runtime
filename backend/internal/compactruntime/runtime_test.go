package compactruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type compactTestProvider struct {
	name              string
	callCount         int
	streamCount       int
	capabilities      map[string]agentconfig.ModelCapabilitySpec
	lastRequest       *llm.LLMRequest
	responseContent   string
	responseReasoning string
	responseErr       error
	streamErr         error
	streamChunks      []llm.StreamChunk
	allowEmpty        bool
	maxContextTokens  int
}

type compactRemoteProvider struct {
	*compactTestProvider
	remoteCallCount int
	response        *llm.RemoteCompactResponse
}

type compactRejectMaxTokensProvider struct {
	*compactTestProvider
	requests []*llm.LLMRequest
}

type compactMemoryRefreshRecorder struct {
	calls   int
	request contextmgr.MemoryRefreshRequest
	cancel  context.CancelFunc
}

func (*compactMemoryRefreshRecorder) CompactRefreshProject() (string, bool) {
	return "project-test", true
}

type compactRevisionProjectMemory struct {
	revision int64
}

func (p *compactRevisionProjectMemory) SelectForInject(memorystore.InjectOptions) ([]memorystore.Note, error) {
	return nil, nil
}

func (p *compactRevisionProjectMemory) V2InjectionEnabled() bool { return true }

func (p *compactRevisionProjectMemory) ActiveSummaryRevision(context.Context) (int64, error) {
	return p.revision, nil
}

func (r *compactMemoryRefreshRecorder) RefreshAfterCompact(_ context.Context, request contextmgr.MemoryRefreshRequest) (contextmgr.MemoryRefreshResult, error) {
	r.calls++
	r.request = request
	if r.cancel != nil {
		r.cancel()
	}
	return contextmgr.MemoryRefreshResult{Status: "refreshed", SummaryID: "summary-refreshed", Revision: 7}, nil
}

func (p *compactTestProvider) Name() string { return p.name }

func (p *compactTestProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.callCount++
	p.lastRequest = cloneLLMRequest(req)
	if p.responseErr != nil {
		return nil, p.responseErr
	}
	content := p.responseContent
	if content == "" && strings.TrimSpace(p.responseReasoning) == "" && !p.allowEmpty {
		content = "User goal preserved. Key tool results preserved. Continue from the latest turns."
	}
	return &llm.LLMResponse{
		Content:   content,
		Reasoning: p.responseReasoning,
		Model:     req.Model,
	}, nil
}

func (p *compactTestProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	p.streamCount++
	p.lastRequest = cloneLLMRequest(req)
	if p.streamErr != nil {
		return nil, p.streamErr
	}
	if p.responseErr != nil {
		return nil, p.responseErr
	}
	chunks := p.streamChunks
	if chunks == nil {
		chunks = p.defaultStreamChunks()
	}
	ch := make(chan llm.StreamChunk, len(chunks))
	for _, chunk := range chunks {
		ch <- chunk
	}
	close(ch)
	return ch, nil
}

func (p *compactTestProvider) defaultStreamChunks() []llm.StreamChunk {
	content := p.responseContent
	if content == "" && strings.TrimSpace(p.responseReasoning) == "" && !p.allowEmpty {
		content = "User goal preserved. Key tool results preserved. Continue from the latest turns."
	}
	chunks := make([]llm.StreamChunk, 0, 3)
	if content != "" {
		chunks = append(chunks, llm.StreamChunk{Type: llm.EventTypeText, Content: content})
	}
	if p.responseReasoning != "" {
		chunks = append(chunks, llm.StreamChunk{Type: llm.EventTypeReasoning, Content: p.responseReasoning})
	}
	chunks = append(chunks, llm.StreamChunk{Type: llm.EventTypeDone, Done: true})
	return chunks
}

func (p *compactTestProvider) CountTokens(text string) int { return len(text) }

func (p *compactTestProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		SupportsStreaming: true,
		MaxContextTokens:  p.maxContextTokens,
	}
}

func (p *compactTestProvider) CheckHealth(ctx context.Context) error { return nil }

func (p *compactTestProvider) ResolveModelCapability(requestedModel string) (string, agentconfig.ModelCapabilitySpec, bool) {
	capability, ok := llm.ResolveModelCapabilitySpec(requestedModel, p.capabilities)
	return requestedModel, capability, ok
}

func (p *compactRemoteProvider) RemoteCompact(ctx context.Context, req llm.RemoteCompactRequest) (*llm.RemoteCompactResponse, error) {
	p.remoteCallCount++
	if p.response == nil {
		return nil, nil
	}
	response := &llm.RemoteCompactResponse{
		CompactedMessages: p.response.CompactedMessages,
		CheckpointIDs:     append([]string(nil), p.response.CheckpointIDs...),
	}
	if len(p.response.ReplacementHistory) > 0 {
		response.ReplacementHistory = cloneMessages(p.response.ReplacementHistory)
	}
	return response, nil
}

func (p *compactRejectMaxTokensProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	p.requests = append(p.requests, cloneLLMRequest(req))
	if req != nil && req.MaxTokens > 0 {
		return nil, fmt.Errorf("HTTP 400: unsupported parameter: max_tokens")
	}
	return p.compactTestProvider.Stream(ctx, req)
}

func TestMaybeCompactUsesModelSpecificLimit(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      272000,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-limit",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 200, result.TriggerTokenLimit)
	require.Equal(t, "provider-a", status.ResolvedProvider)
	require.Equal(t, 0, provider.callCount)
	require.Equal(t, 1, provider.streamCount)
	require.Len(t, result.ReplacementHistory, 2)
	require.Equal(t, "system", result.ReplacementHistory[0].Role)
	require.Equal(t, "user", result.ReplacementHistory[1].Role)
	require.Equal(t, "compaction", result.ReplacementHistory[1].Metadata["context_stage"])
	require.Equal(t, ModeSummary, result.ReplacementHistory[1].Metadata["compact_mode"])
	require.Equal(t, 4, result.CompactedMessages)
}

func TestMaybeCompactTriggersMemoryRefreshBarrier(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      272000,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))
	refresher := &compactMemoryRefreshRecorder{}
	manager := &contextmgr.Manager{MemoryRefresh: refresher}

	compactor := New(runtime, manager)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-refresh",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Zero(t, refresher.calls)
	require.NotNil(t, result.RefreshIntent)
	require.NotEmpty(t, result.OperationID)
	require.Equal(t, result.OperationID, result.RefreshIntent.OperationID)
	require.Equal(t, "project-test", result.RefreshIntent.ProjectKey)
	result.PublishCommitted()
	result.PublishCommitted()
	require.Equal(t, *result.RefreshIntent, refresher.request)
	require.NotNil(t, result.MemoryRefresh)
	require.Equal(t, 1, refresher.calls)
	require.Equal(t, "session-compact-refresh", refresher.request.SessionID)
	require.Equal(t, PhasePreTurn, refresher.request.Phase)
	require.Equal(t, "compact_pre_turn", refresher.request.Reason)
	require.Equal(t, "refreshed", result.MemoryRefresh.Status)
	require.Equal(t, int64(7), result.MemoryRefresh.Revision)
}

func TestMaybeCompactCancellation(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "chosen", DefaultModel: "shared"})
	provider := &compactRemoteProvider{
		compactTestProvider: &compactTestProvider{name: "chosen", capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"shared": {SupportsRemoteCompact: new(true)},
		}},
		response: &llm.RemoteCompactResponse{ReplacementHistory: []types.Message{*types.NewAssistantMessage("checkpoint")}},
	}
	require.NoError(t, runtime.RegisterProvider("chosen", provider))
	request := Request{SessionID: "cancel-test", Provider: "chosen", Model: "shared", Force: true, History: compactTestHistory()}
	t.Run("during_refresh", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		refresh := &compactMemoryRefreshRecorder{cancel: cancel}
		result, status, err := New(runtime, &contextmgr.Manager{MemoryRefresh: refresh}).MaybeCompact(ctx, request)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Zero(t, refresh.calls)
		result.PublishCommitted()
		require.Equal(t, 1, refresh.calls)
		require.Equal(t, ModeNative, status.Mode)
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		require.NotEmpty(t, result.ReplacementHistory)
	})
	t.Run("provider_canceled", func(t *testing.T) {
		canceled := fmt.Errorf("provider stopped: %w", context.Canceled)
		require.False(t, (Status{Mode: ModeNative}).ShouldFallbackToSummary(t.Context(), nil, canceled))
		provider.streamErr = canceled
		request.Mode = ModeSummary
		result, _, err := New(runtime, nil).MaybeCompact(t.Context(), request)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, result)
	})
}

func TestMaybeCompactUsesModelSpecificCompactSettings(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "deepseek-v4-pro",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"deepseek-v4-pro": {
				MaxContextTokens:       272000,
				MaxTokens:              4096,
				AutoCompactTokenLimit:  200,
				CompactReasoningEffort: "none",
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("deepseek-v4-pro", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-settings",
		Provider:           "provider-a",
		Model:              "deepseek-v4-pro",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, provider.streamCount)
	require.NotNil(t, provider.lastRequest)
	assert.Equal(t, 4096, provider.lastRequest.MaxTokens)
	assert.NotEqual(t, true, provider.lastRequest.Metadata[llm.MetadataKeyOmitMaxTokens])
	assert.Equal(t, "none", provider.lastRequest.ReasoningEffort)
}

func TestMaybeCompactRetriesWithoutMaxTokensWhenProviderRejectsIt(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	base := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      272000,
				MaxTokens:             4096,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	provider := &compactRejectMaxTokensProvider{compactTestProvider: base}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	result, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-max-tokens-unsupported",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, provider.requests, 2)
	require.Equal(t, 4096, provider.requests[0].MaxTokens)
	require.Zero(t, provider.requests[1].MaxTokens)
	require.Equal(t, true, provider.requests[1].Metadata[llm.MetadataKeyOmitMaxTokens])
	require.Equal(t, 1, base.streamCount)

	summary := requireCompactionMessage(t, result.ReplacementHistory)
	require.NotEqual(t, "deterministic_fallback", summary.Metadata.GetString("summary_source", ""))
}

func TestFitLocalCompactSummaryMaxTokensReservesSystemOnly(t *testing.T) {
	counter := func(messages []types.Message) int { return len(messages) * 60 }
	maxTokens := fitLocalCompactSummaryMaxTokens(
		2048,
		Request{ReplacementTokenLimit: 600},
		0,
		[]types.Message{*types.NewSystemMessage("system")},
		counter,
	)

	require.Equal(t, 270, maxTokens)
}

func TestFitLocalCompactSummaryMaxTokensCapsByContextWindow(t *testing.T) {
	maxTokens := fitLocalCompactSummaryMaxTokens(
		16384,
		Request{},
		5000,
		nil,
		nil,
	)

	require.Equal(t, 2500, maxTokens)
}

func TestFitLocalCompactSummaryMaxTokensLeavesUnconfiguredBudgetUnset(t *testing.T) {
	maxTokens := fitLocalCompactSummaryMaxTokens(
		0,
		Request{ReplacementTokenLimit: 6000},
		5000,
		[]types.Message{*types.NewSystemMessage("system")},
		func(messages []types.Message) int { return len(messages) * 60 },
	)

	require.Zero(t, maxTokens, "no explicit model budget must not be replaced by a local default")
}

func TestMaybeCompactDefaultCompactRequestDisablesToolsAndOmitsReasoningEffort(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "deepseek-v4-flash",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"deepseek-v4-flash": {
				MaxContextTokens:      272000,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("deepseek-v4-flash", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-request-shape",
		Provider:           "provider-a",
		Model:              "deepseek-v4-flash",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
		Tools: []types.ToolDefinition{{
			Name:        "view",
			Description: "View a file",
			Parameters:  map[string]interface{}{"type": "object"},
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 0, provider.callCount)
	require.Equal(t, 1, provider.streamCount)
	require.NotNil(t, provider.lastRequest)
	assert.True(t, provider.lastRequest.Stream)
	assert.Zero(t, provider.lastRequest.MaxTokens)
	assert.Equal(t, true, provider.lastRequest.Metadata[llm.MetadataKeyOmitMaxTokens])
	assert.Empty(t, provider.lastRequest.ReasoningEffort)
	assert.Equal(t, "compact", provider.lastRequest.Metadata[llm.MetadataKeyInternalOperation])
	assert.Equal(t, true, provider.lastRequest.Metadata[llm.MetadataKeyDisableRetries])
	assert.Equal(t, false, provider.lastRequest.Metadata[llm.MetadataKeyDisableTools])
	assert.Equal(t, false, provider.lastRequest.Metadata[llm.MetadataKeyDisableMetaTools])
	assert.Equal(t, "none", provider.lastRequest.Metadata["tool_choice"])
	require.Len(t, provider.lastRequest.Tools, 1)
	assert.Equal(t, "view", provider.lastRequest.Tools[0].Name)
	assert.Equal(t, "session-compact-request-shape", provider.lastRequest.Metadata["session_id"])
	assert.Equal(t, "session-compact-request-shape", provider.lastRequest.Metadata["prompt_cache_key"])
}

func TestMaybeCompactFallsBackToDeterministicSummaryWhenProviderSummaryEmpty(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:       "provider-a",
		allowEmpty: true,
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      272000,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-fallback-empty",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, provider.streamCount)
	require.NotEmpty(t, result.ReplacementHistory)
	require.Equal(t, "", status.Reason)
	summary := requireCompactionMessage(t, result.ReplacementHistory)
	require.Equal(t, "compaction", summary.Metadata.GetString("context_stage", ""))
	require.Equal(t, "deterministic_fallback", summary.Metadata.GetString("summary_source", ""))
	require.Contains(t, summary.Content, "Fallback summary generated locally")
	require.Equal(t, "deterministic_fallback", result.UsageSource)
}

func TestMaybeCompactFallsBackToDeterministicSummaryWhenProviderErrors(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:        "provider-a",
		responseErr: errors.New("upstream compact failed"),
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      272000,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-fallback-error",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, provider.streamCount)
	summary := requireCompactionMessage(t, result.ReplacementHistory)
	require.Equal(t, "deterministic_fallback", summary.Metadata.GetString("summary_source", ""))
	require.Contains(t, summary.Metadata.GetString("summary_fallback_reason", ""), "upstream compact failed")
	require.NotContains(t, summary.Content, "upstream compact failed")
}

func TestMaybeCompactExplicitDenialKeepsHistory(t *testing.T) {
	ctx := context.Background()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "provider-a", DefaultModel: "gpt-5"})
	provider := &compactTestProvider{
		name:        "provider-a",
		responseErr: errors.New(`HTTP 400: {"error":{"code":"invalid_request_error","message":"本站不支持上下文压缩，请直接新开一个会话继续"}}`),
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {MaxContextTokens: 272000, AutoCompactTokenLimit: 200},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	history := compactTestHistory()
	result, status, err := New(runtime, nil).MaybeCompact(ctx, Request{
		Provider: "provider-a", Model: "gpt-5", Mode: ModeSummary, Force: true,
		History: history, Phase: PhaseMidTurn, CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, compactTestHistory(), history)
	require.Equal(t, 1, provider.streamCount)
	require.Equal(t, "upstream_compaction_denied", status.Reason)
	diagnostic := llm.DiagnoseFailure(err)
	require.False(t, diagnostic.Retryable)
	require.Contains(t, diagnostic.NextAction, "new session")
	native := Status{Mode: ModeNative}
	require.False(t, native.ShouldFallbackToSummary(ctx, nil, err))
	require.True(t, native.ShouldFallbackToSummary(ctx, nil, llm.ErrRemoteCompactUnsupported))
}

func TestMaybeCompactCodexHistoryRejectionOnWire(t *testing.T) {
	const denial = `{"code":"invalid_request_error","message":"pirten: 本站不支持上下文压缩，请直接新开一个会话继续"}`
	const escaped = `{"error":{"code":"invalid_request_error","message":"\u4e0d\u652f\u6301\u4e0a\u4e0b\u6587\u538b\u7f29，请直接新开一个会话继续"}}`
	for _, tc := range []struct {
		name, mode string
		status     int
		body, want string
	}{
		{"http", ModeSummary, 400, `{"error":` + denial + `}`, "upstream_compaction_denied"},
		{"escaped", ModeSummary, 400, escaped, "upstream_compaction_denied"},
		{"sse", ModeSummary, 200, `data: {"type":"response.failed","response":{"error":` + denial + `}}` + "\n\n", "upstream_compaction_denied"},
		{"json_instead_of_sse", ModeSummary, 200, `{"error":` + denial + `}`, "upstream_compaction_denied"},
		{"native", ModeNative, 200, `{"error":` + denial + `}`, "upstream_compaction_denied"},
		{"auto_denied", ModeAuto, 200, `{"error":` + denial + `}`, "upstream_compaction_denied"},
		{"auto_invalid", ModeAuto, 200, `{"error":{"code":"invalid_vault_reference"}}`, "upstream_history_reference_invalid"},
		{"native_failed", ModeNative, 200, `{"status":"failed","error":{"code":"invalid_vault_reference"},"output":[{"type":"compaction","encrypted_content":"ignore"}]}`, "upstream_history_reference_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if strings.HasPrefix(tc.body, "data:") {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			provider, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "test", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
					"m": {MaxContextTokens: 128000, AutoCompactTokenLimit: 200, SupportsRemoteCompact: new(true)},
				},
			})
			require.NoError(t, err)
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m", MaxRetries: 3})
			require.NoError(t, rt.RegisterProvider("test", provider))
			ctx := context.Background()
			history := compactTestHistory()
			result, status, err := New(rt, nil).MaybeCompact(ctx, Request{
				Provider: "test", Model: "m", Mode: tc.mode, Force: true, Phase: PhaseMidTurn,
				History: history, KeepRecentMessages: 2,
			})
			require.EqualValues(t, 1, calls.Load())
			require.Equal(t, tc.want, status.Reason, "err=%v", err)
			require.True(t, llm.IsHistoryRejection(err))
			require.False(t, status.ShouldFallbackToSummary(ctx, result, err))
			require.Nil(t, result)
			require.Equal(t, compactTestHistory(), history)
		})
	}
}

func TestGeminiMidTurnCompactObservationOnWire(t *testing.T) {
	// Once the checkpoint replaces the tool replay, the context manager
	// appends recent observations to the retained user input.
	checkpoint := buildCompactionMessage("earlier progress", "checkpoint", 0, 3, PhaseMidTurn)
	manager := contextmgr.NewManager(contextmgr.DefaultBudget(), nil)
	manager.Strategy.ObservationMode = contextmgr.ObservationModeAll
	prompt := manager.Build(t.Context(), contextmgr.BuildInput{
		History:      []types.Message{*checkpoint, *types.NewUserMessage("continue")},
		Observations: []types.Observation{{Tool: "view", Success: true, Output: "file contents"}},
	})
	require.Equal(t, true, prompt.Metadata["observation_injected"])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Contents []struct {
				Role  string
				Parts []map[string]any
			}
		}
		if assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
			var parts []map[string]any
			for _, item := range body.Contents {
				assert.Equal(t, "user", item.Role)
				parts = append(parts, item.Parts...)
			}
			assert.Equal(t, []map[string]any{
				{"text": "earlier progress"},
				{"text": "continue"},
				{"text": "Recent observations:\n- [ok] view: file contents"},
			}, parts)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP"}]}`)
		fmt.Fprintln(w)
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{
		Type: "gemini", BaseURL: server.URL, APIPath: "/stream", DefaultModel: "gemini-4-neon-high",
	})
	require.NoError(t, err)
	resp, err := provider.Call(t.Context(), &llm.LLMRequest{Stream: true, Messages: prompt.Messages})
	require.NoError(t, err)
	require.Equal(t, "done", resp.Content)
}

func TestMaybeCompactCodexModeRoutingOnWire(t *testing.T) {
	for _, tc := range []struct {
		name, preference, command string
		enabled                   *bool
		nativeCalls, summaryCalls int32
		wantMode, wantReason      string
	}{
		{"auto", "", ModeAuto, new(true), 1, 1, ModeSummary, ""},
		{"native_header_timeout", "", ModeAuto, new(true), 1, 1, ModeSummary, ""},
		{"legacy", ModeNative, "", nil, 1, 1, ModeSummary, ""},
		{"opt_out", ModeNative, ModeAuto, new(false), 0, 1, ModeSummary, ""},
		{"strict_disabled", "", ModeNative, new(false), 0, 0, ModeNative, "remote_compact_disabled"},
		{"summary", ModeSummary, ModeAuto, new(true), 0, 1, ModeSummary, ""},
		{"summary_opt_out", ModeSummary, ModeAuto, new(false), 0, 1, ModeSummary, ""},
		{"local", ModeDeterministic, ModeAuto, new(true), 0, 0, ModeDeterministic, ""},
		{"manual_local", ModeNative, ModeDeterministic, new(true), 0, 0, ModeDeterministic, ""},
		{"second_failure", ModeAuto, ModeAuto, new(true), 1, 1, ModeSummary, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var native, summary atomic.Int32
			var headerTimeout time.Duration
			if tc.name == "native_header_timeout" {
				headerTimeout = 250 * time.Millisecond
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/responses/compact") {
					native.Add(1)
					if headerTimeout > 0 {
						_, err := io.Copy(io.Discard, r.Body)
						assert.NoError(t, err)
						select {
						case <-r.Context().Done():
						case <-time.After(5 * time.Second):
							t.Error("native request stayed open after response header timeout")
						}
						return
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"error":{"code":"invalid_request_error","message":"不支持上下文压缩"}}`)
					return
				}
				summary.Add(1)
				if !strings.HasSuffix(r.URL.Path, "/responses") {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Contains(t, string(body), "progress note")
				assert.NotContains(t, string(body), "CONTEXT CHECKPOINT COMPACTION")
				assert.NotContains(t, string(body), "handoff summary for another LLM")
				if tc.name == "second_failure" {
					http.Error(w, `{"error":{"message":"unavailable"}}`, 503)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"wire summary\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
			}))
			defer server.Close()
			provider, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "test", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
				ResponseHeaderTimeout: headerTimeout,
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
					"m": {AutoCompactMode: tc.preference, SupportsRemoteCompact: tc.enabled},
				},
			})
			require.NoError(t, err)
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m", MaxRetries: 3})
			require.NoError(t, rt.RegisterProvider("test", provider))
			result, status, err := New(rt, nil).MaybeCompact(context.Background(), Request{
				Provider: "test", Model: "m", Mode: tc.command, Force: true, History: compactTestHistory(),
			})
			require.NoError(t, err)
			require.Equal(t, tc.nativeCalls, native.Load())
			require.Equal(t, tc.summaryCalls, summary.Load())
			require.Equal(t, tc.wantMode, status.Mode)
			require.Equal(t, tc.wantReason, status.Reason)
			if tc.wantReason != "" {
				require.Nil(t, result)
				return
			}
			require.NotNil(t, result)
			require.Equal(t, tc.wantMode, result.Mode)
			msg := requireCompactionMessage(t, result.ReplacementHistory)
			if tc.nativeCalls > 0 {
				require.Equal(t, "remote_compact_failed", status.NativeFallbackReason)
			}
			switch {
			case tc.name == "second_failure":
				require.Equal(t, "deterministic_fallback", result.UsageSource)
			case tc.wantMode == ModeDeterministic:
				require.Equal(t, ModeDeterministic, msg.Metadata["summary_source"])
				require.NotContains(t, msg.Content, "Fallback reason:")
			default:
				require.Contains(t, msg.Content, "wire summary")
			}
		})
	}
}

func TestDeterministicCompactReimportsLegacyWithoutReplayingIt(t *testing.T) {
	legacy := types.Message{Role: "user", Content: types.CompactionSummaryContinuedHeading +
		"\nOriginal objective:\n- inspect the provider\nTool outcomes:\n- secret output"}
	require.Equal(t, legacy.Content, ensureSummaryHeading(legacy.Content))
	history := []types.Message{legacy, *types.NewUserMessage("continue")}
	anchor := leadingCompactionAnchorUserMessage(history, len(history))
	require.NotNil(t, anchor)
	require.Equal(t, "continue", anchor.Content)
	require.NotContains(t, TextHandoff(history), "secret output")

	counter := func(messages []types.Message) int { return len(messages) * 10 }
	for _, phase := range []string{PhaseMidTurn, PhasePreTurn, PhaseMidTurn} {
		result, reason, err := (&SummaryAdapter{}).Compact(context.Background(), Request{
			Mode: ModeDeterministic, Phase: phase, Force: true, KeepRecentMessages: 8, History: history,
		}, threshold{}, counter)
		require.NoError(t, err)
		require.NotNil(t, result, reason)
		history = result.ReplacementHistory
		require.Len(t, history, 1)
		summary := requireCompactionMessage(t, history)
		require.Contains(t, summary.Content, "Original objective:\n- inspect the provider")
		require.Equal(t, 1, strings.Count(summary.Content, "Compacted context from earlier turns"))
		history[0].Metadata = nil // Simulate a legacy session reload.
	}
}

func TestCompactPartialMetadataSeparatesDialogueFromCheckpoints(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "已定位请求路径", Metadata: types.Metadata{"summary_source": "provider"}},
		{Role: "assistant", Content: "opaque placeholder", Metadata: types.Metadata{"compact_mode": " NATIVE "}},
		*types.NewUserMessage("检查错误处理"),
	}
	text := buildDeterministicCompactSummary(history, "")
	require.Contains(t, text, "Prior compacted context:\n- 已定位请求路径")
	require.Contains(t, text, "Original objective:\n- 检查错误处理")
	require.NotContains(t, text, "opaque placeholder")
	require.Empty(t, selectCompactionRecentMessages(history, 3, nil, 0))
}

func TestCompactTailOnlyAnnotatesExplicitCheckpoint(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: types.CompactionSummaryHeading + "\nlegacy"},
		*buildCompactionMessage("new checkpoint", "", 0, 1, PhaseMidTurn),
	}
	history[1].Metadata["message_id"] = "tail"
	annotateLocalReplacementTail(history)
	require.Nil(t, history[0].Metadata)
	require.Equal(t, "tail", history[1].Metadata[localReplacementTailKey])
}

func TestCompactKeepsToolBatchQuotingLegacyHeading(t *testing.T) {
	quoted := types.CompactionSummaryHeading + "\nexample"
	history := []types.Message{
		{Role: "assistant", Content: quoted, ToolCalls: []types.ToolCall{{ID: "read", Name: "view"}}},
		*types.NewToolMessage("read", quoted),
	}
	retained := selectCompactionRecentMessages(history, 2, nil, 0)
	require.Len(t, retained, 2)
	require.Equal(t, "read", retained[1].ToolCallID)
}

func TestCompactTextHandoffOnlyUsesVisibleDialogue(t *testing.T) {
	history := []types.Message{
		*types.NewSystemMessage("secret prompt"),
		*types.NewUserMessage("goal"),
		*types.NewAssistantMessage("progress"),
		{Role: "tool", Content: "secret tool output"},
		{Role: "assistant", Content: "secret placeholder", Metadata: types.Metadata{"context_stage": "compaction", "compact_mode": ModeNative}},
		*types.NewUserMessage(`<system-reminder kind="child_mailbox">secret job</system-reminder>`),
	}
	history[2].Metadata["response_output_items"] = []any{map[string]any{"encrypted_content": "secret token"}}
	history[2].Metadata["reasoning_content"] = "secret reasoning"
	text := TextHandoff(history)
	require.Contains(t, text, "goal")
	require.Contains(t, text, "progress")
	require.NotContains(t, text, "secret")
	require.Empty(t, TextHandoff(history[3:]))
}

func TestCompactTextHandoffFromPreviousFallback(t *testing.T) {
	previous := buildCompactionMessage(`Compacted context from earlier turns:
Fallback summary generated locally because provider compact summary was unavailable.
Fallback reason: HTTP 400: secret error
Prior compacted context:
- Compacted context from earlier turns: secret previous error
Current goal / recent user requests:
- <system-reminder kind="child_mailbox">secret task</system-reminder>
- inspect the current model
Assistant progress:
- identified the provider
Tool outcomes:
- secret output`, "", 0, 3, PhasePreTurn)
	text := TextHandoff([]types.Message{*previous, *types.NewUserMessage("continue")})
	require.Contains(t, text, "inspect the current model")
	require.Contains(t, text, "identified the provider")
	require.Contains(t, text, "- continue")
	require.NotContains(t, text, "secret")
}

func TestMaybeCompactReducesOversizedInputBeforeProviderCompaction(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      5000,
				AutoCompactTokenLimit: 100,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	history := compactTestHistory()
	history = append(history, *types.NewToolMessage("call-large", strings.Repeat("large output ", 3000)))
	result, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID: "session-compact-preflight",
		Provider:  "provider-a",
		Model:     "gpt-5",
		History:   history,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 100
		},
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, provider.streamCount, "a fitted reduced request should preserve provider compaction")
	require.NotNil(t, provider.lastRequest)
	require.Equal(t, true, provider.lastRequest.Metadata["compact_input_reduced"])
	// §4.1 degradation order: oversized tool results are trimmed first, so the
	// fitted request can still cover the whole history instead of folding whole
	// messages into the deterministic prefix digest.
	require.Greater(t, provider.lastRequest.Metadata["compact_tool_results_reduced"].(int), 0)
	require.Equal(t, 0, provider.lastRequest.Metadata["compact_omitted_messages"].(int))
	require.Empty(t, localCompactionRequestBudgetFailure(runtime, provider.lastRequest, threshold{MaxContextTokens: 5000}))
	summary := requireCompactionMessage(t, result.ReplacementHistory)
	require.NotEqual(t, "deterministic_fallback", summary.Metadata.GetString("summary_source", ""))
}

// TestFittedCompactionTrimsToolResultsBeforeOmittingMessages pins the §4.1
// layered degradation: when the full-history compaction request exceeds the
// compaction model's budget, oversized tool results are trimmed first, so the
// provider summary can still cover the whole history instead of folding whole
// messages into the deterministic prefix digest.
func TestFittedCompactionTrimsToolResultsBeforeOmittingMessages(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      20000,
				AutoCompactTokenLimit: 100,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	history := []types.Message{
		*types.NewUserMessage("original request"),
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "view"}}, Metadata: types.NewMetadata()},
		*types.NewToolMessage("call-1", strings.Repeat("first tool output line\n", 5000)),
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-2", Name: "view"}}, Metadata: types.NewMetadata()},
		*types.NewToolMessage("call-2", strings.Repeat("second tool output line\n", 5000)),
		*types.NewUserMessage("latest request"),
	}
	result, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID: "session-compact-tool-result-trim",
		Provider:  "provider-a",
		Model:     "gpt-5",
		History:   history,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 100
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, provider.lastRequest)
	require.Greater(t, provider.lastRequest.Metadata["compact_tool_results_reduced"].(int), 0,
		"oversized tool results must be trimmed before whole messages are omitted")
	require.Equal(t, 0, provider.lastRequest.Metadata["compact_omitted_messages"].(int),
		"the trimmed request must still cover the whole history")
	require.Empty(t, localCompactionRequestBudgetFailure(runtime, provider.lastRequest, threshold{MaxContextTokens: 20000}))
	summary := requireCompactionMessage(t, result.ReplacementHistory)
	require.NotEqual(t, "deterministic_fallback", summary.Metadata.GetString("summary_source", ""))
}

func TestLocalCompactionRequestBudgetRejectsOversizedSerializedInput(t *testing.T) {
	runtime := llm.NewLLMRuntime(nil)
	request := &llm.LLMRequest{
		Messages:  []types.Message{*types.NewUserMessage(strings.Repeat("x", localCompactMaxRequestBytes+1))},
		MaxTokens: 128,
	}
	reason := localCompactionRequestBudgetFailure(runtime, request, threshold{MaxContextTokens: 2_000_000})
	require.Contains(t, reason, "serialized input")
	require.Contains(t, reason, "limit")
}

func TestBuildFittedLocalCompactionRequestKeepsToolBatchBoundary(t *testing.T) {
	runtime := llm.NewLLMRuntime(nil)
	history := []types.Message{
		*types.NewUserMessage(strings.Repeat("old request ", 500)),
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "view"}}},
		*types.NewToolMessage("call-1", strings.Repeat("large tool result ", 500)),
		*types.NewUserMessage("latest request"),
	}
	req := Request{Provider: "provider-a", Model: "gpt-5"}
	require.NotContains(t, safeLocalCompactionStarts(history), 2)
	fitted := buildFittedLocalCompactionLLMRequest(
		runtime, req, threshold{MaxContextTokens: 3600}, nil, history, 128, "", "oversized",
	)

	require.NotNil(t, fitted)
	require.Empty(t, localCompactionRequestBudgetFailure(runtime, fitted, threshold{MaxContextTokens: 3600}))
	omitted := fitted.Metadata["compact_omitted_messages"].(int)
	require.NotEqual(t, 2, omitted, "the retained suffix must not begin with an orphaned tool result")
	for _, message := range fitted.Messages {
		if message.Role == "tool" {
			require.NotEmpty(t, strings.TrimSpace(message.ToolCallID))
		}
	}
}

func TestBuildFittedLocalCompactionRequestPreservesLeadingUserAnchor(t *testing.T) {
	// A fitted (suffix-reduced) compact request must keep the ORIGINAL leading
	// user request verbatim right after the system block, so the provider
	// prompt-cache prefix stays identical to ordinary turns even though the
	// middle of the context is replaced by a local summary.
	runtime := llm.NewLLMRuntime(nil)
	system := []types.Message{*types.NewSystemMessage("You are a precise engineering assistant.")}
	anchorText := strings.Repeat("Original anchor request. ", 60)
	history := []types.Message{
		// Dropped region: large enough to force a fitted (omitted>0) request.
		*types.NewUserMessage(anchorText),
		*types.NewAssistantMessage(strings.Repeat("Work in progress analysis. ", 1200)),
		// Retained suffix stays small so the trailing user survives verbatim.
		*types.NewUserMessage("Latest user request: wrap up."),
		*types.NewAssistantMessage("On it."),
	}
	req := Request{Provider: "provider-a", Model: "gpt-5", SessionID: "session-anchor"}

	fitted := buildFittedLocalCompactionLLMRequest(
		runtime, req, threshold{MaxContextTokens: 3600}, system, history, 128, "", "oversized",
	)

	require.NotNil(t, fitted)
	require.Empty(t, localCompactionRequestBudgetFailure(runtime, fitted, threshold{MaxContextTokens: 3600}))
	require.Equal(t, true, fitted.Metadata["compact_input_reduced"])
	require.Equal(t, true, fitted.Metadata["compact_anchor_retained"])
	require.Equal(t, 2, fitted.Metadata["compact_omitted_messages"].(int))

	require.Equal(t, "compact", fitted.Metadata[llm.MetadataKeyInternalOperation])
	require.Equal(t, "system", fitted.Messages[0].Role, "system block stays at the head of the cache prefix")
	require.Equal(t, "user", fitted.Messages[1].Role, "anchor is a plain user message")
	require.Equal(t, anchorText, fitted.Messages[1].Content, "original leading user request kept verbatim")
	require.Empty(t, fitted.Messages[1].Metadata.GetString("context_stage", ""), "anchor is not an injected stage message")
	require.Equal(t, "compaction", fitted.Messages[2].Metadata.GetString("context_stage", ""), "summary follows the anchor")
	require.Equal(t, "user", fitted.Messages[3].Role, "trailing user survives the fitted suffix")
	require.Equal(t, "Latest user request: wrap up.", fitted.Messages[3].Content)
	require.Equal(t, localCompactionPrompt, fitted.Messages[len(fitted.Messages)-1].Content)
}

func TestSelectCompactionRecentMessagesDoesNotReplaySummarizedDialogue(t *testing.T) {
	history := []types.Message{
		*types.NewUserMessage("old request"),
		*types.NewAssistantMessage("old progress"),
		*types.NewUserMessage("current request"),
		*types.NewAssistantMessage("current progress"),
	}
	counter := func(messages []types.Message) int { return len(messages) * 10 }

	require.Empty(t, selectCompactionRecentMessages(history, 4, counter, 100))
}

func TestSelectCompactionRecentMessagesKeepsCompleteToolBatch(t *testing.T) {
	assistant := types.NewAssistantMessage("Inspecting both files.")
	assistant.ToolCalls = []types.ToolCall{
		{ID: "call-1", Name: "view"},
		{ID: "call-2", Name: "view"},
	}
	history := []types.Message{
		*types.NewUserMessage("inspect the files"),
		*assistant,
		*types.NewToolMessage("call-1", "first result"),
		*types.NewToolMessage("call-2", "second result"),
	}

	retained := selectCompactionRecentMessages(history, 4, nil, 0)
	require.Len(t, retained, 3)
	require.Len(t, retained[0].ToolCalls, 2)
	assert.Equal(t, "call-1", retained[1].ToolCallID)
	assert.Equal(t, "call-2", retained[2].ToolCallID)
	require.Empty(t, selectCompactionRecentMessages(history, 2, nil, 0))
	require.Empty(t, selectCompactionRecentMessages(history, 4, func(m []types.Message) int { return len(m) * 10 }, 29))
}

func TestSelectCompactionRecentMessagesDropsIncompleteToolBatch(t *testing.T) {
	assistant := types.NewAssistantMessage("Inspecting both files.")
	assistant.ToolCalls = []types.ToolCall{
		{ID: "call-1", Name: "view"},
		{ID: "call-2", Name: "view"},
	}
	history := []types.Message{
		*types.NewUserMessage("inspect the files"),
		*assistant,
		*types.NewToolMessage("call-1", "only first result"),
	}

	retained := selectCompactionRecentMessages(history, 8, nil, 0)
	require.Empty(t, retained)
}

func TestSelectCompactionRecentMessagesDropsStaleSummaryAndOrphanTool(t *testing.T) {
	oldSummary := types.NewUserMessage("old compacted objective")
	oldSummary.Metadata["context_stage"] = "compaction"
	history := []types.Message{
		*oldSummary,
		*types.NewToolMessage("orphan-call", "orphan result"),
		*types.NewUserMessage("current request"),
		*types.NewAssistantMessage("current progress"),
	}

	retained := selectCompactionRecentMessages(history, 8, nil, 0)
	require.Empty(t, retained)
}

func TestSelectCompactionRecentMessagesDoesNotPinOversizedConsumedUser(t *testing.T) {
	history := []types.Message{
		*types.NewUserMessage("old request"),
		*types.NewAssistantMessage("old progress"),
		*types.NewUserMessage(strings.Repeat("current request ", 20)),
	}
	counter := func(messages []types.Message) int {
		total := 0
		for _, message := range messages {
			total += len(message.Content)
		}
		return total
	}

	retained := selectCompactionRecentMessages(history, 8, counter, 10)
	require.Empty(t, retained)
}

func TestBuildDeterministicCompactSummaryRetainsLatestItems(t *testing.T) {
	history := make([]types.Message, 0, 100)
	for index := 1; index <= 20; index++ {
		history = append(history, *types.NewUserMessage(fmt.Sprintf("user request %d %s", index, strings.Repeat("u", 180))))
	}
	for index := 1; index <= 24; index++ {
		history = append(history, *types.NewAssistantMessage(fmt.Sprintf("assistant progress %d %s", index, strings.Repeat("a", 180))))
	}
	for index := 1; index <= 36; index++ {
		assistant := types.NewAssistantMessage("")
		assistant.ToolCalls = []types.ToolCall{{ID: fmt.Sprintf("call-%d", index), Name: fmt.Sprintf("tool-%d", index)}}
		history = append(history, *assistant)
		toolMessage := types.NewToolMessage(fmt.Sprintf("call-%d", index), fmt.Sprintf("tool outcome %d %s", index, strings.Repeat("t", 180)))
		if index == 36 {
			toolMessage.Metadata["tool_error"] = "final failure"
		}
		history = append(history, *toolMessage)
	}

	summary := buildDeterministicCompactSummary(history, "provider unavailable")
	require.Contains(t, summary, "Original objective:\n- user request 1 ")
	require.NotContains(t, summary, "\n- user request 2 ")
	require.Contains(t, summary, "user request 20")
	require.NotContains(t, summary, "\n- assistant progress 1 ")
	require.Contains(t, summary, "assistant progress 24")
	require.NotContains(t, summary, "\n- tool-1: tool outcome 1 ")
	require.Contains(t, summary, "\n- tool-36: tool outcome 36 ")
	require.Contains(t, summary, "Recent tool failures to account for:")
	require.Contains(t, summary, "tool-36: final failure")
}

func TestBuildDeterministicCompactSummaryUsesAvailableBudgetForShortItems(t *testing.T) {
	history := make([]types.Message, 0, 42)
	for index := 1; index <= 10; index++ {
		history = append(history, *types.NewUserMessage(fmt.Sprintf("short user request %d", index)))
	}
	for index := 1; index <= 12; index++ {
		history = append(history, *types.NewAssistantMessage(fmt.Sprintf("short assistant progress %d", index)))
	}
	for index := 1; index <= 20; index++ {
		history = append(history, *types.NewToolMessage(fmt.Sprintf("short-call-%d", index), fmt.Sprintf("short tool outcome %d", index)))
	}

	summary := buildDeterministicCompactSummary(history, "provider unavailable")
	require.Contains(t, summary, "short user request 1")
	require.Contains(t, summary, "short assistant progress 1")
	require.Contains(t, summary, "short tool outcome 1")
	require.Contains(t, summary, "short tool outcome 20")
}

func TestBuildDeterministicCompactSummaryCarriesPriorCompactedContext(t *testing.T) {
	prior := types.NewUserMessage("Original objective: keep unattended agent execution running until the task is complete.")
	prior.Metadata["context_stage"] = "compaction"
	history := []types.Message{
		*prior,
		*types.NewAssistantMessage("Implemented the first recovery improvement."),
		*types.NewUserMessage("Continue optimizing."),
	}

	summary := buildDeterministicCompactSummary(history, "provider unavailable")
	require.Contains(t, summary, "Prior compacted context:")
	require.Contains(t, summary, "Original objective: keep unattended agent execution running")
	require.Contains(t, summary, "Continue optimizing.")
}

func TestBuildDeterministicCompactSummaryRetainsContinuationCriticalContext(t *testing.T) {
	goal := types.NewDeveloperMessage("Persistent goal: fix prompt cache misses without regressing environment freeze.")
	goal.Metadata["context_stage"] = "active_goal"
	todos := types.NewAssistantMessage("Current todos:\n- [x] Confirm root cause\n- [ ] Add wire-level regression test")
	todos.Metadata["context_stage"] = "todo_state"
	team := types.NewAssistantMessage("Team handoff: member-2 owns adapter verification; remaining work is to merge results.")
	team.Metadata["context_stage"] = "team"
	transientRecall := types.NewAssistantMessage("stale recall projection that should be regenerated")
	transientRecall.Metadata["context_stage"] = "recall"
	assistant := types.NewAssistantMessage("Decision: keep the top-level instructions stable. Next step: run the focused compact tests.")
	assistant.ToolCalls = []types.ToolCall{{
		ID:   "call-view",
		Name: "view",
		Args: map[string]interface{}{
			"file_path": `E:\projects\ai\ai-agent-runtime\backend\internal\compactruntime\local.go`,
		},
	}}
	toolResult := types.NewToolMessage("call-view", "Exit code 1: regression failed at backend/internal/compactruntime/runtime_test.go:601")
	toolResult.Metadata["tool_error"] = "go test failed: expected stable handoff context"

	summary := buildDeterministicCompactSummary([]types.Message{
		*types.NewUserMessage("Do not revert unrelated user changes. Optimize summary compaction now."),
		*goal,
		*todos,
		*team,
		*transientRecall,
		*assistant,
		*toolResult,
	}, "provider unavailable")

	require.Contains(t, summary, "Durable session context:")
	require.Contains(t, summary, "fix prompt cache misses")
	require.Contains(t, summary, "Add wire-level regression test")
	require.Contains(t, summary, "member-2 owns adapter verification")
	require.NotContains(t, summary, "stale recall projection")
	require.Contains(t, summary, "Constraints and preferences:")
	require.Contains(t, summary, "Do not revert unrelated user changes")
	require.Contains(t, summary, "Key decisions:")
	require.Contains(t, summary, "keep the top-level instructions stable")
	require.Contains(t, summary, "Critical references:")
	require.Contains(t, summary, `E:\projects\ai\ai-agent-runtime\backend\internal\compactruntime\local.go`)
	require.Contains(t, summary, "Recent tool failures to account for:")
	require.Contains(t, summary, "expected stable handoff context")
	require.Contains(t, summary, "Remaining work:")
	require.Contains(t, summary, "run the focused compact tests")
}

func TestSelectCompactionDurableContextDropsRevisionedProjectMemory(t *testing.T) {
	goal := types.NewDeveloperMessage("Persistent goal: keep the current turn grounded.")
	goal.Metadata["context_stage"] = "active_goal"
	projectMemory := types.NewAssistantMessage("stale project memory revision 3 body")
	projectMemory.Metadata["context_stage"] = "project_memory"
	projectMemory.Metadata["memory_revision"] = int64(3)

	retained := selectCompactionDurableContext([]types.Message{*projectMemory, *goal}, nil, 1000)
	require.Len(t, retained, 1)
	require.Equal(t, "active_goal", retained[0].Metadata.GetString("context_stage", ""))
	require.NotContains(t, retained[0].Content, "stale project memory")
}

func TestLocalCompactionPromptRequiresContinuationReadyHandoff(t *testing.T) {
	for _, item := range []string{
		"user's language", "latest goal", "requirements", "constraints", "preferences",
		"decisions", "evidence", "paths, commands, identifiers, and error text",
		"Failed attempts", "Remaining work", "next concrete step",
		"Do not invent", "Do not use tools",
	} {
		require.Contains(t, localCompactionPrompt, item)
	}
}

func TestMaybeCompactFallsBackToDeterministicSummaryWhenStreamRequestsToolCall(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		streamChunks: []llm.StreamChunk{
			{
				Type: llm.EventTypeDone,
				Done: true,
				Metadata: map[string]interface{}{
					"finish_reason": "tool_calls",
				},
			},
		},
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      272000,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-fallback-tool-call",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 0, provider.callCount)
	require.Equal(t, 1, provider.streamCount)

	summary := requireCompactionMessage(t, result.ReplacementHistory)
	require.Equal(t, "deterministic_fallback", summary.Metadata.GetString("summary_source", ""))
	require.Contains(t, summary.Metadata.GetString("summary_fallback_reason", ""), "tool_calls")
}

func TestValidateCompactStreamDoneRejectsOutputLimitReasons(t *testing.T) {
	for _, reason := range []string{
		"length",
		"max_tokens",
		"max_output_tokens",
		"max_output_tokens_exceeded",
	} {
		t.Run(reason, func(t *testing.T) {
			err := validateCompactStreamDone(map[string]interface{}{"finish_reason": reason})
			require.Error(t, err)
			require.Contains(t, err.Error(), "truncated by output limit")
		})
	}
}

func TestMaybeCompactFallsBackToDeterministicSummaryWhenStreamTruncatedByLength(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		streamChunks: []llm.StreamChunk{
			{
				Type:    llm.EventTypeText,
				Content: "Compacted context from earlier turns:\n# Handoff Summary\n\n## 1. Current goal\n- partial",
			},
			{
				Type: llm.EventTypeDone,
				Done: true,
				Metadata: map[string]interface{}{
					"finish_reason": "length",
				},
			},
		},
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				MaxContextTokens:      272000,
				AutoCompactTokenLimit: 200,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-fallback-length",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 0, provider.callCount)
	require.Equal(t, 1, provider.streamCount)

	summary := requireCompactionMessage(t, result.ReplacementHistory)
	require.Equal(t, "deterministic_fallback", summary.Metadata.GetString("summary_source", ""))
	require.NotContains(t, summary.Content, "- partial")
	require.Contains(t, summary.Metadata.GetString("summary_fallback_reason", ""), "finish_reason=length")
}

func TestMaybeCompactFallsBackToWildcardAndSkipsBelowLimit(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5-mini",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"*": {MaxContextTokens: 100},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5-mini", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID: "session-compact-skip",
		Model:     "gpt-5-mini",
		History:   compactTestHistory(),
		Phase:     PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 10
		},
	})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "below_limit", status.Reason)
	require.Equal(t, 80, status.TriggerTokenLimit)
	require.Equal(t, 0, provider.callCount)
}

// TestMaybeCompactTriggerAlignsWithInputBudget pins the 2026-09-28 incident
// fix: the capability trigger (window × default ratio, messages only) sat above
// the provider send gate (window − reserved output, messages + tool schemas), so
// a history read "below_limit" while the next provider request was still
// rejected before it was sent (incident: messages 98152 < trigger, prompt
// 116025 > gate 96000). Passing the gate's numbers must make the same history
// compact.
func TestMaybeCompactTriggerAlignsWithInputBudget(t *testing.T) {
	newRuntime := func() (*llm.LLMRuntime, *compactTestProvider) {
		runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
			DefaultProvider: "provider-a",
			DefaultModel:    "gpt-5",
			MaxRetries:      0,
		})
		provider := &compactTestProvider{
			name: "provider-a",
			capabilities: map[string]agentconfig.ModelCapabilitySpec{
				"gpt-5": {MaxContextTokens: 128000},
			},
		}
		require.NoError(t, runtime.RegisterProvider("provider-a", provider))
		require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))
		return runtime, provider
	}

	history := compactTestHistory()
	counter := func(messages []types.Message) int { return len(messages) * 19000 }
	tokensBefore := counter(history)
	require.Greater(t, tokensBefore, 78127, "fixture must sit in the trigger/gate blind spot")
	require.Less(t, tokensBefore, 102400, "fixture must stay below the capability trigger")

	// Pre-fix behavior: without the gate numbers the capability trigger skips.
	runtime, provider := newRuntime()
	result, status, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID:          "session-trigger-blind-spot",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            history,
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens:        counter,
	})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "below_limit", status.Reason)
	require.Equal(t, 102400, status.TriggerTokenLimit)
	require.Equal(t, 0, provider.streamCount)

	// Aligned trigger: 96000 − 17873 = 78127, so the same history compacts.
	runtime, provider = newRuntime()
	result, status, err = New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID:          "session-trigger-aligned",
		Provider:           "provider-a",
		Model:              "gpt-5",
		History:            history,
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens:        counter,
		InputBudget:        96000,
		ToolSchemaTokens:   17873,
	})
	require.NoError(t, err)
	require.Equal(t, 78127, status.TriggerTokenLimit)
	require.Equal(t, tokensBefore, status.TokenBefore)
	require.NotNil(t, result)
	require.NotEmpty(t, result.ReplacementHistory)
	require.Equal(t, 1, provider.streamCount)

	// The actor's projected prompt already includes the tool schema. Compare
	// it to the full send budget, not the message-only ceiling of 78127.
	for _, prompt := range []int{90000, 96000, 96001} {
		t.Run(fmt.Sprintf("projected_%d", prompt), func(t *testing.T) {
			runtime, provider := newRuntime()
			result, status, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
				Provider: "provider-a", Model: "gpt-5", History: history, Phase: PhasePreTurn,
				InputBudget: 96000, ToolSchemaTokens: 17873, ReplacementTokenLimit: 78127,
				HasObservedTokens: true, ObservedTokens: prompt,
			})
			require.NoError(t, err)
			require.Equal(t, prompt, status.TokenBefore)
			require.Equal(t, 96000, status.TriggerTokenLimit)
			if prompt <= 96000 {
				require.Equal(t, "below_limit", status.Reason)
				require.Nil(t, result)
				require.Zero(t, provider.streamCount)
				return
			}
			require.NotNil(t, result)
			require.Equal(t, status.TriggerTokenLimit, result.TriggerTokenLimit)
			require.Equal(t, 1, provider.streamCount)
		})
	}
}

// TestMaybeCompactReplacementFitsReplacementTokenLimit pins the contract the
// session-compaction call sites rely on (2026-09-28): with the enforced gate
// budget passed as ReplacementTokenLimit, the produced history — summary plus
// retained recent messages — must fit it, so the following provider request is
// not rejected by the send gate right after a "successful" compaction.
func TestMaybeCompactReplacementFitsReplacementTokenLimit(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {MaxContextTokens: 128000},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))
	provider.responseContent = "compact summary"

	history := []types.Message{
		*types.NewSystemMessage("system instructions"),
		*types.NewUserMessage("Fix the build."),
		*types.NewAssistantMessage(strings.Repeat("analysis ", 400)),
		*types.NewUserMessage("Continue."),
		*types.NewAssistantMessage("latest progress"),
	}
	counter := func(messages []types.Message) int {
		total := 0
		for _, message := range messages {
			total += len(message.Content)
		}
		return total
	}
	const limit = 2000
	result, status, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID:             "session-replacement-limit",
		Provider:              "provider-a",
		Model:                 "gpt-5",
		History:               history,
		KeepRecentMessages:    2,
		ReplacementTokenLimit: limit,
		Force:                 true,
		Phase:                 PhasePreTurn,
		CountTokens:           counter,
	})
	require.NoError(t, err)
	require.NotNil(t, result, "status: %+v", status)
	require.LessOrEqual(t, counter(result.ReplacementHistory), limit)
}

func TestMaybeCompactUsesObservedTokensForTrigger(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {MaxContextTokens: 5000, AutoCompactTokenLimit: 90},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:         "session-observed",
		Provider:          "provider-a",
		Model:             "gpt-5",
		History:           compactTestHistory(),
		Phase:             PhasePreTurn,
		ObservedTokens:    95,
		HasObservedTokens: true,
		CountTokens: func(messages []types.Message) int {
			return 10
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 95, status.TokenBefore)
	require.Equal(t, 95, result.TokenBefore)
	require.Equal(t, 1, provider.streamCount)
}

func TestMaybeCompactSkipsWhenObservedTokensBelowLimitEvenIfHistoryEstimateIsHigh(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {MaxContextTokens: 100, AutoCompactTokenLimit: 90},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:         "session-observed-skip",
		Provider:          "provider-a",
		Model:             "gpt-5",
		History:           compactTestHistory(),
		Phase:             PhasePreTurn,
		ObservedTokens:    80,
		HasObservedTokens: true,
		CountTokens: func(messages []types.Message) int {
			return 1000
		},
	})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "below_limit", status.Reason)
	require.Equal(t, 80, status.TokenBefore)
	require.Equal(t, 0, provider.callCount)
}

func TestMaybeCompactTreatsExplicitZeroObservedTokensAsCurrentUsage(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {MaxContextTokens: 100, AutoCompactTokenLimit: 90},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:         "session-observed-zero",
		Provider:          "provider-a",
		Model:             "gpt-5",
		History:           compactTestHistory(),
		Phase:             PhasePreTurn,
		ObservedTokens:    0,
		HasObservedTokens: true,
		CountTokens: func(messages []types.Message) int {
			return 1000
		},
	})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "below_limit", status.Reason)
	require.Equal(t, 0, status.TokenBefore)
	require.Equal(t, 0, provider.callCount)
}

func TestMaybeCompactReusesSummaryCheckpointWithoutSecondLLMCall(t *testing.T) {
	store, err := artifact.NewStore(nil)
	require.NoError(t, err)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 150},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	manager := &contextmgr.Manager{Ledger: store}
	compactor := New(runtime, manager)
	request := Request{
		SessionID:          "session-compact-checkpoint",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	}

	first, _, err := compactor.MaybeCompact(context.Background(), request)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.Len(t, first.CheckpointIDs, 1)
	require.Equal(t, 1, provider.streamCount)
	rows, err := store.ListCheckpoints(t.Context(), request.SessionID, 10, 0)
	require.NoError(t, err)
	require.Empty(t, rows)
	first.PublishCommitted()
	first.PublishCommitted()

	second, _, err := compactor.MaybeCompact(context.Background(), request)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Len(t, second.CheckpointIDs, 1)
	require.Equal(t, first.CheckpointIDs, second.CheckpointIDs)
	require.Equal(t, 1, provider.streamCount)
	for _, change := range []func(*Request){
		func(r *Request) { r.Phase = PhaseMidTurn },
		func(r *Request) { r.Session.Epoch++ },
		func(r *Request) { r.Tools = []types.ToolDefinition{{Name: "new_tool"}} },
		func(r *Request) { r.KeepRecentMessages++ },
	} {
		changed := request
		change(&changed)
		third, _, err := compactor.MaybeCompact(t.Context(), changed)
		require.NoError(t, err)
		require.NotNil(t, third)
		require.NotEqual(t, first.CheckpointIDs, third.CheckpointIDs)
	}
	require.Equal(t, 5, provider.streamCount)
}

func TestMaybeCompactCheckpointInvalidatedByMemoryRevisionChange(t *testing.T) {
	store, err := artifact.NewStore(nil)
	require.NoError(t, err)
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 150},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))
	projectMemory := &compactRevisionProjectMemory{revision: 3}
	manager := &contextmgr.Manager{Ledger: store, ProjectMemory: projectMemory}
	compactor := New(runtime, manager)
	request := Request{
		SessionID:          "session-compact-memory-revision",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	}

	first, _, err := compactor.MaybeCompact(context.Background(), request)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.Len(t, first.CheckpointIDs, 1)
	require.Equal(t, 1, provider.streamCount)

	first.PublishCommitted()
	projectMemory.revision = 4
	second, _, err := compactor.MaybeCompact(context.Background(), request)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.NotEqual(t, first.CheckpointIDs[0], second.CheckpointIDs[0])
	require.Equal(t, 2, provider.streamCount, "a new memory revision must invalidate the old summary checkpoint")
}

func TestCompactModeParsingAndSelection(t *testing.T) {
	for raw, want := range map[string]string{
		"": "auto", " AUTO ": "auto", " Summary ": "summary", "NATIVE": "native", " Deterministic ": ModeDeterministic,
	} {
		got, ok := ParseMode(raw)
		require.True(t, ok, raw)
		require.Equal(t, want, got, raw)
	}
	for _, raw := range []string{"local", "remote", "handoff", "aggressive"} {
		_, ok := ParseMode(raw)
		require.False(t, ok, raw)
		require.Empty(t, resolveAutoCompactMode("auto", raw, new(true)), raw)
	}
	// Explicit commands override model preferences, which override capabilities.
	require.Equal(t, "summary", resolveAutoCompactMode("summary", "native", new(true)))
	require.Equal(t, "native", resolveAutoCompactMode("native", "summary", nil))
	require.Equal(t, "native", resolveAutoCompactMode("", "native", nil))
	require.Equal(t, "summary", resolveAutoCompactMode("", "native", new(false)))
	require.Equal(t, "summary", resolveAutoCompactMode("auto", "summary", new(true)))
	require.Equal(t, "native", resolveAutoCompactMode("auto", "auto", new(true)))
	require.Equal(t, "summary", resolveAutoCompactMode("", "", nil))
}

func TestMaybeCompactUsesNativeAdapterWhenCapabilitySupportsIt(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactRemoteProvider{
		compactTestProvider: &compactTestProvider{
			name: "provider-a",
			capabilities: map[string]agentconfig.ModelCapabilitySpec{
				"gpt-5": {
					AutoCompactTokenLimit: 150,
					SupportsRemoteCompact: new(true),
				},
			},
		},
		response: &llm.RemoteCompactResponse{
			ReplacementHistory: []types.Message{
				*types.NewSystemMessage("You are a helpful assistant."),
				*types.NewAssistantMessage("Compacted context from remote provider."),
				*types.NewUserMessage("Continue and summarize the root cause."),
			},
			CompactedMessages: 2,
			CheckpointIDs:     []string{"remote-checkpoint-1"},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-remote",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ModeNative, status.Mode)
	require.Equal(t, ModeNative, result.Mode)
	require.Equal(t, 0, provider.callCount)
	require.Equal(t, 1, provider.remoteCallCount)
	require.Len(t, result.ReplacementHistory, 2)
	require.Equal(t, "user", requireCompactionMessage(t, result.ReplacementHistory).Role)
	require.Contains(t, result.ReplacementHistory[1].Content, "Compacted context from remote provider.")
	require.Equal(t, "remote-checkpoint-1", result.CheckpointIDs[0])
}

func TestMaybeCompactRemotePinsDurableWorldStateFromSourceHistory(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	goal := types.NewDeveloperMessage("latest remote goal")
	goal.Metadata["context_stage"] = "active_goal"
	facts := types.NewAssistantMessage("Verified fact ledger: remote facts")
	facts.Metadata["context_stage"] = "fact_ledger"
	provider := &compactRemoteProvider{
		compactTestProvider: &compactTestProvider{
			name: "provider-a",
			capabilities: map[string]agentconfig.ModelCapabilitySpec{
				"gpt-5": {AutoCompactTokenLimit: 150, SupportsRemoteCompact: new(true)},
			},
		},
		response: &llm.RemoteCompactResponse{
			ReplacementHistory: []types.Message{
				*types.NewSystemMessage("You are a helpful assistant."),
				*types.NewAssistantMessage("Compacted context from remote provider."),
				*types.NewUserMessage("Continue and summarize the root cause."),
			},
			CompactedMessages: 2,
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	history := append(compactTestHistory(), *goal, *facts)
	result, status, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID: "session-compact-remote-durable",
		Model:     "gpt-5",
		History:   history,
		Phase:     PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ModeNative, status.Mode)
	require.Equal(t, "compaction", result.ReplacementHistory[1].Metadata.GetString("context_stage", ""))
	require.Equal(t, "active_goal", result.ReplacementHistory[2].Metadata.GetString("context_stage", ""))
	require.Equal(t, "fact_ledger", result.ReplacementHistory[3].Metadata.GetString("context_stage", ""))
	require.Contains(t, result.ReplacementHistory[2].Content, "latest remote goal")
	require.Contains(t, result.ReplacementHistory[3].Content, "remote facts")
}

func TestMaybeCompactFallsBackWhenModelPrefersUnsupportedNative(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				AutoCompactTokenLimit: 150,
				AutoCompactMode:       ModeNative,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-remote-skip",
		Session:            llm.SessionForTurn("session-compact-remote-skip", "turn-n", nil, llm.SessionContext{}).AtEpoch(4),
		TriggerReason:      "request_round_limit",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ModeSummary, status.Mode)
	require.Equal(t, "remote_compact_unsupported", status.NativeFallbackReason)
	require.Equal(t, 1, provider.streamCount)
	require.Equal(t, 4, provider.lastRequest.Session.Epoch)
	require.Equal(t, "turn-n", provider.lastRequest.Session.TurnID)
	require.Equal(t, "session-compact-remote-skip#prompt-cache-epoch-4", provider.lastRequest.Metadata["prompt_cache_key"])
	require.Equal(t, llm.CompactionContext{Trigger: "automatic", Reason: "request_round_limit", Phase: PhasePreTurn, Implementation: ModeSummary}, provider.lastRequest.Session.Compaction)
}

func TestMaybeCompactForceBypassesBelowLimit(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				AutoCompactTokenLimit: 1000,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-force",
		Model:              "gpt-5",
		Force:              true,
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 10
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "provider-a", status.ResolvedProvider)
	require.Equal(t, 1, provider.streamCount)
}

func TestMaybeCompactMissingCapabilityUsesDefaultWindowAndReportsResolvedProviderAndModel(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5.5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:         "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5.5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID: "session-compact-missing-capability",
		Model:     "gpt-5.5",
		History:   compactTestHistory(),
		Phase:     PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return defaultAutoCompactContextWindow
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "", status.Reason)
	require.Equal(t, "provider-a", status.ResolvedProvider)
	require.Equal(t, "gpt-5.5", status.ResolvedModel)
	require.Equal(t, defaultAutoCompactContextWindow, status.TokenBefore)
	require.Equal(t, defaultAutoCompactContextWindow, status.MaxContextTokens)
	require.Equal(t, int(math.Floor(float64(defaultAutoCompactContextWindow)*defaultAutoCompactRatio)), status.TriggerTokenLimit)
	require.Equal(t, 1, provider.streamCount)
}

func TestMaybeCompactMissingModelCapabilityUsesProviderContextWindow(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-provider-default",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:             "provider-a",
		capabilities:     map[string]agentconfig.ModelCapabilitySpec{},
		maxContextTokens: 96000,
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-provider-default", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:         "session-provider-context-window",
		Model:             "gpt-provider-default",
		History:           compactTestHistory(),
		Phase:             PhasePreTurn,
		ObservedTokens:    90000,
		HasObservedTokens: true,
		CountTokens: func(messages []types.Message) int {
			return 10
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "provider-a", status.ResolvedProvider)
	require.Equal(t, "gpt-provider-default", status.ResolvedModel)
	require.Equal(t, 96000, status.MaxContextTokens)
	require.Equal(t, 76800, status.TriggerTokenLimit)
	require.Equal(t, 1, provider.streamCount)
}

func TestMaybeCompactMissingCapabilitySkipsBelowDefaultWindow(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5.5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:         "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5.5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:         "session-compact-missing-capability-below-default",
		Model:             "gpt-5.5",
		History:           compactTestHistory(),
		Phase:             PhasePreTurn,
		ObservedTokens:    0,
		HasObservedTokens: true,
		CountTokens: func(messages []types.Message) int {
			return defaultAutoCompactContextWindow
		},
	})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "below_limit", status.Reason)
	require.Equal(t, "provider-a", status.ResolvedProvider)
	require.Equal(t, "gpt-5.5", status.ResolvedModel)
	require.Equal(t, 0, status.TokenBefore)
	require.Equal(t, defaultAutoCompactContextWindow, status.MaxContextTokens)
	require.Equal(t, 0, provider.callCount)
}

func TestMaybeCompactCapabilityWithoutContextLimitFallsBackToDefaultWindow(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "deepseek-v4-pro",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"deepseek-v4-pro": {
				ReasoningModel: true,
				ReasoningEfforts: []string{
					"high",
					"max",
				},
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("deepseek-v4-pro", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:         "session-compact-partial-capability",
		Model:             "deepseek-v4-pro",
		History:           compactTestHistory(),
		Phase:             PhasePreTurn,
		ObservedTokens:    defaultAutoCompactContextWindow,
		HasObservedTokens: true,
		CountTokens: func(messages []types.Message) int {
			return 10
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "", status.Reason)
	require.Equal(t, "provider-a", status.ResolvedProvider)
	require.Equal(t, "deepseek-v4-pro", status.ResolvedModel)
	require.Equal(t, defaultAutoCompactContextWindow, status.TokenBefore)
	require.Equal(t, defaultAutoCompactContextWindow, status.MaxContextTokens)
	require.Equal(t, int(math.Floor(float64(defaultAutoCompactContextWindow)*defaultAutoCompactRatio)), status.TriggerTokenLimit)
	require.Equal(t, 1, provider.streamCount)
}

func TestMaybeCompactForceSummaryDoesNotRequireModelCapability(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5.5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:         "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5.5", "provider-a"))

	compactor := New(runtime, nil)
	result, status, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-force-local-no-capability",
		Model:              "gpt-5.5",
		Mode:               ModeSummary,
		Force:              true,
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ModeSummary, status.Mode)
	require.Equal(t, "provider-a", status.ResolvedProvider)
	require.Equal(t, "gpt-5.5", status.ResolvedModel)
	require.Equal(t, 1, provider.streamCount)
}

func TestMaybeCompactSummaryRequestUsesOriginalMessagesAndCompactPrompt(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				AutoCompactTokenLimit: 100,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-local-shape",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, provider.lastRequest)
	require.Len(t, provider.lastRequest.Messages, 6)
	require.Equal(t, "system", provider.lastRequest.Messages[0].Role)
	require.Equal(t, "You are a helpful assistant.", provider.lastRequest.Messages[0].Content)
	require.Equal(t, "user", provider.lastRequest.Messages[1].Role)
	require.Equal(t, "Investigate the build failure.", provider.lastRequest.Messages[1].Content)
	require.Equal(t, "assistant", provider.lastRequest.Messages[2].Role)
	require.Equal(t, "I will inspect the failing module.", provider.lastRequest.Messages[2].Content)
	require.Equal(t, "user", provider.lastRequest.Messages[3].Role)
	require.Equal(t, "Continue and summarize the root cause.", provider.lastRequest.Messages[3].Content)
	require.Equal(t, "assistant", provider.lastRequest.Messages[4].Role)
	require.Equal(t, "The latest logs point at a missing provider config.", provider.lastRequest.Messages[4].Content)
	require.Equal(t, "user", provider.lastRequest.Messages[5].Role)
	require.Equal(t, localCompactionPrompt, provider.lastRequest.Messages[5].Content)
	for _, message := range provider.lastRequest.Messages {
		require.NotContains(t, message.Content, "Summarize this earlier conversation history for continued execution:")
		require.NotContains(t, message.Content, "[1] role=")
	}
}

func TestMaybeCompactIsolatesPendingBatchAcrossInstructions(t *testing.T) {
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	provider := &compactTestProvider{name: "p"}
	require.NoError(t, rt.RegisterProvider("p", provider))
	compactor := New(rt, nil)
	pending := []types.Message{
		*types.NewUserMessage("pending-one"),
		{Role: "user", Content: "pending-note", Metadata: types.Metadata{"system_reminder": true}},
		*types.NewUserMessage("pending-two"),
		{Role: "system", Content: "pending-instruction"},
	}
	types.EnsureHistoryMessageIdentities(pending)
	req := Request{
		SessionID: "batch", Provider: "p", Model: "m", Force: true, Mode: ModeSummary,
		History: append(compactTestHistory(), pending...), KeepRecentMessages: 1, PendingInput: true,
	}
	result, status, err := compactor.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, result, status.Reason)
	require.NotNil(t, provider.lastRequest)
	for _, message := range provider.lastRequest.Messages {
		require.NotContains(t, message.Content, "pending-")
	}
	next := result.ReplacementHistory
	require.Len(t, next, len(pending)+2) // original system + summary + entire batch
	require.Equal(t, pending, next[2:])

	provider.lastRequest = nil
	req.History = pending
	result, status, err = compactor.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "no_consumed_prefix", status.Reason)
	require.Nil(t, provider.lastRequest)
}

func TestMaybeCompactProtectsRestoredInputBeforeClosedTools(t *testing.T) {
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	provider := &compactTestProvider{name: "p"}
	require.NoError(t, rt.RegisterProvider("p", provider))
	tail := []types.Message{
		*types.NewUserMessage("unsent before tools"),
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call", Name: "read"}}},
		*types.NewToolMessage("call", "result"),
		*types.NewUserMessage("unsent after tools"),
	}
	types.EnsureHistoryMessageIdentities(tail)
	req := Request{
		Provider: "p", Model: "m", Mode: ModeSummary, Force: true, KeepRecentMessages: 1,
		History: append(compactTestHistory(), tail...),
		Inputs:  historyguard.RequestProgress{}.AdmitInputs(tail[0], tail[3]).Inputs,
	}
	compactor := New(rt, nil)
	result, status, err := compactor.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, result, status.Reason)
	require.NotNil(t, provider.lastRequest)
	for _, msg := range provider.lastRequest.Messages {
		require.NotContains(t, msg.Content, "unsent")
	}
	require.Equal(t, tail, result.ReplacementHistory[2:])
	provider.lastRequest = nil
	req.History = req.History[:len(req.History)-1]
	result, status, err = compactor.MaybeCompact(t.Context(), req)
	require.ErrorContains(t, err, "pending input missing")
	require.Equal(t, "invalid_pending_input", status.Reason)
	require.Nil(t, result)
	require.Nil(t, provider.lastRequest)
}

func TestMaybeCompactUsesReasoningFallbackWhenContentIsEmpty(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:              "provider-a",
		responseContent:   "",
		responseReasoning: "User goal preserved. Key tool results preserved. Continue from the latest turns.",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				AutoCompactTokenLimit: 100,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:          "session-compact-reasoning-fallback",
		Model:              "gpt-5",
		History:            compactTestHistory(),
		KeepRecentMessages: 2,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, provider.streamCount)
	require.NotEmpty(t, result.ReplacementHistory)

	summaryMessage := requireCompactionMessage(t, result.ReplacementHistory)
	require.Equal(t, "user", summaryMessage.Role)
	require.Equal(t, "compaction", summaryMessage.Metadata["context_stage"])
	require.Contains(t, summaryMessage.Content, localSummaryHeading)
	require.Contains(t, summaryMessage.Content, "User goal preserved. Key tool results preserved.")
}

func TestMaybeCompactKeepsTrailingActiveUserAfterSummary(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {
				AutoCompactTokenLimit: 100,
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID:    "session-compact-trailing-user",
		Model:        "gpt-5",
		PendingInput: true,
		History: []types.Message{
			*types.NewSystemMessage("You are a helpful assistant."),
			*types.NewUserMessage("Investigate the build failure."),
			*types.NewAssistantMessage("I inspected the failing module."),
			*types.NewUserMessage("Continue from the latest findings."),
		},
		KeepRecentMessages: 1,
		Phase:              PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return len(messages) * 60
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.ReplacementHistory, 3)
	require.Equal(t, "system", result.ReplacementHistory[0].Role)
	require.Equal(t, "compaction", result.ReplacementHistory[1].Metadata["context_stage"])
	require.Equal(t, "Continue from the latest findings.", result.ReplacementHistory[2].Content)
}

func TestCompactReplacesConsumedUsersAndProtectsPendingInput(t *testing.T) {
	for _, phase := range []string{PhasePreTurn, PhaseMidTurn} {
		t.Run(phase, func(t *testing.T) {
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
			provider := &compactTestProvider{name: "p", responseContent: "Continue the investigation."}
			require.NoError(t, rt.RegisterProvider("p", provider))
			var history []types.Message
			for range 24 {
				history = append(history, *types.NewUserMessage("continue"))
			}
			history = append(history, *types.NewAssistantMessage("result"), *types.NewUserMessage("continue"))
			types.EnsureHistoryMessageIdentities(history)
			pending := history[len(history)-1]
			progress := historyguard.RequestProgress{}.AdmitInputs(history[:24]...)
			progress = progress.CommitRequest(progress.BindRequest("p", "m", history))
			progress = progress.AdmitInputs(pending)
			for range 2 {
				result, status, err := New(rt, nil).MaybeCompact(t.Context(), Request{
					Provider: "p", Model: "m", Mode: ModeSummary, Phase: phase, Force: true,
					History: history, Inputs: progress.Inputs, KeepRecentMessages: 8,
				})
				require.NoError(t, err)
				require.NotNil(t, result, status.Reason)
				history = result.ReplacementHistory
				require.Equal(t, "user", history[0].Role)
				require.Equal(t, "compaction", history[0].Metadata["context_stage"])
				require.Equal(t, pending, history[len(history)-1])
				require.Equal(t, 2, historyguard.IndexWindow(history).Users, "summary and pending only")
				progress = progress.Replaced(history)
				require.Len(t, progress.Inputs, 1)
				require.True(t, progress.Inputs.Pending(pending))
			}
		})
	}
}

func TestMaybeCompactMidTurnKeepsOnlySummaryAndLatestToolReplay(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:            "provider-a",
		responseContent: "Root cause confirmed. Continue by applying and testing the fix.",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 100},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	staleSummary := buildCompactionMessage("stale summary", "", 0, 2, PhasePreTurn)
	firstCall := types.NewAssistantMessage("Inspect the first log.")
	firstCall.ToolCalls = []types.ToolCall{{ID: "call-1", Name: "read", Args: map[string]interface{}{"path": "first.log"}}}
	latestCall := types.NewAssistantMessage("Verify the latest result.")
	latestCall.ToolCalls = []types.ToolCall{{ID: "call-2", Name: "read", Args: map[string]interface{}{"path": "latest.log"}}}
	staleWorkspace := types.NewUserMessage("stale workspace wrapper")
	staleWorkspace.Metadata["context_stage"] = "workspace"
	history := []types.Message{
		*types.NewSystemMessage("current canonical instructions"),
		*types.NewUserMessage("Fix the original build failure."),
		*staleSummary,
		*staleWorkspace,
		*firstCall,
		*types.NewToolMessage("call-1", "first result"),
		*types.NewUserMessage("Preserve compatibility while fixing it."),
		*latestCall,
		*types.NewToolMessage("call-2", "latest verified result"),
	}
	counter := func(messages []types.Message) int {
		total := 0
		for _, message := range messages {
			total += len(message.Content) + len(message.ToolCalls)*20
		}
		return total
	}

	result, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID:             "session-mid-turn-shape",
		Model:                 "gpt-5",
		Force:                 true,
		History:               history,
		KeepRecentMessages:    2,
		ReplacementTokenLimit: 2000,
		Phase:                 PhaseMidTurn,
		CountTokens:           counter,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, PhaseMidTurn, result.Phase)
	require.Len(t, result.ReplacementHistory, 4)
	require.Equal(t, "current canonical instructions", result.ReplacementHistory[0].Content)
	checkpoint := result.ReplacementHistory[1]
	require.Equal(t, "user", checkpoint.Role)
	require.Equal(t, "compaction", checkpoint.Metadata.GetString("context_stage", ""))
	require.Equal(t, PhaseMidTurn, checkpoint.Metadata.GetString("compact_phase", ""))
	require.Equal(t, "provider", checkpoint.Metadata.GetString("summary_source", ""))
	require.Contains(t, checkpoint.Content, "Root cause confirmed")
	require.Equal(t, "call-2", result.ReplacementHistory[2].ToolCalls[0].ID)
	require.Equal(t, "call-2", result.ReplacementHistory[3].ToolCallID)
	require.NotNil(t, provider.lastRequest)
	for _, message := range provider.lastRequest.Messages {
		require.NotEqual(t, "stale workspace wrapper", message.Content)
	}
	for _, message := range result.ReplacementHistory {
		require.NotEqual(t, "stale summary", message.Content)
		require.NotEqual(t, "stale workspace wrapper", message.Content)
	}
	require.NotContains(t, buildDeterministicCompactSummary(history[1:], "provider unavailable"), "stale workspace wrapper")
}

func TestMaybeCompactMidTurnPinsLatestDurableWorldState(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a", DefaultModel: "gpt-5", MaxRetries: 0,
	})
	provider := &compactTestProvider{
		name:            "provider-a",
		responseContent: "Continue from the compacted checkpoint.",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 100},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	oldGoal := types.NewDeveloperMessage("old goal")
	oldGoal.Metadata["context_stage"] = "active_goal"
	latestGoal := types.NewDeveloperMessage("latest goal")
	latestGoal.Metadata["context_stage"] = "active_goal"
	latestGoal.Metadata["context_snapshot"] = true
	todos := types.NewAssistantMessage("Current todos: verify the fix")
	todos.Metadata["context_stage"] = "todo_state"
	todos.Metadata["context_snapshot"] = true
	facts := types.NewAssistantMessage("Verified fact ledger: tests passed")
	facts.Metadata["context_stage"] = "fact_ledger"
	facts.Metadata["context_snapshot"] = true
	staleWorkspace := types.NewAssistantMessage("stale workspace")
	staleWorkspace.Metadata["context_stage"] = "workspace"
	call := types.NewAssistantMessage("Run verification")
	call.ToolCalls = []types.ToolCall{{ID: "call-verify", Name: "shell"}}
	history := []types.Message{
		*types.NewSystemMessage("stable system"),
		*types.NewUserMessage("finish the optimization"),
		*oldGoal,
		*latestGoal,
		*todos,
		*facts,
		*staleWorkspace,
		*call,
		*types.NewToolMessage("call-verify", "ok"),
	}
	counter := func(messages []types.Message) int {
		total := 0
		for _, message := range messages {
			total += len(message.Content) + len(message.ToolCalls)*20
		}
		return total
	}

	result, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID: "session-durable-mid-turn", Model: "gpt-5", Force: true,
		History: history, KeepRecentMessages: 2, ReplacementTokenLimit: 2000,
		Phase: PhaseMidTurn, CountTokens: counter,
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	stages := make([]string, 0, len(result.ReplacementHistory))
	joined := ""
	for _, message := range result.ReplacementHistory {
		stages = append(stages, message.Metadata.GetString("context_stage", ""))
		joined += "\n" + message.Content
	}
	require.Contains(t, stages, "active_goal")
	require.Contains(t, stages, "todo_state")
	require.Contains(t, stages, "fact_ledger")
	require.NotContains(t, stages, "workspace")
	require.Contains(t, joined, "latest goal")
	require.NotContains(t, joined, "old goal")
	require.Equal(t, 1, indexOfContextStage(result.ReplacementHistory, "compaction"))
	require.Greater(t, indexOfContextStage(result.ReplacementHistory, "active_goal"), 1)
	require.Greater(t, indexOfContextStage(result.ReplacementHistory, "fact_ledger"), 1)
}

func TestMaybeCompactRepeatedMidTurnReplacesPriorSummaryInsteadOfStacking(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "provider-a", DefaultModel: "gpt-5", MaxRetries: 0})
	provider := &compactTestProvider{
		name:            "provider-a",
		responseContent: "first semantic checkpoint",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 100},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))
	counter := func(messages []types.Message) int {
		total := 0
		for _, message := range messages {
			total += len(message.Content) + len(message.ToolCalls)*20
		}
		return total
	}
	firstCall := types.NewAssistantMessage("inspect")
	firstCall.ToolCalls = []types.ToolCall{{ID: "call-1", Name: "read"}}
	first, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID: "session-repeated-mid-turn", Model: "gpt-5", Force: true, Phase: PhaseMidTurn,
		History: []types.Message{
			*types.NewSystemMessage("canonical"),
			*types.NewUserMessage("complete the original task"),
			*firstCall,
			*types.NewToolMessage("call-1", "first evidence"),
		},
		KeepRecentMessages: 2, ReplacementTokenLimit: 2000, CountTokens: counter,
	})
	require.NoError(t, err)
	require.NotNil(t, first)

	secondCall := types.NewAssistantMessage("verify")
	secondCall.ToolCalls = []types.ToolCall{{ID: "call-2", Name: "read"}}
	secondHistory := append(cloneMessages(first.ReplacementHistory), *secondCall, *types.NewToolMessage("call-2", "second evidence"))
	provider.responseContent = "second semantic checkpoint"
	second, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID: "session-repeated-mid-turn", Model: "gpt-5", Force: true, Phase: PhaseMidTurn,
		History: secondHistory, KeepRecentMessages: 2, ReplacementTokenLimit: 2000, CountTokens: counter,
	})
	require.NoError(t, err)
	require.NotNil(t, second)

	compactionCount := 0
	userGoalCount := 0
	for _, message := range second.ReplacementHistory {
		if isCompactionMessage(message) {
			compactionCount++
		}
		if message.Content == "complete the original task" {
			userGoalCount++
		}
		require.NotContains(t, message.Content, "first semantic checkpoint")
	}
	require.Equal(t, 1, compactionCount)
	require.Zero(t, userGoalCount)
	require.Contains(t, second.ReplacementHistory[1].Content, "second semantic checkpoint")
}

func TestMaybeCompactReplacementShrinksAndDoesNotAccumulateSummaries(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name: "provider-a",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 100},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	history := []types.Message{*types.NewSystemMessage("system")}
	for index := 0; index < 8; index++ {
		history = append(history,
			*types.NewUserMessage(fmt.Sprintf("request-%d %s", index, strings.Repeat("u", 400))),
			*types.NewAssistantMessage(fmt.Sprintf("progress-%d %s", index, strings.Repeat("a", 400))),
		)
	}
	counter := func(messages []types.Message) int {
		total := 0
		for _, message := range messages {
			total += len(message.Content)
		}
		return total
	}
	compactor := New(runtime, nil)
	result, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID: "session-bounded-replacement", Model: "gpt-5", History: history,
		KeepRecentMessages: 2, CountTokens: counter,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Less(t, result.TokenAfter, result.TokenBefore)
	require.Equal(t, len(history)-1, result.CompactedMessages)

	second, _, err := compactor.MaybeCompact(context.Background(), Request{
		SessionID: "session-bounded-replacement", Model: "gpt-5", Force: true,
		History: result.ReplacementHistory, KeepRecentMessages: 2, CountTokens: counter,
	})
	require.NoError(t, err)
	require.NotNil(t, second)
	compactionCount := 0
	for _, message := range second.ReplacementHistory {
		if message.Metadata.GetString("context_stage", "") == "compaction" {
			compactionCount++
		}
	}
	require.Equal(t, 1, compactionCount)
}

// A consumed 410 KB screenshot must not be replayed or rehydrated through
// the image sideband (2026-10-19 incident).
func TestMaybeCompactDropsConsumedImageUserTurn(t *testing.T) {
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "provider-a",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &compactTestProvider{
		name:            "provider-a",
		responseContent: "Continue from the retained request.",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 100},
		},
	}
	require.NoError(t, runtime.RegisterProvider("provider-a", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "provider-a"))

	imageUser := types.NewUserMessage("please inspect this screenshot")
	imageUser.Metadata["input_images"] = []map[string]interface{}{{
		"path":          `E:\temp\shot1.png`,
		"resolved_path": `E:\temp\shot1.png`,
		"mime_type":     "image/png",
	}}
	imageUser.ContentParts = []types.ContentPart{
		{Type: types.ContentPartText, Text: "please inspect this screenshot"},
		{
			Type:     types.ContentPartImage,
			ImageURL: "data:image/png;base64," + strings.Repeat("A", 410*1024),
			Path:     `E:\temp\shot1.png`,
			Width:    1200,
			Height:   900,
		},
	}
	history := []types.Message{
		*types.NewSystemMessage("canonical"),
		*imageUser,
		*types.NewAssistantMessage("I inspected it."),
	}
	counter := func(messages []types.Message) int {
		total := 0
		for _, message := range messages {
			total += len(message.Content)
			for _, part := range message.ContentParts {
				if part.Type == types.ContentPartImage {
					total += 1600
					continue
				}
				total += len(part.Text)
			}
		}
		return total
	}

	result, _, err := New(runtime, nil).MaybeCompact(context.Background(), Request{
		SessionID:   "session-image-pinned-user",
		Model:       "gpt-5",
		Force:       true,
		History:     history,
		Phase:       PhaseMidTurn,
		CountTokens: counter,
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Equal(t, 1, historyguard.IndexWindow(result.ReplacementHistory).Users)
	requireCompactionMessage(t, result.ReplacementHistory)
	for _, message := range result.ReplacementHistory {
		for _, part := range message.ContentParts {
			require.NotEqual(t, types.ContentPartImage, part.Type,
				"compaction must not pin inline image bytes across the replacement")
		}
		require.NotContains(t, message.Metadata, llm.MetadataKeyInputImages)
		require.NotEqual(t, imageUser.Content, message.Content)
	}
	require.Less(t, result.TokenAfter, result.TokenBefore)
}

func requireCompactionMessage(t *testing.T, messages []types.Message) types.Message {
	t.Helper()
	for _, message := range messages {
		if message.Metadata.GetString("context_stage", "") == "compaction" {
			return message
		}
	}
	require.FailNow(t, "compaction message not found")
	return types.Message{}
}

func indexOfContextStage(messages []types.Message, stage string) int {
	for index, message := range messages {
		if message.Metadata.GetString("context_stage", "") == stage {
			return index
		}
	}
	return -1
}

func compactTestHistory() []types.Message {
	return []types.Message{
		*types.NewSystemMessage("You are a helpful assistant."),
		*types.NewUserMessage("Investigate the build failure."),
		*types.NewAssistantMessage("I will inspect the failing module."),
		*types.NewUserMessage("Continue and summarize the root cause."),
		*types.NewAssistantMessage("The latest logs point at a missing provider config."),
	}
}

var _ llm.Provider = (*compactTestProvider)(nil)
var _ llm.ModelCapabilityResolver = (*compactTestProvider)(nil)
var _ llm.Provider = (*compactRemoteProvider)(nil)
var _ llm.ModelCapabilityResolver = (*compactRemoteProvider)(nil)
var _ llm.RemoteCompactionProvider = (*compactRemoteProvider)(nil)

func cloneLLMRequest(req *llm.LLMRequest) *llm.LLMRequest {
	if req == nil {
		return nil
	}
	cloned := *req
	cloned.Messages = cloneMessages(req.Messages)
	cloned.Tools = append([]types.ToolDefinition(nil), req.Tools...)
	if len(req.Metadata) > 0 {
		cloned.Metadata = make(map[string]interface{}, len(req.Metadata))
		for key, value := range req.Metadata {
			cloned.Metadata[key] = value
		}
	}
	return &cloned
}

// Phase 6 切片 6：钉住 knowledge 阶段**不是** durable 压缩上下文——把它当
// durable 跨压缩携带，会让旧知识正文在版本漂移后留在 prompt 里（stale 注入）。
func TestKnowledgeStageIsNotDurableCompactContext(t *testing.T) {
	knowledge := types.NewAssistantMessage("<data source=\"knowledge\">old body</data>")
	knowledge.Metadata["context_stage"] = "knowledge"
	goal := types.NewAssistantMessage("Persistent goal: keep working.")
	goal.Metadata["context_stage"] = "active_goal"

	selected := selectCompactionDurableContext([]types.Message{*goal, *knowledge}, nil, 1000)
	for _, message := range selected {
		if message.Metadata.GetString("context_stage", "") == "knowledge" {
			t.Fatalf("knowledge 不得作为 durable 上下文跨压缩携带：%#v", message.Metadata)
		}
	}
	if !isDurableCompactStage("active_goal") {
		t.Fatal("durable 集合口径被改动：active_goal 必须仍是 durable")
	}
	if isDurableCompactStage("knowledge") {
		t.Fatal("durable 集合口径被改动：knowledge 不得是 durable（见 local.go 注释）")
	}
}

// Phase 6 切片 6：瞬态注入（knowledge）不得进入摘要输入、也不得作为
// retention 单元跨压缩保留；durable 阶段与压缩投影不受影响。
func TestTransientKnowledgeStageExcludedFromSummaryAndRetention(t *testing.T) {
	knowledge := types.NewAssistantMessage("<data source=\"knowledge\">SECRET-KNOWLEDGE-BODY</data>")
	knowledge.Metadata["context_stage"] = "knowledge"
	recall := types.NewAssistantMessage("transient recall SECRET-RECALL-BODY")
	recall.Metadata["context_stage"] = "recall"
	goal := types.NewDeveloperMessage("Persistent goal: keep working.")
	goal.Metadata["context_stage"] = "active_goal"
	priorSummary := types.NewAssistantMessage("Prior compacted context: keep this.")
	priorSummary.Metadata["context_stage"] = "compaction"

	summaryInput := compactionSummaryHistory(PhasePreTurn, []types.Message{*goal, *priorSummary, *knowledge, *recall})
	foundGoal, foundPrior := false, false
	for _, message := range summaryInput {
		if strings.Contains(message.Content, "SECRET-KNOWLEDGE-BODY") || strings.Contains(message.Content, "SECRET-RECALL-BODY") {
			t.Fatalf("瞬态注入正文不得进入摘要输入：%s", message.Content)
		}
		if strings.Contains(message.Content, "Persistent goal") {
			foundGoal = true
		}
		if strings.Contains(message.Content, "Prior compacted context") {
			foundPrior = true
		}
	}
	if !foundGoal || !foundPrior {
		t.Fatalf("durable 阶段与压缩投影必须仍在摘要输入里（goal=%v prior=%v）", foundGoal, foundPrior)
	}

	units := buildLocalRetentionUnits([]types.Message{*goal, *knowledge, *recall})
	for _, unit := range units {
		for _, message := range unit {
			if strings.Contains(message.Content, "SECRET-KNOWLEDGE-BODY") || strings.Contains(message.Content, "SECRET-RECALL-BODY") {
				t.Fatalf("瞬态注入不得作为 retention 单元保留：%s", message.Content)
			}
		}
	}
	if !isTransientCompactStage("knowledge") || !isTransientCompactStage("recall") {
		t.Fatal("瞬态 stage 判定口径被改动")
	}
	if isTransientCompactStage("compaction") || isTransientCompactStage("active_goal") || isTransientCompactStage("") {
		t.Fatal("durable/压缩投影/普通消息不得被判为瞬态")
	}
}
