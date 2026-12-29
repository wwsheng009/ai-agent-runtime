package historyguard

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const DefaultActiveTurnReplayMaxBytes = 24 * 1024

const (
	defaultLatestReplayToolResultMaxBytes = 4096
	latestReplayToolResultHeadRunes       = 1400
	latestReplayToolResultTailRunes       = 1000
)

func CompactActiveTurnReplay(messages []types.Message, maxBytes int) ([]types.Message, bool) {
	return CompactActiveTurnReplayWithCounter(messages, maxBytes, 0, nil)
}

func CompactActiveTurnReplayWithCounter(messages []types.Message, maxBytes int, maxTokens int, counter func([]types.Message) int) ([]types.Message, bool) {
	if len(messages) == 0 {
		return messages, false
	}
	if maxBytes <= 0 {
		maxBytes = DefaultActiveTurnReplayMaxBytes
	}

	// anchor is the active turn's user message. A compacted/rewritten history
	// may no longer carry one (2026-09-28 incident: 128 messages with no user
	// role, every fold path returned false and the request hard-failed as
	// active_turn_not_compactable). Without an anchor the whole prefix counts
	// as foldable history, so the fold still has a target instead of giving up.
	anchor := activeUserTurnStart(messages)
	if anchor >= len(messages)-1 {
		return messages, false
	}

	regionStart := anchor
	if regionStart < 0 {
		// Anchor-less history: the foldable region is everything from the head.
		regionStart = 0
	}
	activeBytes := estimatedMessagesBytes(messages[regionStart:])
	overBytes := activeBytes > maxBytes
	activeTokens := 0
	totalTokens := 0
	overTokens := false
	overTotalTokens := false
	if counter != nil && maxTokens > 0 {
		activeTokens = counter(messages[regionStart:])
		totalTokens = counter(messages)
		overTokens = activeTokens > maxTokens
		overTotalTokens = totalTokens > maxTokens
	}
	if !overBytes && !overTokens && !overTotalTokens {
		return messages, false
	}

	preserveStart := replayBlockStart(messages, anchor)
	if preserveStart < anchor+1 || preserveStart > len(messages) {
		return messages, false
	}

	current := messages
	compactedOlderReplay := false
	if preserveStart > anchor+1 {
		compactStart := anchor + 1
		if compactStart < 0 {
			compactStart = 0
		}
		// An anchor-less history must keep its leading system prompt: folding it
		// into a replay summary would drop the instructions the model runs on.
		if compactStart == 0 && messages[0].Role == "system" {
			compactStart = 1
		}
		if anchorStart := latestCompactionSummaryStart(messages, anchor, preserveStart); anchorStart >= 0 {
			if anchorStart+1 < preserveStart {
				compactStart = anchorStart + 1
			} else {
				compactStart = preserveStart
			}
		}

		if compactStart < preserveStart {
			compacted := buildActiveTurnReplaySummary(messages[compactStart:preserveStart])
			if compacted != nil {
				if activeBytes > 0 {
					compacted.Metadata["active_turn_bytes_before"] = activeBytes
				}
				if activeTokens > 0 {
					compacted.Metadata["active_turn_tokens_before"] = activeTokens
				}
				if totalTokens > 0 {
					compacted.Metadata["prompt_tokens_before"] = totalTokens
				}
				if reason := joinCompactionReasons(overBytes, overTokens, overTotalTokens); reason != "" {
					compacted.Metadata["active_turn_compaction_reason"] = reason
				}

				next := make([]types.Message, 0, len(messages)-(preserveStart-compactStart)+1)
				next = append(next, cloneMessages(messages[:compactStart])...)
				next = append(next, *compacted)
				next = append(next, cloneMessages(messages[preserveStart:])...)
				if counter != nil && maxTokens > 0 && anchor >= 0 && anchor+1 < len(next) {
					if promptTokensAfter := counter(next); promptTokensAfter > 0 {
						next[anchor+1].Metadata["prompt_tokens_after"] = promptTokensAfter
					}
				}
				current = next
				compactedOlderReplay = true
				if !messagesExceedActiveTurnBudget(current, maxBytes, maxTokens, counter) {
					return current, true
				}
			}
		}
	}

	reduced, reducedLatestReplay := reduceLatestReplayToolResults(current, maxBytes, maxTokens, counter)
	if reducedLatestReplay {
		return reduced, true
	}
	if compactedOlderReplay {
		return current, true
	}
	return messages, false
}

