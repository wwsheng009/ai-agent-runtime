package agent

import (
	"reflect"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// pendingQuestionPromptHistory excludes a legacy actor placeholder from the
// model view only. Never rewrite canonical rows, their receipts or replay IDs.
// The old sequence was [snapshot] placeholder [same snapshot] model-call result.
// Ambiguous collisions must still reach the provider's trace validator.
func pendingQuestionPromptHistory(history []types.Message) []types.Message {
	var out []types.Message
	var calls, results map[string]int
	start := 0
	for i := 0; i+2 < len(history); i++ {
		stub := history[i]
		if stub.Role != "assistant" || stub.Content != "" || len(stub.ContentParts) != 0 ||
			len(stub.ToolCalls) != 1 || stub.ToolCalls[0].Name != toolbroker.ToolAskUserQuestion ||
			len(stub.Metadata) != 2 || types.MessageID(stub) == "" || types.TurnID(stub) == "" {
			continue
		}
		id, turn := stub.ToolCalls[0].ID, types.TurnID(stub)
		next := i + 1
		if i > 0 && next+2 < len(history) && repeatedQuestionSnapshot(history[i-1], history[next], turn) {
			next++
		}
		model, result := history[next], history[next+1]
		if id == "" || model.Role != "assistant" || types.TurnID(model) != turn ||
			types.MessageID(model) == "" || types.MessageID(model) == types.MessageID(stub) ||
			!reflect.DeepEqual(stub.ToolCalls, model.ToolCalls) || types.GetReasoningBlock(model.Metadata) == nil ||
			result.Role != "tool" || result.ToolCallID != id || types.TurnID(result) != turn {
			continue
		}
		// Count only if there is a candidate. Multiple real invocations or
		// outputs under the same ID are not this legacy write race.
		if calls == nil {
			calls, results = make(map[string]int), make(map[string]int)
			for _, m := range history {
				for _, call := range m.ToolCalls {
					calls[call.ID]++
				}
				if m.Role == "tool" {
					results[m.ToolCallID]++
				}
			}
		}
		if calls[id] != 2 || results[id] != 1 {
			continue
		}
		if out == nil {
			out = make([]types.Message, 0, len(history)-1)
		}
		out = append(out, history[start:i]...)
		start = next
		i = next + 1
	}
	if out == nil {
		return history
	}
	return append(out, history[start:]...)
}

func repeatedQuestionSnapshot(a, b types.Message, turn string) bool {
	return a.Role == "assistant" && b.Role == "assistant" && a.Content == b.Content &&
		!a.HasToolCalls() && !b.HasToolCalls() && !a.HasContentParts() && !b.HasContentParts() &&
		types.TurnID(a) == turn && types.TurnID(b) == turn &&
		a.Metadata.GetBool("context_snapshot", false) && b.Metadata.GetBool("context_snapshot", false) &&
		a.Metadata.GetString("context_stage", "") == b.Metadata.GetString("context_stage", "")
}
