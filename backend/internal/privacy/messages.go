package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"
)

// RedactMessages runs after protocol conversion and before serialization,
// request diagnostics, retries and WebSocket framing. Only message roots are
// detached. Routing, tool definitions, schema keys and binary parts stay intact.
func (c Config) RedactMessages(body map[string]any) error {
	if !c.Enabled || len(c.Rules) == 0 {
		return nil
	}
	matchers, err := compileRules(c.Rules)
	if err != nil {
		return err
	}
	m := requestMasker{matchers: matchers, placeholders: make(map[string]string), remaining: 16 << 20}
	for _, key := range []string{"instructions", "system", "systemInstruction", "system_instruction", "messages", "contents", "input"} {
		value, ok := body[key]
		if !ok || value == nil {
			continue
		}
		before := m.matches
		masked, err := m.walk(value, false)
		if err != nil {
			return err
		}
		if m.matches != before {
			body[key] = masked
		}
	}
	return nil
}

func decode(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	err := d.Decode(&v)
	return v, err
}

// Protocol objects have known message fields. Tool payloads may use arbitrary
// user-defined keys, so visit all their string values without renaming keys.
func (m *requestMasker) walk(value any, payload bool) (any, error) {
	switch v := value.(type) {
	case string:
		return m.mask(v)
	case nil, bool, int, int32, int64, float32, float64, json.Number:
		return value, nil
	case []map[string]any:
		items := make([]any, len(v))
		for i, child := range v {
			items[i] = child
		}
		return m.walk(items, payload)
	case []any:
		items := make([]any, len(v))
		for i, child := range v {
			masked, err := m.walk(child, payload)
			if err != nil {
				return nil, err
			}
			items[i] = masked
		}
		return items, nil
	case map[string]any:
		// Adapter maps can share content with local history. Clone containers,
		// but keep opaque image data and other untouched fields by reference.
		out := maps.Clone(v)
		// Keep automatic placeholder numbering stable across retries.
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child := v[key]
			var masked any
			var err error
			switch {
			case payload:
				masked, err = m.walk(child, true)
			case key == "arguments":
				masked, err = m.arguments(child)
			default:
				switch key {
				case "content", "text", "parts", "thinking", "reasoning_content", "reasoning", "summary", "refusal",
					"tool_calls", "function", "function_call", "functionCall", "functionResponse", "function_response", "output":
					masked, err = m.walk(child, false)
				case "input", "args", "response":
					masked, err = m.walk(child, true)
				default:
					continue
				}
			}
			if err != nil {
				return nil, err
			}
			out[key] = masked
		}
		return out, nil
	default:
		// Typed parts and json.RawMessage must be inspected in their wire
		// representation. UseNumber keeps large integers in tool inputs exact.
		data, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("privacy: cannot encode message part")
		}
		part, err := decode(data)
		if err != nil {
			return nil, fmt.Errorf("privacy: cannot decode message part")
		}
		return m.walk(part, payload)
	}
}

// OpenAI and Responses encode function arguments as a JSON string. Re-encode
// after masking so quotes and backslashes in a replacement remain valid data.
func (m *requestMasker) arguments(value any) (any, error) {
	if raw, ok := value.(string); ok {
		trimmed := strings.TrimSpace(raw)
		if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(raw)) {
			parsed, err := decode([]byte(raw))
			if err != nil {
				return nil, fmt.Errorf("privacy: cannot decode tool arguments")
			}
			before := m.matches
			masked, err := m.walk(parsed, true)
			if err != nil {
				return nil, err
			}
			if m.matches == before {
				return raw, nil
			}
			data, err := json.Marshal(masked)
			if err != nil {
				return nil, fmt.Errorf("privacy: cannot encode tool arguments")
			}
			return string(data), nil
		}
	}
	return m.walk(value, true)
}