func latestCompactionSummaryStart(messages []types.Message, userIndex, preserveStart int) int {
	if preserveStart <= userIndex+1 {
		return -1
	}
	for index := preserveStart - 1; index > userIndex; index-- {
		if !isActiveTurnCompactionSummary(messages[index]) {
			continue
		}
		if strings.TrimSpace(messages[index].Content) != "" {
			return index
		}
	}
	return -1
}

// SinceCompaction excludes the summary itself (which can have role "user")
// and the replay tail retained by a local checkpoint. Older snapshots may
// have only the summary marker and no tail identity.
func SinceCompaction(messages []types.Message) []types.Message {
	for i := len(messages) - 1; i >= 0; i-- {
		md := messages[i].Metadata
		if !md.GetBool("active_turn_compaction", false) &&
			!strings.EqualFold(strings.TrimSpace(md.GetString("context_stage", "")), "compaction") {
			continue
		}
		if tail := md.GetString("replacement_tail_message_id", ""); tail != "" {
			for j := i + 1; j < len(messages); j++ {
				if types.MessageID(messages[j]) == tail {
					return messages[j+1:]
				}
			}
		}
		return messages[i+1:]
	}
	return messages
}

func CountUserTurnsSinceCompaction(messages []types.Message) int {
	turns := 0
	for _, message := range SinceCompaction(messages) {
		if isUserTurn(message) {
			turns++
		}
	}
	return turns
}

// HasActiveTurnCompactionSummary reports whether the current active user turn
// already contains a compacted replay summary that should be preserved as an
// anchor instead of being folded into another summary.
func HasActiveTurnCompactionSummary(messages []types.Message) bool {
	userIndex := activeUserTurnStart(messages)
	if userIndex < 0 || userIndex >= len(messages)-1 {
		return false
	}
	return latestCompactionSummaryStart(messages, userIndex, len(messages)) >= 0
}

func messagesExceedActiveTurnBudget(messages []types.Message, maxBytes int, maxTokens int, counter func([]types.Message) int) bool {
	userIndex := activeUserTurnStart(messages)
	if userIndex < 0 || userIndex >= len(messages)-1 {
		return false
	}
	if estimatedMessagesBytes(messages[userIndex:]) > maxBytes {
		return true
	}
	if counter == nil || maxTokens <= 0 {
		return false
	}
	return counter(messages[userIndex:]) > maxTokens || counter(messages) > maxTokens
}

