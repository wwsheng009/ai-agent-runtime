package adapter

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
)

type CodexOutputEvidence struct {
	StripInternal bool
	done          []map[string]any
	refs          map[int]codexOutputRef
	bytes         int
	invalid       bool
	rejection     string
}

// RejectionReason is a bounded diagnostic for a missing output snapshot.
func (evidence *CodexOutputEvidence) RejectionReason() string {
	if evidence.rejection != "" {
		return evidence.rejection
	}
	return "output_unverified"
}

// CodexContinuationItem projects a decoded wire item for comparison only.
// Keep unknown fields and tool-result metadata significant. In particular,
// never normalize the wire input itself or modify a nested argument/result.
func CodexContinuationItem(item map[string]any) map[string]any {
	switch item["type"] {
	case "message", "function_call", "custom_tool_call", "reasoning":
	default:
		return item
	}
	var copyItem map[string]any
	edit := func() map[string]any {
		if copyItem == nil {
			copyItem = maps.Clone(item)
		}
		return copyItem
	}
	// A relay may duplicate the turn attribution in metadata. Only ignore
	// that exact shape, never an arbitrary extension named metadata.
	if meta, ok := item["metadata"].(map[string]any); ok && len(meta) == 1 {
		if _, ok := meta["turn_id"].(string); ok {
			delete(edit(), "metadata")
		}
	}
	const internal = "internal_chat_message_metadata_passthrough"
	if meta, ok := item[internal].(map[string]any); ok {
		rest := maps.Clone(meta)
		delete(rest, "turn_id")
		delete(rest, "create_time")
		delete(rest, "content_token_count")
		if len(rest) == 0 {
			delete(edit(), internal)
		} else {
			edit()[internal] = rest
		}
	}
	parts, ok := item["content"].([]any)
	if ok && item["type"] == "reasoning" && len(parts) == 0 {
		delete(edit(), "content")
	}
	if ok && item["type"] == "message" {
		var clean []any
		for i, part := range parts {
			p, _ := part.(map[string]any)
			if logs, ok := p["logprobs"].([]any); ok && len(logs) == 0 && p["type"] == "output_text" {
				if clean == nil {
					clean = slices.Clone(parts)
					edit()["content"] = clean
				}
				cloned := maps.Clone(p)
				delete(cloned, "logprobs")
				clean[i] = cloned
			}
		}
	}
	if copyItem != nil {
		return copyItem
	}
	return item
}

type codexOutputRef struct {
	id, kind, callID, name, role string
}

func (ref codexOutputRef) matches(item map[string]any) bool {
	return (ref.id == "" || ref.id == item["id"]) &&
		(ref.kind == "" || ref.kind == item["type"]) &&
		(ref.callID == "" || ref.callID == item["call_id"]) &&
		(ref.name == "" || ref.name == item["name"]) &&
		(ref.role == "" || ref.role == item["role"])
}

func (evidence *CodexOutputEvidence) recordRef(index int, itemID string, added map[string]any) bool {
	if index < len(evidence.done) {
		return false
	}
	if evidence.refs == nil {
		evidence.refs = make(map[int]codexOutputRef)
	}
	ref := evidence.refs[index]
	if added != nil {
		if ref.kind != "" {
			return false
		}
		ref.kind, _ = added["type"].(string)
		if ref.kind == "" {
			return false
		}
		ref.callID, _ = added["call_id"].(string)
		ref.name, _ = added["name"].(string)
		ref.role, _ = added["role"].(string)
		if id, exists := added["id"]; exists {
			value, ok := id.(string)
			if !ok || value == "" || itemID != "" && itemID != value {
				return false
			}
			itemID = value
		}
	}
	if itemID != "" {
		if ref.id != "" && ref.id != itemID {
			return false
		}
		ref.id = itemID
	}
	evidence.refs[index] = ref
	return true
}

