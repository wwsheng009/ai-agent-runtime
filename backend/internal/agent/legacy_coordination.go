package agent

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// legacyCoordinationToolNames are the retired parent-facing supervision tools.
// Their calls and results are control-plane history from the pre-mailbox
// contract: replaying them makes a model re-acknowledge old notifications even
// when the current tool surface no longer exposes those tools.
var legacyCoordinationToolNames = map[string]bool{
	"subagent_status":         true,
	"subagent_ack_lifecycle":  true,
	"subagent_control":        true,
	"supervision_snapshot":    true,
	"supervision_descendants": true,
	"read_agent_result":       true,
}

// sanitizeLegacyCoordinationHistory builds the model-only prompt view. The
// durable transcript is intentionally left untouched: this is a migration
// boundary for old sessions, not a rewrite of their audit history.
//
// It removes retired supervision tool call/result pairs and legacy preflight
// text, then inserts one explicit migration reminder. New mailbox messages
// (subagent_wait results) are preserved.
func sanitizeLegacyCoordinationHistory(history []types.Message) []types.Message {
	if len(history) == 0 {
		return history
	}
	dropCallIDs := make(map[string]bool)
	callNames := make(map[string]string)
	dropped := false

	out := make([]types.Message, 0, len(history))
	for _, message := range history {
		message = sanitizeLegacyCoordinationMessage(message)
		if len(message.ToolCalls) > 0 {
			calls := append([]types.ToolCall(nil), message.ToolCalls...)
			kept := calls[:0]
			for _, call := range calls {
				name := strings.ToLower(strings.TrimSpace(call.Name))
				if legacyCoordinationToolNames[name] {
					if id := strings.TrimSpace(call.ID); id != "" {
						dropCallIDs[id] = true
					}
					dropped = true
					continue
				}
				callNames[strings.TrimSpace(call.ID)] = name
				kept = append(kept, call)
			}
			message.ToolCalls = kept
		}
		if message.Role == "tool" {
			callID := strings.TrimSpace(message.ToolCallID)
			if dropCallIDs[callID] || legacyCoordinationToolResult(message.Content, callNames[callID]) {
				dropped = true
				continue
			}
		}
		if message.Role == "assistant" && strings.TrimSpace(message.Content) == "" && len(message.ToolCalls) == 0 {
			dropped = true
			continue
		}
		if (message.Role == "user" || message.Role == "system" || message.Role == "assistant") &&
			strings.TrimSpace(message.Content) == "" && len(message.ToolCalls) == 0 && len(message.ContentParts) == 0 {
			dropped = true
			continue
		}
		out = append(out, message)
	}
	if !dropped {
		return out
	}
	reminder := NewSystemReminderMessage(SystemReminder{
		Kind: ReminderKindRuntimeAdvisory,
		Body: "Earlier child-coordination records from a retired protocol were removed from this prompt. " +
			"Use only the current parent mailbox returned by subagent_wait for child progress, attention and terminal reports. " +
			"Continue from the user's latest instruction; do not reconstruct or act on removed ledger entries.",
		Durable: false,
		Extra: types.Metadata{
			"legacy_coordination_migration": true,
		},
	})
	if reminder == nil {
		return out
	}
	insert := 0
	for insert < len(out) && strings.EqualFold(strings.TrimSpace(out[insert].Role), "system") {
		insert++
	}
	out = append(out, types.Message{})
	copy(out[insert+1:], out[insert:])
	out[insert] = *reminder
	return out
}

func sanitizeLegacyCoordinationMessage(message types.Message) types.Message {
	if len(message.ContentParts) > 0 || strings.TrimSpace(message.Content) == "" {
		return message
	}
	if message.Role != "system" && message.Role != "user" && message.Role != "assistant" {
		return message
	}
	lower := strings.ToLower(strings.TrimSpace(message.Content))
	switch message.Role {
	case "user":
		// A normal user prompt may legitimately discuss notification ids,
		// obligations, or historical notifications. Only a recognized
		// compaction/preflight snapshot is migrated.
		if !legacyCoordinationSnapshotText(lower) {
			return message
		}
	case "system":
		if !legacyCoordinationStrongText(lower) {
			return message
		}
	case "assistant":
		if !legacyCoordinationStrongText(lower) &&
			!strings.Contains(lower, "tool=subagent_status") &&
			!strings.Contains(lower, "tool=subagent_ack_lifecycle") &&
			!strings.Contains(lower, "tool=supervision_snapshot") {
			return message
		}
	}
	message.Content = sanitizeLegacyCoordinationText(message.Content, true)
	return message
}

func sanitizeLegacyCoordinationText(text string, broad bool) string {
	if strings.TrimSpace(text) == "" || !legacyCoordinationText(text, broad) {
		return text
	}
	paragraphs := strings.Split(text, "\n\n")
	kept := make([]string, 0, len(paragraphs))
	removed := false
	for _, paragraph := range paragraphs {
		if legacyCoordinationText(paragraph, broad) {
			removed = true
			continue
		}
		kept = append(kept, paragraph)
	}
	if !removed {
		return text
	}
	if len(kept) == 0 {
		return ""
	}
	kept = append(kept, "[legacy supervision ledger omitted]")
	return strings.Join(kept, "\n\n")
}

func legacyCoordinationSnapshotText(lower string) bool {
	lower = strings.ToLower(strings.TrimSpace(lower))
	return strings.HasPrefix(lower, "compacted context") ||
		strings.HasPrefix(lower, "[child lifecycle preflight]") ||
		strings.HasPrefix(lower, "[后台任务") ||
		strings.Contains(lower, "[child lifecycle preflight]") && strings.Contains(lower, "notification_id")
}

func legacyCoordinationStrongText(lower string) bool {
	for _, marker := range []string{
		"[child lifecycle preflight]",
		"critical_unresolved",
		"notification_id",
		"subagent_ack_lifecycle",
		"subagent_status",
		"supervision_snapshot",
		"supervision_descendants",
		"wait_budget",
		"terminal_delta",
		"obligation_id",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func legacyCoordinationText(text string, broad bool) bool {
	lower := strings.ToLower(text)
	markers := []string{
		"[child lifecycle preflight]",
		"critical_unresolved",
		"notification_id",
		"subagent_ack_lifecycle",
		"subagent_status",
		"supervision_snapshot",
		"supervision_descendants",
		"read_agent_result",
		"parent.turn.parked",
		"wait_budget",
		"terminal_delta",
		"obligation_id",
	}
	if broad {
		markers = append(markers,
			"historical notification",
			"历史通知",
			"历史生命周期通知",
			"历史后台作业通知",
		)
	}
	for _, marker := range markers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func legacyCoordinationToolResult(content, callName string) bool {
	lower := strings.ToLower(strings.TrimSpace(content))
	if lower == "" {
		return false
	}
	if legacyCoordinationToolNames[callName] {
		return true
	}
	if callName == "subagent_wait" && (strings.Contains(lower, `"obligations"`) ||
		strings.Contains(lower, `"terminal_delta"`) ||
		strings.Contains(lower, `"wait_budget"`)) {
		return true
	}
	return strings.Contains(lower, "tool=subagent_status") ||
		strings.Contains(lower, "tool=subagent_ack_lifecycle") ||
		strings.Contains(lower, "tool=supervision_snapshot") ||
		strings.Contains(lower, `"critical_unresolved"`) && strings.Contains(lower, `"notification_id"`)
}
