package historyguard

import (
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// CallRef points into a single immutable semantic history, not a wire array.
type CallRef struct {
	Message int
	Call    int
}

// PendingTailStart locates the same unsent suffix for compaction and send.
// Unlike older history, it must be unambiguous and independently pairable:
// a boundary in the middle of a tool batch is never safe.
func PendingTailStart(history []types.Message, id string) (int, error) {
	start := len(history)
	if id == "" {
		return start, nil
	}
	for i, row := range history {
		if types.MessageID(row) != id {
			continue
		}
		if start != len(history) {
			return 0, fmt.Errorf("ambiguous pending tail in conversation window")
		}
		start = i
	}
	if start == len(history) {
		return 0, fmt.Errorf("pending tail missing from conversation window")
	}
	_, err := IndexToolExchanges(history[start:])
	return start, err
}

// IndexToolExchanges validates a sendable window and associates each result
// row with its call. IDs belong to one batch, not to all past turns. Parallel
// results can arrive in any order, including calls sharing the same name.
// Never use this on in-progress streaming fragments or a partial WS delta.
func IndexToolExchanges(history []types.Message) (map[int]CallRef, error) {
	var results map[int]CallRef
	var pending map[string]CallRef
	for i := range history {
		m := &history[i]
		if m.Role == "tool" {
			ref, ok := pending[m.ToolCallID]
			if !ok || len(m.ToolCalls) != 0 {
				return nil, fmt.Errorf("tool_output_missing: message %d: unmatched or duplicate tool result", i)
			}
			results[i] = ref
			delete(pending, m.ToolCallID)
			continue
		}
		if len(pending) != 0 {
			return nil, fmt.Errorf("tool_output_missing: message %d: incomplete tool batch before next message", i)
		}
		if len(m.ToolCalls) == 0 {
			continue
		}
		if m.Role != "assistant" {
			return nil, fmt.Errorf("message %d: tool calls require an assistant message", i)
		}
		if pending == nil {
			pending = make(map[string]CallRef)
			results = make(map[int]CallRef)
		}
		for j, call := range m.ToolCalls {
			if call.ID == "" || call.ID != strings.TrimSpace(call.ID) || strings.TrimSpace(call.Name) == "" {
				return nil, fmt.Errorf("message %d: invalid tool call identity at index %d", i, j)
			}
			if _, exists := pending[call.ID]; exists {
				return nil, fmt.Errorf("message %d: duplicate tool call ID at index %d", i, j)
			}
			pending[call.ID] = CallRef{Message: i, Call: j}
		}
	}
	if len(pending) != 0 {
		return nil, fmt.Errorf("tool_output_missing: incomplete tool batch: missing %d tool results", len(pending))
	}
	return results, nil
}

// DropOrphanedToolResults mirrors the protocol sanitizers' historical
// treatment of a result whose call was already omitted from a compacted
// projection. It is intentionally narrower than IndexToolExchanges: it only
// removes results that cannot be associated with any preceding call and keeps
// incomplete calls and duplicate results for the strict validator to reject.
// The returned messages are deep clones so a compaction preflight cannot
// mutate the session's semantic history.
func DropOrphanedToolResults(history []types.Message) []types.Message {
	if len(history) == 0 {
		return nil
	}
	knownCalls := make(map[string]struct{})
	filtered := make([]types.Message, 0, len(history))
	for i := range history {
		message := history[i]
		if message.Role == "tool" {
			id := strings.TrimSpace(message.ToolCallID)
			if _, ok := knownCalls[id]; !ok {
				continue
			}
		}
		if clone := message.Clone(); clone != nil {
			message = *clone
		}
		filtered = append(filtered, message)
		if message.Role == "assistant" {
			for _, call := range message.ToolCalls {
				if id := strings.TrimSpace(call.ID); id != "" {
					knownCalls[id] = struct{}{}
				}
			}
		}
	}
	return filtered
}