func (evidence *CodexOutputEvidence) Observe(kind string, payload []byte, budget int) ([]byte, int) {
	if evidence.invalid {
		return nil, 0
	}
	switch kind {
	case "response.output_item.added", "response.output_item.done", "response.completed":
	default:
		if !strings.HasPrefix(kind, "response.output_") && !strings.HasSuffix(kind, ".delta") {
			return nil, 0
		}
	}
	evidence.invalid = true
	if len(payload) > budget {
		evidence.rejection = "snapshot_limit"
		return nil, 0
	}
	var event struct {
		Index    *int           `json:"output_index"`
		ItemID   string         `json:"item_id"`
		Item     map[string]any `json:"item"`
		Response struct {
			ID         string          `json:"id"`
			Status     string          `json:"status"`
			Error      any             `json:"error"`
			Incomplete any             `json:"incomplete_details"`
			Output     json.RawMessage `json:"output"`
		} `json:"response"`
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&event) != nil {
		return nil, 0
	}
	if kind != "response.completed" {
		evidence.bytes += len(payload)
		if evidence.bytes > budget {
			evidence.rejection = "snapshot_limit"
			return nil, 0
		}
		if event.Index == nil || *event.Index < 0 {
			return nil, 0
		}
		switch kind {
		case "response.output_item.done":
			if *event.Index != len(evidence.done) || event.Item == nil || event.ItemID != "" && event.ItemID != event.Item["id"] {
				return nil, 0
			}
			evidence.done = append(evidence.done, event.Item)
		case "response.output_item.added":
			if event.Item == nil || !evidence.recordRef(*event.Index, event.ItemID, event.Item) {
				return nil, 0
			}
		default:
			if !evidence.recordRef(*event.Index, event.ItemID, nil) {
				return nil, 0
			}
		}
		evidence.invalid = false
		return nil, 0
	}
	result := event.Response
	if result.Status != "completed" || strings.TrimSpace(result.ID) == "" || result.Error != nil || result.Incomplete != nil {
		return nil, 0
	}
	// Like codex-rs, use the ordered OutputItemDone stream as the primary
	// evidence. Relays may omit the completed snapshot or send [] to save
	// bandwidth. A nonempty snapshot must still corroborate every done item.
	var output []map[string]any
	if result.Output != nil {
		dec := json.NewDecoder(bytes.NewReader(result.Output))
		dec.UseNumber()
		if dec.Decode(&output) != nil || output == nil {
			return nil, 0
		}
	}
	if len(evidence.done) > 0 {
		if len(output) > 0 && !reflect.DeepEqual(evidence.done, output) {
			evidence.rejection = "output_conflict"
			return nil, 0
		}
		output = evidence.done
	} else if output == nil {
		return nil, 0
	}
	for index, ref := range evidence.refs {
		if index >= len(output) || !ref.matches(output[index]) {
			evidence.rejection = "output_conflict"
			return nil, 0
		}
	}
	ids, calls := make(map[string]bool), make(map[string]bool)
	for index, item := range output {
		id, _ := item["id"].(string)
		if id != "" && ids[id] || !validContinuationItem(item, calls) {
			return nil, 0
		}
		ids[id] = true
		replay := ensureCodexInputItemID(item)
		if id != "" && replay["id"] != id {
			return nil, 0
		}
		if evidence.StripInternal {
			replay = stripCodexInternalFields(replay)
		}
		output[index] = CodexContinuationItem(replay)
	}
	encoded, err := json.Marshal(output)
	if err != nil || len(encoded) > budget {
		evidence.rejection = "snapshot_limit"
		return nil, 0
	}
	return encoded, len(output)
}

func validContinuationItem(item map[string]any, calls map[string]bool) bool {
	if status, exists := item["status"]; exists && status != "completed" {
		return false
	}
	if id, exists := item["id"]; exists {
		value, ok := id.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return false
		}
	}
	switch item["type"] {
	case "message":
		content, ok := item["content"].([]any)
		return ok && len(content) > 0 && item["role"] == "assistant"
	case "reasoning":
		return isReplayableCodexReasoningItem(item)
	case "function_call", "custom_tool_call":
		callID, _ := item["call_id"].(string)
		name, _ := item["name"].(string)
		if strings.TrimSpace(callID) == "" || strings.TrimSpace(name) == "" || calls[callID] {
			return false
		}
		calls[callID] = true
		if item["type"] == "custom_tool_call" {
			_, ok := item["input"].(string)
			return ok
		}
		arguments, _ := item["arguments"].(string)
		return json.Valid([]byte(arguments))
	}
	return false
}
