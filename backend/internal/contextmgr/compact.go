package contextmgr

import (
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/memory"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func compactMessages(messages []types.Message) *types.Message {
	return compactMessagesWithContinuation(messages, false)
}

func compactMessagesWithContinuation(messages []types.Message, continued bool) *types.Message {
	if len(messages) == 0 {
		return nil
	}

	text := BuildRuleSummary(messages, RuleSummaryOptions{window: true, continued: continued})
	if text == "" {
		return nil
	}
	message := types.NewAssistantMessage(text)
	message.Metadata["context_stage"] = "compaction"
	message.Metadata["summary_source"] = "deterministic"
	message.Metadata["summary_version"] = SummaryVersion
	message.Metadata["source_messages"] = len(messages)
	return message
}

func compactMessageText(messages []types.Message, continued bool) string {
	message := compactMessagesWithContinuation(messages, continued)
	if message == nil {
		return ""
	}
	return message.Content
}

func compactionHeading(continued bool) string {
	if continued {
		return "Compacted context from earlier turns (continued):"
	}
	return "Compacted context from earlier turns:"
}

func deriveMemoryEntries(sessionID, taskID, reason string, messages []types.Message, extraSourceRefs []string) []artifact.MemoryEntry {
	if len(messages) == 0 {
		return nil
	}

	entries := make([]artifact.MemoryEntry, 0, len(messages))
	for _, message := range messages {
		content := strings.TrimSpace(message.Content)
		if content == "" {
			continue
		}

		lower := strings.ToLower(content)
		sourceRefs := mergeSourceRefs(extractArtifactRefs(message.Metadata), extraSourceRefs)
		entry := artifact.MemoryEntry{
			SessionID:  sessionID,
			TaskID:     taskID,
			Kind:       "fact",
			Priority:   60,
			Content:    map[string]interface{}{"summary": summarizeLine(content, 300), "reason": reason, "role": message.Role},
			SourceRefs: sourceRefs,
			CreatedAt:  messageTimeOrNow(message.Metadata),
		}

		switch {
		case looksLikeDecision(lower):
			entry.Kind = "decision"
			entry.Priority = 90
		case looksLikePlan(lower):
			entry.Kind = "plan"
			entry.Priority = 80
		case looksLikeOpenQuestion(lower):
			entry.Kind = "open_question"
			entry.Priority = 70
		case looksLikeFailure(lower):
			entry.Kind = "failure"
			entry.Priority = 85
		}

		entry.SourceHash = hashMessageEntry(entry.Kind, entry.Content, entry.SourceRefs)
		entries = append(entries, entry)
	}

	return dedupeEntries(entries)
}

func buildObservationMessage(observations []types.Observation, limit int) *types.Message {
	if limit <= 0 {
		limit = 6
	}

	source := observations
	if len(source) == 0 {
		return nil
	}
	if len(source) > limit {
		source = source[len(source)-limit:]
	}

	lines := []string{"Recent observations:"}
	for _, observation := range source {
		status := "ok"
		detail := ""
		if !observation.Success {
			status = "failed"
			detail = observation.Error
		} else if observation.Output != nil {
			detail = stableObservationDetail(observation.Output)
		}

		line := fmt.Sprintf("- [%s] %s", status, observation.Tool)
		if strings.TrimSpace(detail) != "" {
			line += ": " + summarizeLine(detail, 180)
		}
		lines = append(lines, line)
	}

	message := types.NewAssistantMessage(strings.Join(lines, "\n"))
	message.Metadata["context_stage"] = "warm_memory"
	message.Metadata["observation_count"] = len(source)
	return message
}

func selectObservationsForMode(mem *memory.Memory, observations []types.Observation, mode string) []types.Observation {
	source := observations
	if len(source) == 0 && mem != nil {
		source = mem.Recent(12)
	}
	if len(source) == 0 {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ObservationModeFailures:
		failures := make([]types.Observation, 0, len(source))
		for _, observation := range source {
			if !observation.Success || strings.TrimSpace(observation.Error) != "" {
				failures = append(failures, observation)
			}
		}
		if len(failures) > 0 {
			return failures
		}
		return nil
	default:
		return source
	}
}

