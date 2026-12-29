package adapter

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

var codexToolVaultRef = regexp.MustCompile(`pirten_ref:v1:[A-Za-z0-9_-]+={0,2}`)

// Reading another session's logs can copy opaque vault references into tool
// text. Only mask those copies. The provider-issued reasoning id and
// encrypted_content must replay verbatim. Native items may alias history.
func redactCodexToolReferences(input []map[string]any) []map[string]any {
	for i, item := range input {
		switch item["type"] {
		case "function_call_output", "custom_tool_call_output":
			var masked any
			switch out := item["output"].(type) {
			case string:
				if strings.Contains(out, "pirten_ref:v1:") {
					masked = codexToolVaultRef.ReplaceAllString(out, "[REDACTED]")
				}
			case []any:
				masked = redactCodexToolParts(out)
			case []map[string]any:
				masked = redactCodexToolParts(out)
			}
			if masked != nil {
				input[i] = maps.Clone(item)
				input[i]["output"] = masked
			}
		}
	}
	return input
}

// JSON-decoded and in-process replay use different slice types. Preserve
// both, including any image or file parts, and copy only changed text.
func redactCodexToolParts[T any](parts []T) any {
	var changed []T
	for i, part := range parts {
		record, _ := any(part).(map[string]any)
		text, _ := record["text"].(string)
		if !strings.Contains(text, "pirten_ref:v1:") {
			continue
		}
		if changed == nil {
			changed = slices.Clone(parts)
		}
		copyPart := maps.Clone(record)
		copyPart["text"] = codexToolVaultRef.ReplaceAllString(text, "[REDACTED]")
		changed[i] = any(copyPart).(T)
	}
	if changed == nil {
		return nil
	}
	return changed
}
