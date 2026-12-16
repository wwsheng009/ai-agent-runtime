package providercompat

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	llmadapter "github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

func inlineReasoningTestContext(mode, unclosedPolicy string) Context {
	return Context{
		Protocol: "openai",
		Model:    "test-model",
		ConfiguredCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"test-model": {
				InlineReasoning: &agentconfig.InlineReasoningConfig{
					Mode:           mode,
					UnclosedPolicy: unclosedPolicy,
				},
			},
		},
	}
}

func inlineTestSSE(dataLines ...string) string {
	var builder strings.Builder
	for _, line := range dataLines {
		builder.WriteString("data: ")
		builder.WriteString(line)
		builder.WriteString("\n\n")
	}
	builder.WriteString("data: [DONE]\n\n")
	return builder.String()
}

func inlineChoiceChunk(t *testing.T, delta map[string]interface{}, finishReason interface{}) string {
	t.Helper()
	choice := map[string]interface{}{
		"index": 0,
		"delta": delta,
	}
	if finishReason != nil {
		choice["finish_reason"] = finishReason
	}
	payload, err := json.Marshal(map[string]interface{}{
		"id":      "chatcmpl-test",
		"object":  "chat.completion.chunk",
		"choices": []interface{}{choice},
	})
	if err != nil {
		t.Fatalf("marshal chunk: %v", err)
	}
	return string(payload)
}

func runInlineStream(t *testing.T, ctx Context, chunks ...string) (map[string]interface{}, string, string) {
	t.Helper()
	reader := NormalizeStreamReader(ctx, strings.NewReader(inlineTestSSE(chunks...)))
	var textBuilder, reasoningBuilder strings.Builder
	msg, err := (&llmadapter.OpenAIAdapter{}).HandleResponse(true, reader, llmadapter.StreamCallbacks{
		OnText:      func(content string) { textBuilder.WriteString(content) },
		OnReasoning: func(reasoning string) { reasoningBuilder.WriteString(reasoning) },
	})
	if err != nil {
		t.Fatalf("HandleResponse failed: %v", err)
	}
	if closer, ok := reader.(io.Closer); ok {
		_ = closer.Close()
	}
	return msg, textBuilder.String(), reasoningBuilder.String()
}

func TestInlineReasoningStreamSplitsClosedBlocksAndAnswerWrapper(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, "")
	msg, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": "<analysis>thin"}, nil),
		inlineChoiceChunk(t, map[string]interface{}{"content": "king</analysis>\n\n<summary>final "}, nil),
		inlineChoiceChunk(t, map[string]interface{}{"content": "answer</summary>"}, "stop"),
	)
	if reasoning != "thinking" {
		t.Fatalf("reasoning = %q, want thinking", reasoning)
	}
	if text != "final answer" {
		t.Fatalf("text = %q, want final answer", text)
	}
	if got, _ := msg["content"].(string); got != "final answer" {
		t.Fatalf("assistant content = %q, want final answer", got)
	}
	if got, _ := msg["reasoning_content"].(string); got != "thinking" {
		t.Fatalf("assistant reasoning_content = %q, want thinking", got)
	}
}

func TestInlineReasoningStreamSingleChunkCrossingBoundary(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, "")
	_, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": "<analysis>reason</analysis>body"}, "stop"),
	)
	if reasoning != "reason" || text != "body" {
		t.Fatalf("got text=%q reasoning=%q, want body/reason", text, reasoning)
	}
}

func TestInlineReasoningStreamTagsSplitAcrossChunks(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, "")
	_, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": "<thin"}, nil),
		inlineChoiceChunk(t, map[string]interface{}{"content": "king>ratio"}, nil),
		inlineChoiceChunk(t, map[string]interface{}{"content": "nal</thinking>answer"}, "stop"),
	)
	if reasoning != "rational" || text != "answer" {
		t.Fatalf("got text=%q reasoning=%q, want answer/rational", text, reasoning)
	}
}

func TestInlineReasoningStreamToolCallFlushesUnclosedReasoning(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, agentconfig.InlineReasoningUnclosedToolCalls)
	toolCalls := []interface{}{
		map[string]interface{}{
			"index": 0,
			"id":    "call_1",
			"type":  "function",
			"function": map[string]interface{}{
				"name":      "read_file",
				"arguments": "{\"path\":\"a.txt\"}",
			},
		},
	}
	msg, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": "<thinking>need tool"}, nil),
		inlineChoiceChunk(t, map[string]interface{}{"tool_calls": toolCalls}, "tool_calls"),
	)
	if reasoning != "need tool" {
		t.Fatalf("reasoning = %q, want need tool", reasoning)
	}
	if text != "" {
		t.Fatalf("text = %q, want empty", text)
	}
	if got, _ := msg["content"].(string); got != "" {
		t.Fatalf("assistant content = %q, want empty", got)
	}
	calls, ok := msg["tool_calls"].([]map[string]interface{})
	if !ok || len(calls) != 1 {
		t.Fatalf("tool calls = %#v, want 1 call", msg["tool_calls"])
	}
}

