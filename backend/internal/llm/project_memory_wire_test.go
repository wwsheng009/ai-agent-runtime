package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestGeminiProjectMemoryWire(t *testing.T) {
	stable := types.NewAssistantMessage("Project durable memory:\n- stable (id=mem_one)")
	stable.Metadata[types.MetadataKeyContextStage] = "project_memory"
	recall := types.NewAssistantMessage("Project memory recall:\n- recalled (id=mem_two)")
	recall.Metadata[types.MetadataKeyContextStage] = "project_memory_recall"
	ask := types.NewUserMessage("检查docs目录下的文档数量")
	req := &LLMRequest{
		Model:    "gemini-4-neon-high",
		Messages: []types.Message{*ask, *stable, *recall},
	}
	ctx, attempt := WithProjectMemoryAttempt(t.Context(), req.Messages, func() bool { return true })
	provider, err := NewProvider(&ProviderConfig{Type: "gemini", BaseURL: "http://localhost", DefaultModel: req.Model})
	require.NoError(t, err)
	p := provider.(*ProviderWrapper)
	_, _, raw, _, err := p.buildStreamingBody(ctx, p.toChatRequest(req))
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	require.Equal(t, []any{map[string]any{
		"role": "user",
		"parts": []any{
			map[string]any{"text": ask.Content},
			map[string]any{"text": stable.Content},
			map[string]any{"text": recall.Content},
		},
	}}, body["contents"])
	require.Equal(t, []bool{true, true}, attempt.Serialized())
	require.True(t, types.IsProjectMemoryProjection(req.Messages[1]))
	require.True(t, types.IsProjectMemoryProjection(req.Messages[2]))
}

func TestGeminiProjectMemoryAfterToolResponse(t *testing.T) {
	const text = "Project memory recall: quoted text"
	recall := types.NewAssistantMessage(text)
	recall.Metadata[types.MetadataKeyContextStage] = "project_memory_recall"
	history := []types.Message{
		*types.NewUserMessage("first"),
		*types.NewAssistantMessage(text), // A quotation is still a model turn.
		*types.NewUserMessage("next"),
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call_1", Name: "lookup"}}, Metadata: recall.Metadata},
		*types.NewToolMessage("call_1", "result"),
		*recall,
	}
	cfg := (RequestView{Protocol: "gemini", History: history}).Project()
	require.NoError(t, cfg.ProjectionError)
	body := wireRequest(t, (&adapter.GeminiAdapter{}).BuildRequest(cfg))
	items := wireArrayField(t, body, "contents")
	quote, _ := findWireMessage(t, items, text)
	require.Equal(t, "model", wireRole(quote))
	call, i := findWireMessage(t, items, "functionCall")
	response, j := findWireMessage(t, items, "functionResponse")
	require.Equal(t, "model", wireRole(call))
	require.Equal(t, i+1, j)
	require.Equal(t, "user", wireRole(response))
	last := items[len(items)-1].(map[string]any)
	require.Equal(t, "user", wireRole(last))
	require.Contains(t, wireArrayField(t, last, "parts"), map[string]any{"text": text})
}

func TestProjectMemoryAttemptRevalidatesBeforeFinalWire(t *testing.T) {
	memory := types.NewAssistantMessage("Project durable memory:\n- [decision] stale projection (id=mem_old)")
	memory.Metadata["context_stage"] = "project_memory"
	memory.Metadata["context_snapshot"] = true
	memory.Metadata["memory_version"] = 2

	current := true
	ctx, attempt := WithProjectMemoryAttempt(context.Background(), []types.Message{*memory}, func() bool {
		return current
	})
	req := &LLMRequest{Messages: []types.Message{*memory}}

	require.False(t, revalidateProjectMemory(ctx, req))
	wire, err := marshalProtocolRequestBody(ctx, "openai", map[string]interface{}{
		"messages": req.Messages,
	})
	require.NoError(t, err)
	require.Equal(t, []bool{true}, attempt.Serialized())
	require.Contains(t, string(wire), "stale projection")

	// Source invalidation is checked again at the provider boundary. The
	// request is rebuilt without the whole derived block, never with edited
	// memory prose or a stale citation list.
	current = false
	require.True(t, revalidateProjectMemory(ctx, req))
	require.Empty(t, req.Messages)
	wire, err = marshalProtocolRequestBody(ctx, "openai", map[string]interface{}{
		"messages": req.Messages,
	})
	require.NoError(t, err)
	require.Equal(t, []bool{false}, attempt.Serialized())
	require.False(t, strings.Contains(string(wire), "stale projection"))
}