func appendWithinBudgetLatest(items []string, item string, maxItems, maxRunes int) []string {
	item = strings.TrimSpace(item)
	if item == "" || maxItems <= 0 || maxRunes <= 0 {
		return items
	}
	items = append(items, item)
	usedRunes := 0
	start := len(items)
	for index := len(items) - 1; index >= 0 && len(items)-index <= maxItems; index-- {
		itemRunes := len([]rune(items[index]))
		if usedRunes+itemRunes > maxRunes {
			break
		}
		usedRunes += itemRunes
		start = index
	}
	if start == len(items) {
		return []string{summarizeLine(item, maxRunes)}
	}
	return append([]string(nil), items[start:]...)
}

func IsDurablePromptStage(stage string) bool {
	// 注意：**不得**把 "knowledge" 加进本集合。knowledge 块按知识版本逐轮重生成；
	// 当作 durable 跨压缩携带会让旧正文在版本漂移后留在 prompt 里，成为
	// stale 注入向量（Phase 6 硬门槛 stale_item_injected=0）。摘要只保留
	// knowledgeCompactionTrace 生成的计数/版本痕迹。
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "active_goal", "todo_state", "team", "fact_ledger", "observation":
		return true
	default:
		return false
	}
}

// transcriptHasCompactionBoundary reports whether any part of this transcript
// has already been replaced by a compaction checkpoint.
//
// It gates the fact ledger: until a compaction destroys the prose, every tool
// outcome the ledger could describe is still readable verbatim in the tool
// results, so the ledger adds a lossy duplicate rather than information. After
// the boundary the summary owns the narrative and the ledger only carries the
// declarative residue the summary was free to drop.
func transcriptHasCompactionBoundary(messages []types.Message) bool {
	for index := range messages {
		stage := strings.ToLower(strings.TrimSpace(messages[index].Metadata.GetString(metaContextStage, "")))
		if stage == "compaction" || stage == "ledger" {
			return true
		}
	}
	return false
}

// knowledgeCompactionTrace 生成 knowledge 阶段消息的压缩痕迹：只含计数/模式/
// 版本，**绝不含注入正文**（正文按版本逐轮重生成）。
func knowledgeCompactionTrace(metadata types.Metadata) string {
	if metadata == nil {
		return ""
	}
	count := metadata.GetInt("knowledge_count", 0)
	mode := metadata.GetString("knowledge_mode", "")
	version := metadata.GetString("knowledge_version", "")
	if count <= 0 && mode == "" && version == "" {
		return ""
	}
	parts := make([]string, 0, 3)
	if count > 0 {
		parts = append(parts, fmt.Sprintf("%d items", count))
	}
	if mode != "" {
		parts = append(parts, "mode="+mode)
	}
	if version != "" {
		parts = append(parts, "version="+version)
	}
	return "knowledge injection (" + strings.Join(parts, ", ") + ") — re-derived each turn, body not carried"
}

func durablePromptStageLabel(stage string) string {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "active_goal":
		return "active goal"
	case "todo_state":
		return "todos"
	case "team":
		return "team"
	case "fact_ledger":
		return "fact ledger"
	case "observation":
		return "observations"
	default:
		return strings.TrimSpace(stage)
	}
}