func TestInlineReasoningStreamUnclosedWithoutToolsKeepsContent(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, agentconfig.InlineReasoningUnclosedToolCalls)
	msg, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": "<thinking>visible answer"}, "stop"),
	)
	if reasoning != "" {
		t.Fatalf("reasoning = %q, want empty", reasoning)
	}
	if text != "visible answer" {
		t.Fatalf("text = %q, want visible answer", text)
	}
	if got, _ := msg["content"].(string); got != "visible answer" {
		t.Fatalf("assistant content = %q, want visible answer", got)
	}
}

func TestInlineReasoningStreamAlwaysRoutesUnclosedToReasoning(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, agentconfig.InlineReasoningUnclosedAlways)
	_, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": "<thinking>still thinking"}, "stop"),
	)
	if reasoning != "still thinking" || text != "" {
		t.Fatalf("got text=%q reasoning=%q, want empty/still thinking", text, reasoning)
	}
}

func TestInlineReasoningStreamFinalAnswerWrapperKeepsAnswer(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, agentconfig.InlineReasoningUnclosedToolCalls)
	content := "<final answer>\n<thinking>We have enough.\n\n**结论**\n- done"
	_, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": content}, "stop"),
	)
	if reasoning != "" {
		t.Fatalf("reasoning = %q, want empty (final answer must not be swallowed)", reasoning)
	}
	if !strings.Contains(text, "**结论**") || !strings.Contains(text, "- done") {
		t.Fatalf("final answer lost: %q", text)
	}
	if strings.Contains(text, "<thinking>") || strings.Contains(text, "<final answer>") {
		t.Fatalf("control tags leaked into content: %q", text)
	}
}

func TestInlineReasoningStreamSkipsWhenStructuredReasoningPresent(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, "")
	_, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{
			"reasoning_content": "real reason",
			"content":           "<thinking>literal",
		}, "stop"),
	)
	if reasoning != "real reason" {
		t.Fatalf("reasoning = %q, want real reason", reasoning)
	}
	if text != "<thinking>literal" {
		t.Fatalf("content should stay untouched when structured reasoning exists, got %q", text)
	}
}

func TestInlineReasoningStreamPlainContentNotMisclassified(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, "")
	body := "A paragraph mentioning <thinking> as markup"
	_, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": body}, "stop"),
	)
	if reasoning != "" || text != body {
		t.Fatalf("got text=%q reasoning=%q, want unchanged content", text, reasoning)
	}
}

func TestInlineReasoningStreamOffPreservesLegacyBehavior(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeOff, "")
	body := "<thinking>treated as content"
	_, text, reasoning := runInlineStream(t, ctx,
		inlineChoiceChunk(t, map[string]interface{}{"content": body}, "stop"),
	)
	if reasoning != "" || text != body {
		t.Fatalf("mode off changed content: text=%q reasoning=%q", text, reasoning)
	}
}

func TestNormalizeAssistantMessageInlineReasoningNonStreaming(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, "")
	normalized := NormalizeAssistantMessage(ctx, map[string]interface{}{
		"role":    "assistant",
		"content": "<analysis>think</analysis>\n<summary>answer</summary>",
	})
	if got, _ := normalized["content"].(string); got != "answer" {
		t.Fatalf("content = %q, want answer", got)
	}
	if got, _ := normalized["reasoning_content"].(string); got != "think" {
		t.Fatalf("reasoning_content = %q, want think", got)
	}
	if _, ok := normalized[assistantReasoningDetailsKey]; !ok {
		t.Fatalf("expected reasoning_details after normalization: %#v", normalized)
	}
}

func TestNormalizeAssistantMessageKeepsStructuredReasoning(t *testing.T) {
	ctx := inlineReasoningTestContext(agentconfig.InlineReasoningModeAuto, "")
	normalized := NormalizeAssistantMessage(ctx, map[string]interface{}{
		"role":              "assistant",
		"content":           "<thinking>literal",
		"reasoning_content": "real",
	})
	if got, _ := normalized["content"].(string); got != "<thinking>literal" {
		t.Fatalf("content = %q, want untouched", got)
	}
	if got, _ := normalized["reasoning_content"].(string); got != "real" {
		t.Fatalf("reasoning_content = %q, want real", got)
	}
}

func TestInlineReasoningConfigResolutionExactOverridesWildcard(t *testing.T) {
	ctx := normalizeContext(Context{
		Protocol: "openai",
		Model:    "m-off",
		ConfiguredCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"*": {
				InlineReasoning: &agentconfig.InlineReasoningConfig{Mode: agentconfig.InlineReasoningModeAuto},
			},
			"m-off": {
				InlineReasoning: &agentconfig.InlineReasoningConfig{Mode: agentconfig.InlineReasoningModeOff},
			},
		},
	})
	if ctx.InlineReasoning != nil {
		t.Fatalf("explicit off entry must block wildcard fallback, got %+v", ctx.InlineReasoning)
	}
	wildcard := normalizeContext(Context{
		Protocol: "openai",
		Model:    "other",
		ConfiguredCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"*": {
				InlineReasoning: &agentconfig.InlineReasoningConfig{Mode: agentconfig.InlineReasoningModeAuto},
			},
		},
	})
	if wildcard.InlineReasoning == nil || wildcard.InlineReasoning.Mode != agentconfig.InlineReasoningModeAuto {
		t.Fatalf("wildcard policy not resolved: %+v", wildcard.InlineReasoning)
	}
}
