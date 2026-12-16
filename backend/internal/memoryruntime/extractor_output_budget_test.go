package memoryruntime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type extractionBudgetProvider struct {
	requests  []*llm.LLMRequest
	responses []*llm.LLMResponse
	jsonMode  bool
}

func (p *extractionBudgetProvider) Name() string { return "extraction-budget-test" }

func (p *extractionBudgetProvider) Call(_ context.Context, request *llm.LLMRequest) (*llm.LLMResponse, error) {
	cloned := *request
	cloned.Metadata = make(map[string]interface{}, len(request.Metadata))
	for key, value := range request.Metadata {
		cloned.Metadata[key] = value
	}
	p.requests = append(p.requests, &cloned)

	index := len(p.requests) - 1
	if index >= len(p.responses) {
		return nil, fmt.Errorf("unexpected extraction request %d", index+1)
	}
	return p.responses[index], nil
}

func (*extractionBudgetProvider) Stream(context.Context, *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, fmt.Errorf("streaming not used in memory tests")
}

func (*extractionBudgetProvider) CountTokens(text string) int { return len(text) / 4 }

func (p *extractionBudgetProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{SupportsJSONMode: p.jsonMode}
}

func (*extractionBudgetProvider) CheckHealth(context.Context) error { return nil }

func newExtractionBudgetRuntime(t *testing.T, provider *extractionBudgetProvider) *llm.LLMRuntime {
	t.Helper()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: provider.Name(),
		DefaultModel:    "default-model",
		MaxRetries:      0,
	})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	return runtime
}

func TestLLMExtractorRetriesLengthTruncationWithEscalatedBudget(t *testing.T) {
	provider := &extractionBudgetProvider{responses: []*llm.LLMResponse{
		{
			Model:        "first-model",
			Content:      `{"records":[{"kind":"decision","text":"partial`,
			FinishReason: "length",
			Usage:        &types.TokenUsage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120},
		},
		{
			Model: "retry-model",
			Content: `{"records":[{"kind":"decision","text":"keep the bounded retry","tags":["memory"],` +
				`"confidence":0.9,"sensitivity":"internal","source_message_ids":["m1"]}],"ignored":[]}`,
			FinishReason: "stop",
			Usage:        &types.TokenUsage{PromptTokens: 120, CompletionTokens: 30, TotalTokens: 150},
		},
	}}
	runtime := newExtractionBudgetRuntime(t, provider)

	result, err := (&LLMExtractor{Runtime: runtime, Config: Config{MaxSourceBytes: 4096}}).Extract(
		context.Background(),
		SessionRef{ID: "session-1"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep the bounded retry."}}},
	)
	require.NoError(t, err)
	require.Len(t, provider.requests, 2)
	require.Equal(t, extractionMaxTokens, provider.requests[0].MaxTokens)
	require.Equal(t, extractionRetryMaxTokens, provider.requests[1].MaxTokens)
	require.Equal(t, "max_output_tokens", provider.requests[1].Metadata["memory_extraction_retry"])
	require.Len(t, result.Candidates, 1)
	require.Equal(t, "keep the bounded retry", result.Candidates[0].Text)
	require.Equal(t, "retry-model", result.Model)
	require.Equal(t, TokenUsage{PromptTokens: 220, CompletionTokens: 50, TotalTokens: 270}, result.Usage,
		"usage must include the truncated first attempt and the successful retry")
}

