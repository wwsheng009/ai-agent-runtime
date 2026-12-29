package agent

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// interruptedToolPromptHistory closes an interrupted checkpoint only in the
// model view. A new user turn must follow the unfinished batch. A trailing
// call on its own may still be awaiting approval or a tool result.
// appendedTurn is set only for a new prompt not yet in history.
func interruptedToolPromptHistory(history []types.Message, appendedTurn string) []types.Message {
	var out []types.Message
	var calls, outputs map[string]int
	start := 0
	for i, m := range history {
		if m.Role != "assistant" || len(m.ToolCalls) == 0 || types.TurnID(m) == "" {
			continue
		}
		end := i + 1
		for end < len(history) && history[end].Role == "tool" {
			end++
		}
		if end-i-1 >= len(m.ToolCalls) {
			continue
		}
		next := appendedTurn
		if end < len(history) {
			user := history[end]
			if user.Role != "user" || IsSystemReminder(user) || types.IsProjectMemoryProjection(user) {
				continue
			}
			next = types.TurnID(user)
		}
		if next == "" || next == types.TurnID(m) {
			continue
		}
		// Only index a history with a candidate gap. Never cover up a
		// duplicate ID or create a second output for a late result.
		if calls == nil {
			calls, outputs = make(map[string]int), make(map[string]int)
			for _, row := range history {
				for _, call := range row.ToolCalls {
					calls[strings.TrimSpace(call.ID)]++
				}
				if row.Role == "tool" {
					outputs[strings.TrimSpace(row.ToolCallID)]++
				}
			}
		}
		missing := missingCheckpointCalls(m, history[i+1:end], calls, outputs)
		if len(missing) == 0 {
			continue
		}
		out = append(out, history[start:end]...)
		start = end
		for _, call := range missing {
			const notice = "No result was recorded before the next user turn. Execution status is unknown. Verify side effects before retrying."
			msg := types.NewToolMessage(call.ID, notice)
			msg.Metadata.Set(types.MetadataKeyTurnID, types.TurnID(m))
			msg.Metadata.Set("tool_name", call.Name)
			msg.Metadata.Set("auto_repaired", true)
			msg.Metadata.Set("missing", true)
			msg.Metadata.Set("ok", false)
			msg.Metadata.Set("tool_error", notice)
			out = append(out, *msg)
		}
	}
	if out == nil {
		return history
	}
	return append(out, history[start:]...)
}

func missingCheckpointCalls(m types.Message, results []types.Message, calls, outputs map[string]int) []types.ToolCall {
	present := make(map[string]bool, len(results))
	for _, row := range results {
		if types.TurnID(row) != types.TurnID(m) || outputs[row.ToolCallID] != 1 {
			return nil
		}
		present[row.ToolCallID] = true
	}
	var missing []types.ToolCall
	for _, call := range m.ToolCalls {
		if call.ID == "" || calls[call.ID] != 1 {
			return nil
		}
		if present[call.ID] {
			delete(present, call.ID)
		} else if outputs[call.ID] != 0 {
			return nil
		} else {
			missing = append(missing, call)
		}
	}
	if len(present) != 0 {
		return nil
	}
	return missing
}