func reduceLatestReplayToolResults(messages []types.Message, maxBytes int, maxTokens int, counter func([]types.Message) int) ([]types.Message, bool) {
	anchor := activeUserTurnStart(messages)
	if anchor >= len(messages)-1 {
		return messages, false
	}
	preserveStart := replayBlockStart(messages, anchor)
	if preserveStart < anchor+1 || preserveStart >= len(messages) {
		return messages, false
	}

	next := cloneMessages(messages)
	reducedCount := 0
	for index := preserveStart; index < len(next); index++ {
		if next[index].Role != "tool" {
			continue
		}
		// A reduced tool result is a prompt-view snapshot.  It may be larger
		// than the current fixed reduction budget (for example when an
		// advisory was appended after the snapshot was installed), but it must
		// not be rendered again from that already reduced text.  Re-reducing an
		// old item makes the bytes at the middle of the provider prefix depend
		// on the current token budget and destroys prompt-cache reuse.
		if next[index].Metadata.GetBool("active_turn_tool_result_reduced", false) {
			continue
		}
		reduced, changed := buildReducedToolResultContent(next[index].Content, defaultLatestReplayToolResultMaxBytes)
		if !changed {
			continue
		}
		if next[index].Metadata == nil {
			next[index].Metadata = types.NewMetadata()
		}
		next[index].Metadata["active_turn_tool_result_reduced"] = true
		next[index].Metadata["tool_result_bytes_before"] = len(next[index].Content)
		next[index].Metadata["tool_result_lines_before"] = countLines(next[index].Content)
		next[index].Content = reduced
		next[index].Metadata["tool_result_bytes_after"] = len(next[index].Content)
		reducedCount++
	}
	if reducedCount == 0 {
		return messages, false
	}

	if preserveStart < len(next) {
		if next[preserveStart].Metadata == nil {
			next[preserveStart].Metadata = types.NewMetadata()
		}
		next[preserveStart].Metadata["active_turn_latest_replay_reduced"] = true
		next[preserveStart].Metadata["active_turn_latest_replay_reduced_tools"] = reducedCount
		if counter != nil && maxTokens > 0 {
			if promptTokensAfter := counter(next); promptTokensAfter > 0 {
				next[preserveStart].Metadata["prompt_tokens_after"] = promptTokensAfter
			}
		}
	}
	return next, true
}

// ReduceToolResultContentForPrompt trims an oversized tool result to its head,
// tail and artifact reference lines with a compaction notice, preserving the
// tool-call pairing. Exported for callers that fit a compaction request before
// summarizing instead of omitting whole messages (recommendations §4.1).
func ReduceToolResultContentForPrompt(content string, maxBytes int) (string, bool) {
	return buildReducedToolResultContent(content, maxBytes)
}

func buildReducedToolResultContent(content string, maxBytes int) (string, bool) {
	content = strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if content == "" || maxBytes <= 0 || len(content) <= maxBytes {
		return content, false
	}

	lineCount := countLines(content)
	head := firstRunes(content, latestReplayToolResultHeadRunes)
	tail := lastRunes(content, latestReplayToolResultTailRunes)
	refs := extractArtifactReferenceLines(content, 6)

	lines := []string{
		"Tool result content compacted for prompt budget.",
		fmt.Sprintf("Original bytes: %d", len(content)),
		fmt.Sprintf("Original lines: %d", lineCount),
		"Preserved excerpt:",
		"--- head ---",
		strings.TrimSpace(head),
	}
	if len(refs) > 0 {
		lines = append(lines, "Key reference lines:")
		for _, ref := range refs {
			lines = append(lines, "- "+ref)
		}
	}
	if strings.TrimSpace(tail) != "" && strings.TrimSpace(tail) != strings.TrimSpace(head) {
		lines = append(lines, "--- tail ---", strings.TrimSpace(tail))
	}

	reduced := strings.TrimSpace(strings.Join(lines, "\n"))
	if len(reduced) > maxBytes {
		if maxBytes <= 3 {
			reduced = truncateBytes(reduced, maxBytes)
		} else {
			reduced = truncateBytes(reduced, maxBytes-3) + "..."
		}
	}
	return reduced, true
}

func extractArtifactReferenceLines(content string, limit int) []string {
	if limit <= 0 {
		return nil
	}
	lines := strings.Split(content, "\n")
	refs := make([]string, 0, limit)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if !strings.Contains(lower, "artifact") && !strings.Contains(lower, "checkpoint") {
			continue
		}
		refs = appendLimited(refs, summarizeLine(trimmed, 220), limit)
		if len(refs) >= limit {
			return refs
		}
	}
	return refs
}

func isActiveTurnCompactionSummary(message types.Message) bool {
	if message.Metadata.GetBool("active_turn_compaction", false) {
		return true
	}
	content := strings.TrimSpace(message.Content)
	return strings.HasPrefix(content, "Compacted earlier tool replay in current turn:")
}