func extractConstraintHints(text string) []string {
	out := make([]string, 0, 4)
	for _, line := range splitPromptLines(text) {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "must ") ||
			strings.Contains(lower, "must not") ||
			strings.Contains(lower, "do not") ||
			strings.Contains(lower, "don't") ||
			strings.Contains(lower, "never ") ||
			strings.Contains(lower, "only ") ||
			strings.Contains(lower, "constraint") ||
			strings.Contains(lower, "preference") ||
			strings.Contains(lower, "require") ||
			strings.Contains(lower, "必须") ||
			strings.Contains(lower, "不得") ||
			strings.Contains(lower, "不允许") ||
			strings.Contains(lower, "避免") ||
			strings.Contains(lower, "仅限") ||
			strings.Contains(lower, "优先") ||
			strings.Contains(lower, "不要") ||
			strings.Contains(lower, "禁止") ||
			strings.Contains(lower, "只能") {
			out = append(out, summarizeLine(line, 220))
		}
	}
	return out
}

func extractRemainingHints(text string) []string {
	out := make([]string, 0, 4)
	for _, line := range splitPromptLines(text) {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "- [x]") || strings.HasPrefix(lower, "* [x]") ||
			strings.HasPrefix(lower, "已完成") || strings.HasPrefix(lower, "已取消") ||
			strings.HasSuffix(lower, "todos:") || strings.HasPrefix(lower, "no remaining") {
			continue
		}
		if strings.HasPrefix(lower, "todo:") ||
			strings.Contains(lower, "next step") ||
			strings.Contains(lower, "remaining") ||
			strings.Contains(lower, "still need") ||
			strings.Contains(lower, "follow up") ||
			strings.Contains(lower, "待办") ||
			strings.Contains(lower, "下一步") ||
			strings.Contains(lower, "剩余") ||
			strings.HasPrefix(lower, "- [ ]") ||
			strings.HasPrefix(lower, "* [ ]") {
			out = append(out, summarizeLine(line, 220))
		}
	}
	return out
}

func extractToolCallReferences(call types.ToolCall) []string {
	if len(call.Args) == 0 {
		return nil
	}
	keys := []string{
		"path", "file_path", "filepath", "file", "cwd", "workdir",
		"command", "cmd", "url", "query", "pattern", "target",
		"session_id", "team_id", "goal_id", "id", "job_id", "task_id",
		"turn_id", "artifact_id", "checkpoint_id", "paths", "file_paths",
	}
	out := make([]string, 0, len(keys))
	name := strings.TrimSpace(call.Name)
	for _, key := range keys {
		value, ok := call.Args[key]
		if !ok || value == nil {
			continue
		}
		text := strings.TrimSpace(fmt.Sprintf("%v", value))
		if text == "" {
			continue
		}
		item := key + "=" + summarizeLine(text, 180)
		if name != "" {
			item = name + ": " + item
		}
		out = append(out, item)
	}
	return out
}

