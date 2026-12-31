package adapter

import (
	"encoding/json"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// A provider's item.done is not evidence of local execution. Only a matching
// assistant call followed by a tool result in the step's history proves that.
type codexRecordedCall struct {
	name, input  string
	custom, done bool
}

func (r *CodexRecovery) observeCall(item map[string]any, event string, index int) bool {
	id, _ := item["call_id"].(string)
	name, _ := item["name"].(string)
	if strings.TrimSpace(id) == "" || strings.TrimSpace(name) == "" || item["namespace"] != nil {
		return false
	}
	if r.observed == nil {
		r.observed = make(map[string]codexRecordedCall)
	}
	c := codexRecordedCall{name: name, custom: item["type"] == "custom_tool_call"}
	prev, seen := r.observed[id]
	if seen && (prev.name != name || prev.custom != c.custom) {
		return false
	}
	if event == "response.output_item.added" {
		if seen || index < 0 || r.active[index] != "" {
			return false
		}
		if r.active == nil {
			r.active = make(map[int]string)
		}
		r.active[index], r.observed[id] = id, c
		return true
	}
	if event != "response.output_item.done" && event != "response.failed" && event != "response.completed" {
		return false
	}
	field := "arguments"
	if c.custom {
		field = "input"
	}
	c.input, c.done = item[field].(string)
	if !c.done || item["status"] != nil && item["status"] != "completed" || prev.done && c != prev {
		return false
	}
	if active := r.active[index]; active != "" && active != id {
		return false
	}
	delete(r.active, index)
	r.observed[id] = c
	return true
}

func (c codexRecordedCall) matches(other codexRecordedCall) bool {
	if !c.done || !other.done || c.name != other.name || c.custom != other.custom {
		return false
	}
	if c.custom {
		return c.input == other.input
	}
	// Compare JSON objects without depending on whitespace or key order.
	// Do not silently round a large integer into a different argument.
	var args map[string]any
	d := json.NewDecoder(strings.NewReader(other.input))
	d.UseNumber()
	if !json.Valid([]byte(other.input)) || d.Decode(&args) != nil || args == nil {
		return false
	}
	raw, err := json.Marshal(args)
	return err == nil && c.input == string(raw)
}

// BindHistory validates all tool evidence before authorizing a resample.
// Ambiguous or unpaired IDs stay reserved but never authorize recovery.
func (r *CodexRecovery) BindHistory(messages []types.Message) bool {
	prior := make(map[string]codexRecordedCall)
	for _, msg := range messages {
		switch msg.Role {
		case "assistant":
			for _, call := range msg.ToolCalls {
				id := strings.TrimSpace(call.ID)
				if _, seen := prior[id]; seen {
					prior[id] = codexRecordedCall{}
					continue
				}
				entry := codexRecordedCall{name: call.Name, custom: call.Type == "custom_tool_call"}
				if entry.custom {
					entry.input = call.RawInput
				} else if call.Args == nil {
					entry.input = "{}"
				} else if raw, err := json.Marshal(call.Args); err == nil {
					entry.input = string(raw)
				}
				prior[id] = entry
			}
		case "tool":
			id := strings.TrimSpace(msg.ToolCallID)
			entry := prior[id]
			if entry.done {
				entry = codexRecordedCall{}
			}
			entry.done = true
			prior[id] = entry
		}
	}
	for id, call := range r.observed {
		if !prior[id].matches(call) {
			return false
		}
	}
	r.prior = prior
	return true
}

func (r *CodexRecovery) repeatedCall(calls []map[string]any) bool {
	seen := make(map[string]bool, len(calls))
	for _, call := range calls {
		id, _ := call["id"].(string)
		if _, reserved := r.prior[id]; reserved || seen[id] {
			return true
		}
		seen[id] = true
	}
	return false
}
