package agent

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	responseOutputItemsMetadataKey = "response_output_items"
	reasoningDetailsMetadataKey    = "reasoning_details"
	repairedToolCallIDPrefix       = "toolcall_repair_"
)

// toolCallIDRepair records one provider-issued tool call id that collided with
// an already-recorded id (or an earlier call in the same response) and was
// rewritten before execution.
type toolCallIDRepair struct {
	Index    int
	ToolName string
	OldID    string
	NewID    string
	Scope    string
}

// repairDuplicateActionToolCallIDs enforces conversation-wide tool call_id
// uniqueness for one provider response before it is appended to history and
// executed.
//
// The Responses API requires a call_id to appear at most once in the input
// trace. Providers can reuse a call_id across responses (for example an
// upstream tool-call cache replaying the same apply_patch after context
// compaction, or ids derived from tool arguments). If the duplicate is
// executed again, history ends up with two different tool outputs under one
// call_id and the next Codex request fails local validation with
// codex_tool_trace_invalid ("duplicate tool output call_id").
//
// Rewriting only the colliding response's call_id keeps existing history
// intact. Both the executable ToolCalls and every persisted copy of
// response_output_items (reasoning block metadata and reasoning_details) are
// updated so the next request replays the same new call_id on the call and
// output sides.
func repairDuplicateActionToolCallIDs(action *AgentAction, builder, promptBuilder *MessageBuilder, turnID string, step int) []toolCallIDRepair {
	if action == nil || len(action.ToolCalls) == 0 {
		return nil
	}

	action.ToolCalls = normalizeToolCalls(action.ToolCalls)

	historyIDs := collectConversationToolCallIDs(builder, promptBuilder)
	used := make(map[string]struct{}, len(historyIDs)+len(action.ToolCalls))
	for id := range historyIDs {
		used[id] = struct{}{}
	}

	oldIDs := make([]string, len(action.ToolCalls))
	newIDs := make([]string, len(action.ToolCalls))
	toolNames := make([]string, len(action.ToolCalls))
	repairs := make([]toolCallIDRepair, 0, 1)

	for index := range action.ToolCalls {
		call := &action.ToolCalls[index]
		oldID := strings.TrimSpace(call.ID)
		oldIDs[index] = oldID
		toolNames[index] = strings.TrimSpace(call.Name)

		newID := oldID
		if newID == "" {
			newID = nextRepairedToolCallID(used, oldID, toolNames[index], turnID, step, index)
		} else if _, collides := used[newID]; collides {
			scope := "same_response"
			if _, exists := historyIDs[newID]; exists {
				scope = "history"
			}
			newID = nextRepairedToolCallID(used, oldID, toolNames[index], turnID, step, index)
			repairs = append(repairs, toolCallIDRepair{
				Index:    index,
				ToolName: toolNames[index],
				OldID:    oldID,
				NewID:    newID,
				Scope:    scope,
			})
		}
		call.ID = newID
		newIDs[index] = newID
		used[newID] = struct{}{}
	}

	if len(repairs) == 0 {
		return nil
	}

	rewriteActionToolCallMetadataIDs(action, oldIDs, newIDs, toolNames)
	return repairs
}

func nextRepairedToolCallID(used map[string]struct{}, oldID, toolName, turnID string, step, index int) string {
	for attempt := 0; attempt < 32; attempt++ {
		seed := fmt.Sprintf("turn=%s#step=%d#index=%d#old_id=%s#name=%s#attempt=%d",
			strings.TrimSpace(turnID), step, index, strings.TrimSpace(oldID), strings.TrimSpace(toolName), attempt)
		candidate := types.DeterministicToolCallID(repairedToolCallIDPrefix, index, seed, nil)
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
	for {
		candidate := repairedToolCallIDPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
}

func collectConversationToolCallIDs(builders ...*MessageBuilder) map[string]struct{} {
	ids := make(map[string]struct{})
	for _, builder := range builders {
		if builder == nil {
			continue
		}
		for index := range builder.history {
			collectMessageToolCallIDs(builder.history[index], ids)
		}
	}
	return ids
}

func collectMessageToolCallIDs(message types.Message, ids map[string]struct{}) {
	for _, call := range message.ToolCalls {
		if id := strings.TrimSpace(call.ID); id != "" {
			ids[id] = struct{}{}
		}
	}
	if id := strings.TrimSpace(message.ToolCallID); id != "" {
		ids[id] = struct{}{}
	}
	if len(message.Metadata) == 0 {
		return
	}
	collectOutputItemCallIDs(message.Metadata[responseOutputItemsMetadataKey], ids)
	if reasoningDetails := asStringInterfaceMap(message.Metadata[reasoningDetailsMetadataKey]); len(reasoningDetails) > 0 {
		if reasoningMetadata := asStringInterfaceMap(reasoningDetails["metadata"]); len(reasoningMetadata) > 0 {
			collectOutputItemCallIDs(reasoningMetadata[responseOutputItemsMetadataKey], ids)
		}
	}
}

func collectOutputItemCallIDs(raw interface{}, ids map[string]struct{}) {
	switch items := raw.(type) {
	case []map[string]interface{}:
		for _, item := range items {
			addOutputItemCallID(item, ids)
		}
	case []interface{}:
		for _, rawItem := range items {
			addOutputItemCallID(asStringInterfaceMap(rawItem), ids)
		}
	}
}

func addOutputItemCallID(item map[string]interface{}, ids map[string]struct{}) {
	if len(item) == 0 {
		return
	}
	switch strings.ToLower(strings.TrimSpace(stringValue(item["type"]))) {
	case "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output":
	default:
		return
	}
	if id := strings.TrimSpace(stringValue(item["call_id"])); id != "" {
		ids[id] = struct{}{}
	}
}

func asStringInterfaceMap(value interface{}) map[string]interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		return typed
	case types.Metadata:
		return map[string]interface{}(typed)
	default:
		return nil
	}
}

