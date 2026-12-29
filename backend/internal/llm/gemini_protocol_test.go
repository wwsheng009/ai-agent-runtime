package llm

import (
	"testing"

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

func TestGeminiToolResponseIsSerializedAsFunctionResponse(t *testing.T) {
	message := providerMessageToAdapterMessage(Message{
		Role:       "tool",
		Content:    `{"ok":true}`,
		ToolCallID: "call_0",
		Metadata:   map[string]interface{}{"tool_name": "lookup"},
	}, "gemini", "mdkj_gemini", "gemini-3.8-flash")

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