func extractReferenceHints(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	candidates := make([]string, 0, 8)
	for _, token := range strings.Fields(text) {
		token = strings.Trim(token, "`,\"'()[]{}<>。，；;")
		if token == "" {
			continue
		}
		if looksLikeReferenceToken(token) {
			candidates = append(candidates, summarizeLine(token, 180))
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, 8)
	for _, item := range candidates {
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func looksLikeReferenceToken(token string) bool {
	if strings.Contains(token, "://") {
		return true
	}
	if strings.ContainsAny(token, `/\`) && len(token) >= 3 {
		return true
	}
	for _, prefix := range []string{"evt_", "goal_", "session-", "team-", "session_", "team_", "job_", "turn_", "task_", "art_", "checkpoint_"} {
		if strings.HasPrefix(token, prefix) {
			return true
		}
	}
	if _, ext, ok := strings.Cut(token, "."); ok {
		switch strings.ToLower(ext) {
		case "go", "md", "py", "rs", "js", "ts", "tsx", "json", "yaml", "yml", "sql", "toml", "sh", "txt", "mod", "sum":
			return true
		}
	}
	return false
}

func splitPromptLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	raw := strings.Split(text, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			return []string{trimmed}
		}
	}
	return out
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

func stableObservationDetail(value interface{}) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	}

	payload, err := json.Marshal(value)
	if err == nil && len(payload) > 0 {
		return string(payload)
	}
	return fmt.Sprintf("%v", value)
}

func looksLikeDecision(s string) bool {
	return strings.Contains(s, "decision:") ||
		strings.Contains(s, "conclusion:") ||
		strings.Contains(s, "most likely") ||
		strings.Contains(s, "we should")
}

func looksLikePlan(s string) bool {
	return strings.Contains(s, "plan:") ||
		strings.Contains(s, "next steps") ||
		strings.Contains(s, "step 1") ||
		strings.Contains(s, "i will")
}

func looksLikeOpenQuestion(s string) bool {
	return strings.Contains(s, "unknown") ||
		strings.Contains(s, "unclear") ||
		strings.Contains(s, "need to verify") ||
		strings.Contains(s, "not sure")
}

func looksLikeFailure(s string) bool {
	// Failure vocabulary is not a failure. Real sessions produced "failure"
	// entries out of sentences that report a clean run — "848 passed / 0 failed"
	// — and those then got injected back as an authoritative pitfall.
	if reportsACleanResult(s) {
		return false
	}
	return strings.Contains(s, "failed") ||
		strings.Contains(s, "error") ||
		strings.Contains(s, "denied") ||
		strings.Contains(s, "panic")
}

// reportsACleanResult recognises the "success stated with failure vocabulary"
// shape. Input is already lower-cased by the caller.
func reportsACleanResult(s string) bool {
	for _, marker := range []string{
		"0 failed", "0 failures", "0 errors", "0 test failures",
		"all tests pass", "all tests passed", "no failures", "zero failures",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func extractArtifactRefs(metadata types.Metadata) []string {
	if metadata == nil {
		return nil
	}
	refs := make([]string, 0)
	for _, key := range []string{"artifact_refs", "source_refs"} {
		value, ok := metadata[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case []string:
			refs = append(refs, typed...)
		case []interface{}:
			for _, ref := range typed {
				if text, ok := ref.(string); ok && text != "" {
					refs = append(refs, text)
				}
			}
		}
	}
	return mergeSourceRefs(refs)
}

func hashHistory(messages []types.Message) string {
	parts := make([]string, 0, len(messages)*2)
	for _, message := range messages {
		parts = append(parts, message.Role)
		parts = append(parts, strings.TrimSpace(message.Content))
	}
	sum := sha1.Sum([]byte(strings.Join(parts, "\n")))
	return fmt.Sprintf("%x", sum[:])
}

func hashMessageEntry(kind string, content map[string]interface{}, refs []string) string {
	keys := make([]string, 0, len(content))
	for key := range content {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	parts := []string{kind}
	for _, key := range keys {
		parts = append(parts, key+"="+fmt.Sprintf("%v", content[key]))
	}
	if len(refs) > 0 {
		parts = append(parts, strings.Join(refs, ","))
	}

	sum := sha1.Sum([]byte(strings.Join(parts, "\n")))
	return fmt.Sprintf("%x", sum[:])
}

func dedupeEntries(entries []artifact.MemoryEntry) []artifact.MemoryEntry {
	seen := make(map[string]bool, len(entries))
	out := make([]artifact.MemoryEntry, 0, len(entries))
	for _, entry := range entries {
		if seen[entry.SourceHash] {
			continue
		}
		seen[entry.SourceHash] = true
		out = append(out, entry)
	}
	return out
}

func mergeSourceRefs(groups ...[]string) []string {
	seen := make(map[string]struct{})
	merged := make([]string, 0)
	for _, group := range groups {
		for _, ref := range group {
			ref = strings.TrimSpace(ref)
			if ref == "" {
				continue
			}
			if _, ok := seen[ref]; ok {
				continue
			}
			seen[ref] = struct{}{}
			merged = append(merged, ref)
		}
	}
	return merged
}

func messageTimeOrNow(metadata types.Metadata) time.Time {
	return time.Now().UTC()
}