func rewriteActionToolCallMetadataIDs(action *AgentAction, oldIDs, newIDs, toolNames []string) {
	if action == nil {
		return
	}
	if action.Reasoning != nil && len(action.Reasoning.Metadata) > 0 {
		if raw, ok := action.Reasoning.Metadata[responseOutputItemsMetadataKey]; ok {
			if updated, changed := rewriteCodexOutputItemCallIDs(raw, oldIDs, newIDs, toolNames); changed {
				action.Reasoning.Metadata[responseOutputItemsMetadataKey] = updated
			}
		}
	}
	if len(action.MessageMetadata) == 0 {
		return
	}
	if raw, ok := action.MessageMetadata[responseOutputItemsMetadataKey]; ok {
		if updated, changed := rewriteCodexOutputItemCallIDs(raw, oldIDs, newIDs, toolNames); changed {
			action.MessageMetadata[responseOutputItemsMetadataKey] = updated
		}
	}
	reasoningDetails := asStringInterfaceMap(action.MessageMetadata[reasoningDetailsMetadataKey])
	if len(reasoningDetails) == 0 {
		return
	}
	reasoningMetadata := asStringInterfaceMap(reasoningDetails["metadata"])
	if len(reasoningMetadata) == 0 {
		return
	}
	if raw, ok := reasoningMetadata[responseOutputItemsMetadataKey]; ok {
		if updated, changed := rewriteCodexOutputItemCallIDs(raw, oldIDs, newIDs, toolNames); changed {
			reasoningMetadata[responseOutputItemsMetadataKey] = updated
		}
	}
}

func rewriteCodexOutputItemCallIDs(raw interface{}, oldIDs, newIDs, toolNames []string) (interface{}, bool) {
	switch items := raw.(type) {
	case []map[string]interface{}:
		updated, changed := rewriteOutputItemCallIDSlice(items, oldIDs, newIDs, toolNames)
		if !changed {
			return raw, false
		}
		return updated, true
	case []interface{}:
		converted := make([]map[string]interface{}, 0, len(items))
		for _, rawItem := range items {
			item := asStringInterfaceMap(rawItem)
			if item == nil {
				return raw, false
			}
			converted = append(converted, item)
		}
		updated, changed := rewriteOutputItemCallIDSlice(converted, oldIDs, newIDs, toolNames)
		if !changed {
			return raw, false
		}
		result := make([]interface{}, 0, len(updated))
		for _, item := range updated {
			result = append(result, item)
		}
		return result, true
	default:
		return raw, false
	}
}

func rewriteOutputItemCallIDSlice(items []map[string]interface{}, oldIDs, newIDs, toolNames []string) ([]map[string]interface{}, bool) {
	if len(items) == 0 || len(oldIDs) == 0 {
		return items, false
	}

	used := make([]bool, len(oldIDs))
	out := make([]map[string]interface{}, 0, len(items))
	changed := false
	for _, item := range items {
		if len(item) == 0 {
			out = append(out, item)
			continue
		}
		itemType := strings.ToLower(strings.TrimSpace(stringValue(item["type"])))
		if itemType != "function_call" && itemType != "custom_tool_call" {
			out = append(out, item)
			continue
		}
		itemCallID := strings.TrimSpace(stringValue(item["call_id"]))
		itemName := strings.TrimSpace(stringValue(item["name"]))
		match := matchOutputItemToolCall(itemCallID, itemName, oldIDs, toolNames, used)
		if match < 0 {
			out = append(out, item)
			continue
		}
		used[match] = true
		if newIDs[match] == oldIDs[match] {
			out = append(out, item)
			continue
		}
		cloned := cloneInterfaceMap(item)
		cloned["call_id"] = newIDs[match]
		out = append(out, cloned)
		changed = true
	}
	if !changed {
		return items, false
	}
	return out, true
}

func matchOutputItemToolCall(itemCallID, itemName string, oldIDs, toolNames []string, used []bool) int {
	if itemCallID != "" {
		for index := range oldIDs {
			if used[index] || oldIDs[index] != itemCallID {
				continue
			}
			if itemName == "" || toolNames[index] == "" || toolNames[index] == itemName {
				return index
			}
		}
		for index := range oldIDs {
			if !used[index] && oldIDs[index] == itemCallID {
				return index
			}
		}
		// The item carries an unrelated call_id; do not rewrite it as if it
		// belonged to the current tool-call batch.
		return -1
	}
	for index := range oldIDs {
		if !used[index] && itemName != "" && toolNames[index] == itemName {
			return index
		}
	}
	for index := range oldIDs {
		if !used[index] {
			return index
		}
	}
	return -1
}