func buildActiveTurnReplaySummary(messages []types.Message) *types.Message {
	if len(messages) == 0 {
		return nil
	}

	assistantItems := make([]string, 0)
	toolItems := make([]string, 0)
	toolCalls := 0
	repeatedCalls := make(map[string]*summarizedToolCall)
	callOrder := 0

	for _, message := range messages {
		content := strings.TrimSpace(message.Content)
		switch message.Role {
		case "assistant":
			if len(message.ToolCalls) > 0 {
				calls := make([]string, 0, len(message.ToolCalls))
				for _, call := range message.ToolCalls {
					toolCalls++
					if label, key := summarizeToolCall(call); label != "" {
						calls = append(calls, label)
						if existing := repeatedCalls[key]; existing != nil {
							existing.Count++
						} else {
							repeatedCalls[key] = &summarizedToolCall{Label: label, Count: 1, Order: callOrder}
							callOrder++
						}
					}
				}
				if len(calls) > 0 {
					assistantItems = append(assistantItems, "assistant requested tools: "+strings.Join(calls, "; "))
				}
			} else if content != "" {
				assistantItems = append(assistantItems, summarizeLine(content, 180))
			}
		case "tool":
			if content != "" {
				toolItems = append(toolItems, summarizeLine(content, 200))
			}
		}
	}

	lines := []string{"Compacted earlier tool replay in current turn:"}
	if head, recent := splitSummaryItems(assistantItems, 4, 3); len(head) > 0 {
		lines = append(lines, "Assistant actions:")
		for _, item := range head {
			lines = append(lines, "- "+item)
		}
		if len(recent) > 0 {
			lines = append(lines, "Recent assistant actions:")
			for _, item := range recent {
				lines = append(lines, "- "+item)
			}
		}
	}
	if head, recent := splitSummaryItems(toolItems, 6, 4); len(head) > 0 {
		lines = append(lines, "Tool outcomes:")
		for _, item := range head {
			lines = append(lines, "- "+item)
		}
		if len(recent) > 0 {
			lines = append(lines, "Recent tool outcomes:")
			for _, item := range recent {
				lines = append(lines, "- "+item)
			}
		}
	}
	if repeated := mostRepeatedToolCalls(repeatedCalls, 5); len(repeated) > 0 {
		lines = append(lines, "Repeated semantic tool calls:")
		for _, call := range repeated {
			lines = append(lines, fmt.Sprintf("- %dx %s", call.Count, call.Label))
		}
	}

	message := types.NewAssistantMessage(strings.Join(lines, "\n"))
	message.Metadata["active_turn_compaction"] = true
	message.Metadata["prompt_cache_epoch_break"] = true
	message.Metadata["prompt_cache_epoch_reason"] = "active_turn_replay_compaction"
	message.Metadata["compacted_messages"] = len(messages)
	message.Metadata["compacted_tool_calls"] = toolCalls
	return message
}

type summarizedToolCall struct {
	Label string
	Count int
	Order int
}

func summarizeToolCall(call types.ToolCall) (string, string) {
	name := strings.TrimSpace(call.Name)
	if name == "" {
		return "", ""
	}
	payload := "{}"
	if len(call.Args) > 0 {
		if encoded, err := json.Marshal(call.Args); err == nil {
			payload = string(encoded)
		} else {
			payload = fmt.Sprintf("%v", call.Args)
		}
	}
	key := strings.ToLower(name) + "\x00" + payload
	return summarizeLine(name+" "+payload, 260), key
}

func mostRepeatedToolCalls(calls map[string]*summarizedToolCall, limit int) []summarizedToolCall {
	if len(calls) == 0 || limit <= 0 {
		return nil
	}
	result := make([]summarizedToolCall, 0, len(calls))
	for _, call := range calls {
		if call != nil && call.Count > 1 {
			result = append(result, *call)
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Count != result[j].Count {
			return result[i].Count > result[j].Count
		}
		return result[i].Order < result[j].Order
	})
	if len(result) > limit {
		result = result[:limit]
	}
	return result
}

