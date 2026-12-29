package adapter

import (
	"cmp"
	"strings"
)

// Like codex-rs create_tools_json_for_responses_lite, coalesce only callable
// tools. Hosted tools (e.g. image_generation) and other namespaces are peers
// of functions, not members. Preserve the position of the first member.
func codexLiteTools(tools []map[string]any) []map[string]any {
	var declarations, members []map[string]any
	var functions map[string]any
	for _, tool := range tools {
		switch tool["type"] {
		case "function", "custom":
			members = append(members, tool)
		case "namespace":
			if tool["name"] != "functions" {
				declarations = append(declarations, tool)
				continue
			}
			nested := decodeToolsToMaps(tool["tools"])
			if len(nested) == 0 {
				continue
			}
			members = append(members, nested...)
		default:
			declarations = append(declarations, tool)
			continue
		}
		if functions == nil {
			functions = map[string]any{
				"type": "namespace", "name": "functions",
				"description": "Functions available for this task.",
			}
			declarations = append(declarations, functions)
		}
		if tool["type"] == "namespace" {
			if description, ok := tool["description"].(string); ok && strings.TrimSpace(description) != "" {
				functions["description"] = description
			}
		}
	}
	if functions != nil {
		functions["tools"] = members
	}
	return declarations
}

// Do not let extensions reintroduce top-level tools or instructions alongside
// the frozen Lite prefix. Other provider extensions still pass through.
func codexLiteExtraBody(extra map[string]any) map[string]any {
	if _, hasTools := extra["tools"]; !hasTools {
		if _, hasInstructions := extra["instructions"]; !hasInstructions {
			return extra
		}
	}
	filtered := cloneInterfaceMap(extra)
	delete(filtered, "tools")
	delete(filtered, "instructions")
	return filtered
}

// Lite uses all-turn reasoning, including for tool-free and structured turns.
// Preserve explicit controls without adding summary=auto on every request.
func applyCodexLiteControls(request map[string]any, config RequestConfig) {
	extra, _ := openAICompatibleMetadataObject(config.Metadata, "extra_body")
	options, _ := openAICompatibleMetadataObject(extra, "reasoning")
	effort := cmp.Or(NormalizeCodexReasoningEffort(config.ReasoningEffort),
		strings.TrimSpace(stringFromMetadata(options, "effort")), "low")
	reasoning := map[string]any{"effort": effort, "context": "all_turns"}
	summary := cmp.Or(stringFromMetadata(config.Metadata, "reasoning_summary"), stringFromMetadata(options, "summary"))
	switch summary {
	case "auto", "concise", "detailed":
		reasoning["summary"] = summary
	}
	request["reasoning"] = reasoning
	request["include"] = []string{"reasoning.encrypted_content"}
	text, _ := request["text"].(map[string]any)
	if text == nil {
		text = make(map[string]any)
		request["text"] = text
	}
	extraText, _ := openAICompatibleMetadataObject(extra, "text")
	mergeOpenAICompatibleExtraBody(text, extraText)
	switch verbosity := stringFromMetadata(config.Metadata, "verbosity"); verbosity {
	case "low", "medium", "high":
		text["verbosity"] = verbosity
	default:
		if text["verbosity"] == nil {
			text["verbosity"] = "low"
		}
	}
}

// CodexToolDeclarations returns only the stable declaration prefix, not the
// rest of input (which changes on every turn).
func CodexToolDeclarations(body map[string]any) any {
	if tools := body["tools"]; tools != nil {
		return tools
	}
	var first map[string]any
	switch input := body["input"].(type) {
	case []map[string]any:
		if len(input) > 0 {
			first = input[0]
		}
	case []any:
		if len(input) > 0 {
			first, _ = input[0].(map[string]any)
		}
	}
	if first["type"] == "additional_tools" {
		return first["tools"]
	}
	return nil
}
