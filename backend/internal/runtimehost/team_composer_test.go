package runtimehost

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type composerStubProvider struct {
	mu       sync.Mutex
	requests []*llm.LLMRequest
	response *llm.LLMResponse
	err      error
}

func (p *composerStubProvider) Name() string { return "composer-test-provider" }

func (p *composerStubProvider) Call(_ context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	if p.response == nil {
		return &llm.LLMResponse{}, nil
	}
	response := *p.response
	if response.Model == "" {
		response.Model = req.Model
	}
	return &response, nil
}

func (p *composerStubProvider) Stream(context.Context, *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, errors.New("unexpected stream call")
}

func (p *composerStubProvider) CountTokens(text string) int { return len(text) / 4 }

func (p *composerStubProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{MaxContextTokens: 128000, SupportsStreaming: true}
}

func (p *composerStubProvider) CheckHealth(context.Context) error { return nil }

func (p *composerStubProvider) capturedRequests() []*llm.LLMRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*llm.LLMRequest(nil), p.requests...)
}

func newComposerTestAdapter(t *testing.T, provider llm.Provider) *LLMComposerSession {
	t.Helper()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: provider.Name(),
		DefaultModel:    "composer-model",
		MaxRetries:      0,
	})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	return NewLLMComposerSession(runtime)
}

func composerTestRequest() team.ComposerSessionRequest {
	return team.ComposerSessionRequest{
		Adapter:         ComposerAdapterLLM,
		RequestID:       "composer-request-1",
		LeadSessionID:   "lead-session-1",
		Prompt:          "Design a small review team.",
		Provider:        "composer-test-provider",
		Model:           "composer-model",
		ReasoningEffort: "medium",
		Boundary: team.ComposerSessionBoundary{
			PermissionMode: team.ComposerSessionPermissionModeNone,
		},
	}
}

func TestLLMComposerSessionGenerateIsToolFreeAndReturnsProvenance(t *testing.T) {
	provider := &composerStubProvider{response: &llm.LLMResponse{
		Content: "\n{\"template\":{\"schema_version\":1}}\n",
	}}
	adapter := newComposerTestAdapter(t, provider)
	request := composerTestRequest()
	response, err := adapter.Generate(context.Background(), request)
	require.NoError(t, err)
	require.NotNil(t, response)
	require.Equal(t, `{"template":{"schema_version":1}}`, response.Text)
	require.Equal(t, team.ComposerProvenance{
		RequestID:       request.RequestID,
		Adapter:         request.Adapter,
		LeadSessionID:   request.LeadSessionID,
		Provider:        request.Provider,
		Model:           request.Model,
		ReasoningEffort: request.ReasoningEffort,
	}, response.Provenance)
	require.NoError(t, team.ValidateComposerSessionResponse(request, response))

	requests := provider.capturedRequests()
	require.Len(t, requests, 1)
	llmRequest := requests[0]
	require.Equal(t, request.Provider, llmRequest.Provider)
	require.Equal(t, request.Model, llmRequest.Model)
	require.Equal(t, request.ReasoningEffort, llmRequest.ReasoningEffort)
	require.Equal(t, composerMaxOutputTokens, llmRequest.MaxTokens)
	require.True(t, llmRequest.Stream, "Composer must use streaming transport for provider compatibility")
	require.Empty(t, llmRequest.Tools, "Composer sessions must never expose tools")
	require.Len(t, llmRequest.Messages, 2)
	require.Equal(t, "system", llmRequest.Messages[0].Role)
	require.Equal(t, "user", llmRequest.Messages[1].Role)
	require.Equal(t, request.Prompt, llmRequest.Messages[1].Content)
	require.Contains(t, llmRequest.Messages[0].Content, "do not attempt to call tools")
}

func TestLLMComposerSessionRejectsExecutionCapabilitiesBeforeCallingProvider(t *testing.T) {
	provider := &composerStubProvider{response: &llm.LLMResponse{Content: "{}"}}
	adapter := newComposerTestAdapter(t, provider)
	request := composerTestRequest()
	request.Boundary.ToolsEnabled = true
	request.Boundary.CanCreateRun = true
	response, err := adapter.Generate(context.Background(), request)
	require.Nil(t, response)
	require.ErrorIs(t, err, team.ErrComposerSessionContractInvalid)
	require.Empty(t, provider.capturedRequests(), "contract validation must fail before any model call")
}

func TestLLMComposerSessionRequiresRuntimeAndNonEmptyModelText(t *testing.T) {
	_, err := (*LLMComposerSession)(nil).Generate(context.Background(), composerTestRequest())
	require.Error(t, err)

	provider := &composerStubProvider{response: &llm.LLMResponse{Content: "   "}}
	adapter := newComposerTestAdapter(t, provider)
	response, err := adapter.Generate(context.Background(), composerTestRequest())
	require.Nil(t, response)
	require.ErrorIs(t, err, team.ErrComposerSessionContractInvalid)
	require.Len(t, provider.capturedRequests(), 1)
}

func TestLLMComposerSessionPropagatesProviderFailure(t *testing.T) {
	providerErr := errors.New("synthetic provider unavailable")
	provider := &composerStubProvider{err: providerErr}
	adapter := newComposerTestAdapter(t, provider)
	response, err := adapter.Generate(context.Background(), composerTestRequest())
	require.Nil(t, response)
	require.Error(t, err)
	require.ErrorIs(t, err, providerErr)
	require.Contains(t, err.Error(), "Team Composer model generation failed")
	require.Len(t, provider.capturedRequests(), 1)
}