// replayBlockStart is latestReplayBlockStart with an anchor that may be -1 for
// an anchor-less (compacted/rewritten) history: the scan floor is then the head
// of the message list instead of a user message index.
func replayBlockStart(messages []types.Message, anchor int) int {
	if anchor >= len(messages)-1 {
		return len(messages)
	}
	index := len(messages) - 1
	for index > anchor && isTrailingContextMessage(messages[index]) {
		index--
	}
	for index > anchor && messages[index].Role == "tool" {
		index--
	}
	if index <= anchor {
		return anchor + 1
	}
	if messages[index].Role == "assistant" && len(messages[index].ToolCalls) > 0 {
		return index
	}
	return index
}

func isTrailingContextMessage(message types.Message) bool {
	if strings.TrimSpace(message.Metadata.GetString("context_stage", "")) != "" {
		return true
	}
	content := strings.TrimSpace(message.Content)
	return strings.HasPrefix(content, "Relevant recalled artifacts:") ||
		strings.HasPrefix(content, "Recent observations:") ||
		strings.HasPrefix(content, "Workspace recall:")
}

// Preflight can see the provider view. The opening context is neither a
// submitted turn nor an anchor for compacting a tool replay.
func isUserTurn(msg types.Message) bool {
	return strings.EqualFold(strings.TrimSpace(msg.Role), "user") &&
		msg.Metadata.GetString(types.MetadataKeyContextStage, "") != types.ContextStageSessionUser
}

func activeUserTurnStart(messages []types.Message) int {
	for index := len(messages) - 1; index >= 0; index-- {
		if isUserTurn(messages[index]) {
			return index
		}
	}
	return -1
}

func estimatedMessagesBytes(messages []types.Message) int {
	total := 0
	for _, message := range messages {
		total += len(message.Content)
		total += len(message.Role) + len(message.ToolCallID) + 16
		for _, call := range message.ToolCalls {
			total += len(call.ID) + len(call.Name)
			if len(call.Args) == 0 {
				continue
			}
			if payload, err := json.Marshal(call.Args); err == nil {
				total += len(payload)
			} else {
				total += len(fmt.Sprintf("%v", call.Args))
			}
		}
	}
	return total
}

func cloneMessages(messages []types.Message) []types.Message {
	if len(messages) == 0 {
		return nil
	}
	cloned := make([]types.Message, len(messages))
	for index := range messages {
		cloned[index] = *messages[index].Clone()
	}
	return cloned
}

func appendLimited(items []string, item string, limit int) []string {
	if strings.TrimSpace(item) == "" || len(items) >= limit {
		return items
	}
	return append(items, item)
}

func splitSummaryItems(items []string, headLimit, recentLimit int) ([]string, []string) {
	if len(items) == 0 {
		return nil, nil
	}
	if headLimit <= 0 || len(items) <= headLimit {
		return append([]string(nil), items...), nil
	}
	head := append([]string(nil), items[:headLimit]...)
	if recentLimit <= 0 {
		return head, nil
	}
	recentStart := len(items) - recentLimit
	if recentStart < headLimit {
		recentStart = headLimit
	}
	if recentStart >= len(items) {
		return head, nil
	}
	return head, append([]string(nil), items[recentStart:]...)
}

func joinCompactionReasons(overBytes, overTokens, overTotalTokens bool) string {
	reasons := make([]string, 0, 3)
	if overBytes {
		reasons = append(reasons, "bytes")
	}
	if overTokens {
		reasons = append(reasons, "active_turn_tokens")
	}
	if overTotalTokens {
		reasons = append(reasons, "prompt_tokens")
	}
	return strings.Join(reasons, "+")
}

func summarizeLine(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))), " ")
	if text == "" || limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}

func countLines(text string) int {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

func firstRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func lastRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[len(runes)-limit:])
}

func truncateBytes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	var builder strings.Builder
	builder.Grow(limit)
	written := 0
	for _, r := range text {
		part := string(r)
		if written+len(part) > limit {
			break
		}
		builder.WriteString(part)
		written += len(part)
	}
	return builder.String()
}