func TestLLMExtractorTreatsPersistentLengthAsExplicitTruncation(t *testing.T) {
	provider := &extractionBudgetProvider{responses: []*llm.LLMResponse{
		{Content: `{"records":[{"kind":"decision","text":"partial`, FinishReason: "length"},
		{Content: `{"records":[{"kind":"decision","text":"still partial`, FinishReason: "length"},
	}}
	runtime := newExtractionBudgetRuntime(t, provider)

	result, err := (&LLMExtractor{Runtime: runtime, Config: Config{MaxSourceBytes: 4096}}).Extract(
		context.Background(),
		SessionRef{ID: "session-1"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep the retry."}}},
	)
	require.ErrorContains(t, err, "extraction output truncated after bounded retry")
	require.ErrorContains(t, err, "finish_reason=length")
	require.ErrorContains(t, err, "max_tokens=16384")
	require.NotContains(t, err.Error(), "invalid extraction JSON")
	require.Empty(t, result)
	require.Len(t, provider.requests, 2)
	require.Equal(t, extractionMaxTokens, provider.requests[0].MaxTokens)
	require.Equal(t, extractionRetryMaxTokens, provider.requests[1].MaxTokens)
}

func TestLLMExtractorReadsLengthFromResponseMetadata(t *testing.T) {
	provider := &extractionBudgetProvider{responses: []*llm.LLMResponse{
		{
			Content:  `{"records":[{"kind":"decision","text":"partial`,
			Metadata: map[string]interface{}{"finish_reason": "max_tokens"},
		},
		{
			Content:      `{"records":[],"ignored":[]}`,
			FinishReason: "stop",
		},
	}}
	runtime := newExtractionBudgetRuntime(t, provider)

	_, err := (&LLMExtractor{Runtime: runtime, Config: Config{MaxSourceBytes: 4096}}).Extract(
		context.Background(),
		SessionRef{ID: "session-1"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep the retry."}}},
	)
	require.NoError(t, err)
	require.Len(t, provider.requests, 2)
	require.Equal(t, extractionRetryMaxTokens, provider.requests[1].MaxTokens)
}

func TestLLMExtractorDoesNotRetryOrRepairJSONWithoutLengthEvidence(t *testing.T) {
	provider := &extractionBudgetProvider{responses: []*llm.LLMResponse{
		{Content: `{"records":[{"kind":"decision","text":"partial`, FinishReason: "stop"},
	}}
	runtime := newExtractionBudgetRuntime(t, provider)

	_, err := (&LLMExtractor{Runtime: runtime, Config: Config{MaxSourceBytes: 4096}}).Extract(
		context.Background(),
		SessionRef{ID: "session-1"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep the strict JSON contract."}}},
	)
	require.ErrorContains(t, err, "invalid extraction JSON")
	require.NotContains(t, err.Error(), "truncated")
	require.Len(t, provider.requests, 1)
	require.Equal(t, extractionMaxTokens, provider.requests[0].MaxTokens)
}

func TestLLMExtractorAcceptsWrappedJSONObject(t *testing.T) {
	provider := &extractionBudgetProvider{responses: []*llm.LLMResponse{{
		Content: "Here is the durable memory I found:\n```json\n" +
			`{"records":[{"kind":"decision","text":"Use bounded extraction retries.","tags":["memory"],` +
			`"confidence":0.9,"sensitivity":"internal","source_message_ids":["m1"]}],"ignored":[]}` +
			"\n```\nNo further prose.",
		FinishReason: "stop",
	}}}
	runtime := newExtractionBudgetRuntime(t, provider)

	result, err := (&LLMExtractor{Runtime: runtime, Config: Config{MaxSourceBytes: 4096}}).Extract(
		context.Background(),
		SessionRef{ID: "session-1"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep the decision."}}},
	)
	require.NoError(t, err)
	require.Len(t, result.Candidates, 1)
	require.Equal(t, "Use bounded extraction retries.", result.Candidates[0].Text)
	require.Len(t, provider.requests, 1, "a wrapper must not trigger an unnecessary retry")
}

func TestLLMExtractorRejectsUnrelatedJSONObject(t *testing.T) {
	provider := &extractionBudgetProvider{responses: []*llm.LLMResponse{{
		Content:      `{"unrelated":true}`,
		FinishReason: "stop",
	}}}
	runtime := newExtractionBudgetRuntime(t, provider)

	_, err := (&LLMExtractor{Runtime: runtime, Config: Config{MaxSourceBytes: 4096}}).Extract(
		context.Background(),
		SessionRef{ID: "session-1"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep the decision."}}},
	)
	require.ErrorContains(t, err, "invalid extraction JSON")
	require.ErrorContains(t, err, "missing records/ignored fields")
}

func TestLLMExtractorUsesJSONModeWhenProviderSupportsIt(t *testing.T) {
	provider := &extractionBudgetProvider{
		jsonMode: true,
		responses: []*llm.LLMResponse{{
			Content:      `{"records":[],"ignored":[]}`,
			FinishReason: "stop",
		}},
	}
	runtime := newExtractionBudgetRuntime(t, provider)

	_, err := (&LLMExtractor{
		Runtime: runtime,
		Config:  Config{MaxSourceBytes: 4096, ExtractionProvider: provider.Name()},
	}).Extract(
		context.Background(),
		SessionRef{ID: "session-json-mode"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep JSON."}}},
	)
	require.NoError(t, err)
	require.Len(t, provider.requests, 1)
	format, ok := provider.requests[0].Metadata["response_format"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "json_object", format["type"])
}

func TestLLMExtractorBoundsMalformedJSONCandidateScan(t *testing.T) {
	content := strings.Repeat("{", maxExtractionJSONCandidates+1) + `{"records":[],"ignored":[]}`
	provider := &extractionBudgetProvider{responses: []*llm.LLMResponse{{
		Content:      content,
		FinishReason: "stop",
	}}}
	runtime := newExtractionBudgetRuntime(t, provider)

	_, err := (&LLMExtractor{Runtime: runtime, Config: Config{MaxSourceBytes: 4096}}).Extract(
		context.Background(),
		SessionRef{ID: "session-1"},
		Transcript{Messages: []TranscriptMessage{{ID: "m1", Seq: 1, Role: "user", Content: "Keep the strict contract."}}},
	)
	require.ErrorContains(t, err, "invalid extraction JSON")
	require.Len(t, provider.requests, 1, "the candidate scan cap must not trigger another model call")
}
