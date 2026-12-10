package llm

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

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
