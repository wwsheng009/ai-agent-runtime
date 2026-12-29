package adapter

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCodexLiteMixedDeclarations(t *testing.T) {
	tools := []map[string]any{
		{"type": "web_search"},
		{"type": "function", "name": "lookup"},
		{"type": "namespace", "name": "clock", "tools": []map[string]any{{"type": "function", "name": "sleep"}}},
		{"type": "custom", "name": "apply_patch"},
		{"type": "namespace", "name": "functions", "description": "existing", "tools": []map[string]any{{"type": "function", "name": "view"}}},
		{"type": "image_generation"},
	}
	cfg := RequestConfig{
		Model: "custom", Stream: true, UseResponsesLite: true, Functions: tools,
		ToolChoice: "none", ReasoningEffort: "xhigh",
		Metadata: map[string]any{
			"parallel_tool_calls": true,
			"extra_body":          map[string]any{"tools": []any{}, "instructions": "stale", "extension": "kept"},
		},
		Messages: []map[string]any{
			{"role": "system", "content": "base"},
			{"role": "developer", "content": "guidance"},
			{"role": "user", "content": "task"},
		},
	}
	a := &CodexAdapter{}
	body := a.BuildRequest(cfg)
	require.NotContains(t, body, "tools")
	require.NotContains(t, body, "instructions")
	require.Equal(t, "kept", body["extension"])
	require.Contains(t, cfg.Metadata["extra_body"], "instructions")
	require.NotContains(t, body, "max_output_tokens")
	require.Equal(t, "none", body["tool_choice"])
	require.Equal(t, false, body["parallel_tool_calls"])
	require.Equal(t, map[string]any{"effort": "xhigh", "context": "all_turns"}, body["reasoning"])
	require.Equal(t, []string{"reasoning.encrypted_content"}, body["include"])
	require.Equal(t, map[string]any{"verbosity": "low"}, body["text"])
	input := body["input"].([]map[string]any)
	require.Len(t, input, 4)
	require.Equal(t, "additional_tools", input[0]["type"])
	require.Equal(t, "developer", input[1]["role"])
	require.Equal(t, "developer", input[2]["role"])
	require.Equal(t, "user", input[3]["role"])
	ds := CodexToolDeclarations(body).([]map[string]any)
	require.Len(t, ds, 4)
	require.Equal(t, "web_search", ds[0]["type"])
	require.Equal(t, "functions", ds[1]["name"])
	require.Equal(t, "existing", ds[1]["description"])
	require.Equal(t, tools[2], ds[2])
	require.Equal(t, tools[5], ds[3])
	members := ds[1]["tools"].([]map[string]any)
	require.Len(t, members, 3)
	require.Equal(t, "lookup", members[0]["name"])
	require.Equal(t, "apply_patch", members[1]["name"])
	require.Equal(t, "view", members[2]["name"])
	require.Len(t, tools[4]["tools"], 1)
	require.Equal(t, body, a.BuildRequest(cfg))
}

func TestCodexLiteToolFreeAndStructured(t *testing.T) {
	a := &CodexAdapter{}
	cfg := RequestConfig{Model: "test", Stream: true, UseResponsesLite: true}
	body := a.BuildRequest(cfg)
	require.Empty(t, body["input"])
	require.Nil(t, CodexToolDeclarations(body))
	require.Equal(t, "auto", body["tool_choice"])
	require.Equal(t, false, body["parallel_tool_calls"])
	require.Equal(t, map[string]any{"effort": "low", "context": "all_turns"}, body["reasoning"])
	require.Equal(t, "true", a.BuildHeaders(AdapterConfig{RequestBody: body, UseResponsesLite: true})[CodexResponsesLiteHeader])
	cfg.Metadata = map[string]any{
		"response_format": map[string]any{"type": "json_schema", "name": "result", "schema": map[string]any{"type": "object"}},
		"extra_body": map[string]any{
			"text":      map[string]any{"verbosity": "high"},
			"reasoning": map[string]any{"effort": "high", "summary": "detailed"},
		},
	}
	body = a.BuildRequest(cfg)
	text := body["text"].(map[string]any)
	require.Equal(t, "high", text["verbosity"])
	require.Equal(t, "result", text["format"].(map[string]any)["name"])
	require.Equal(t, map[string]any{"effort": "high", "context": "all_turns", "summary": "detailed"}, body["reasoning"])
}
