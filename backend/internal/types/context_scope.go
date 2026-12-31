package types

import "strings"

// Metadata keys for request-scoped (ephemeral) context layers.
//
// The context manager rebuilds these layers for every provider request; they
// describe the current request, not the conversation. They may travel with the
// request but must never end up in the durable transcript.
const (
	// MetadataKeyContextStage names the injected context layer ("fact_ledger",
	// "recall", "workspace", ...).
	MetadataKeyContextStage = "context_stage"
	// MetadataKeyContextSnapshot marks a layer generated for the current turn.
	MetadataKeyContextSnapshot = "context_snapshot"
	// ContextStageSessionUser identifies the workspace/environment prefix, not
	// a submitted user turn or a checkpoint.
	ContextStageSessionUser = "session_user_context"
	// MetadataKeyTransientPrompt marks a prompt that only exists for one run
	// (goal/completion audit re-prompts). Callers must not persist it as a user
	// turn.
	MetadataKeyTransientPrompt = "transient_prompt"

	// These headings are kept for reading pre-metadata sessions. New summaries
	// should rely on MetadataKeyContextStage instead of parsing their prose.
	CompactionSummaryHeading          = "Compacted context from earlier turns:"
	CompactionSummaryContinuedHeading = "Compacted context from earlier turns (continued):"
)

// Host-authored control-plane prompts ride into the transcript as ordinary user
// turns. They are scaffolding, not user assertions: a supervision digest line
// such as “child session failed” states runtime bookkeeping, and a durable
// consumer that files it as a user-claimed fact is repeating the exact mistake
// the fact ledger had to be rebuilt to avoid.
const (
	// SupervisionDigestPromptHeader opens the progress digest the host injects
	// when waking a parent turn (supervision's digest brief renderer).
	SupervisionDigestPromptHeader = "[子任务与后台作业进展]"
	// SupervisionPreflightPromptHeader opens the injected lifecycle digest on
	// the resume/preflight prompt path. It is host-authored control-plane text
	// even when the caller happens to be a wake rather than a user.
	SupervisionPreflightPromptHeader = "[Child lifecycle preflight]"
	// SupervisionPromptTag opens every host-submitted supervision turn, both the
	// fixed auto-wake prompt and the resume prompt.
	SupervisionPromptTag = "[supervision]"
)

var controlPlanePromptMarkers = []string{
	SupervisionDigestPromptHeader,
	SupervisionPreflightPromptHeader,
	SupervisionPromptTag,
}

// CutCompactionSummaryHeading recognizes both historical headings without
// lowercasing or copying the entire transcript entry.
func CutCompactionSummaryHeading(text string) (string, bool) {
	text = strings.TrimSpace(text)
	for _, heading := range [...]string{CompactionSummaryHeading, CompactionSummaryContinuedHeading} {
		if len(text) >= len(heading) && strings.EqualFold(text[:len(heading)], heading) {
			return strings.TrimSpace(text[len(heading):]), true
		}
	}
	return text, false
}

// IsLegacyCompactionSummaryText checks text without message metadata.
func IsLegacyCompactionSummaryText(text string) bool {
	_, found := CutCompactionSummaryHeading(text)
	return found
}

// IsCompactionMessage classifies prompt history, not permission to replace
// stored history. An explicit stage wins. For older sessions, only plain
// user/assistant rows can be checkpoints: tools may quote a summary verbatim.
func IsCompactionMessage(message Message) bool {
	if stage := strings.TrimSpace(message.Metadata.GetString(MetadataKeyContextStage, "")); stage != "" {
		return strings.EqualFold(stage, "compaction")
	}
	role := strings.TrimSpace(message.Role)
	if !strings.EqualFold(role, "user") && !strings.EqualFold(role, "assistant") {
		return false
	}
	if message.HasToolCalls() || message.ToolCallID != "" || message.HasContentParts() || IsRequestScopedContextMessage(message) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(message.Metadata.GetString("compact_mode", ""))) {
	case "summary", "deterministic", "native", "custom":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(message.Metadata.GetString("summary_source", ""))) {
	case "provider", "deterministic", "deterministic_fallback", "deterministic_prefix_map":
		return true
	}
	return IsLegacyCompactionSummaryText(message.Content)
}

// IsControlPlanePromptText reports whether a message body begins with a
// host-authored control-plane tag rather than something a user asserted.
func IsControlPlanePromptText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, marker := range controlPlanePromptMarkers {
		if strings.HasPrefix(trimmed, marker) {
			return true
		}
	}
	return false
}

// requestScopedContextStages lists the injected layers that are rebuilt per
// request. Values mirror contextmgr's stage names.
var requestScopedContextStages = map[string]bool{
	"active_execution":      true,
	"active_goal":           true,
	"correction":            true,
	"environment":           true,
	"fact_ledger":           true,
	"ledger":                true,
	"observation":           true,
	"profile":               true,
	"project_memory":        true,
	"project_memory_recall": true,
	"recall":                true,
	"request_prefix":        true,
	"runtime_notice":        true,
	ContextStageSessionUser: true,
	"team":                  true,
	"todo_state":            true,
	"warm_memory":           true,
	"workspace":             true,
}

// IsProjectMemoryProjection identifies host-authored layers, never a quotation
// of their text or an assistant/tool exchange.
func IsProjectMemoryProjection(msg Message) bool {
	if (msg.Role != "assistant" && msg.Role != "system") || msg.HasToolCalls() || msg.ToolCallID != "" {
		return false
	}
	switch strings.TrimSpace(msg.Metadata.GetString(MetadataKeyContextStage, "")) {
	case "project_memory", "project_memory_recall":
		return true
	}
	return false
}

// WithoutProjectMemory returns a prompt view. Never compact the derived blocks
// into unversioned prose, or edit the caller's canonical transcript in place.
func WithoutProjectMemory(messages []Message) []Message {
	var out []Message
	for i, msg := range messages {
		if IsProjectMemoryProjection(msg) {
			if out == nil {
				out = make([]Message, i, len(messages))
				copy(out, messages[:i])
			}
		} else if out != nil {
			out = append(out, msg)
		}
	}
	if out == nil {
		return messages
	}
	return out
}

// IsRequestScopedContextMessage reports whether a message exists only for the
// current provider request. The durable write path drops those messages so a
// long run cannot accumulate one extra copy of every context layer per
// checkpoint (each rebuild mints fresh message ids, so identity alignment alone
// cannot collapse them).
func IsRequestScopedContextMessage(msg Message) bool {
	if msg.Metadata == nil {
		return false
	}
	if msg.Metadata.GetBool(MetadataKeyContextSnapshot, false) {
		return true
	}
	if msg.Metadata.GetBool(MetadataKeyTransientPrompt, false) {
		return true
	}
	stage := strings.ToLower(strings.TrimSpace(msg.Metadata.GetString(MetadataKeyContextStage, "")))
	if stage == "" {
		return false
	}
	return requestScopedContextStages[stage]
}

// ConversationRole classifies a stored row before any wire-role remapping.
// Never classify by content: users can quote reminders and summary headings.
func ConversationRole(msg Message) string {
	md := msg.Metadata
	if msg.ToolCallID != "" || IsInstructionMessage(msg) || InstructionSourceOf(msg) != "" ||
		IsRequestScopedContextMessage(msg) || md.GetBool("system_reminder", false) ||
		md.GetBool("ephemeral_instruction", false) || md.GetBool("synthetic", false) ||
		md.GetBool("active_turn_compaction", false) ||
		strings.EqualFold(strings.TrimSpace(md.GetString(MetadataKeyContextStage, "")), "compaction") {
		return ""
	}
	if (md.GetString("compact_mode", "") != "" || md.GetString("summary_source", "") != "") && IsCompactionMessage(msg) {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(msg.Role)) {
	case "user":
		return "user"
	case "assistant":
		return "assistant"
	}
	return ""
}

// MarkRequestScopedContext stamps a message as request-scoped context so the
// durable write path can drop it even when the prefix-based strip cannot match
// it (for example after compaction rewrote the head of the transcript).
func MarkRequestScopedContext(msg *Message, stage string) {
	if msg == nil {
		return
	}
	if msg.Metadata == nil {
		msg.Metadata = NewMetadata()
	}
	if trimmed := strings.TrimSpace(stage); trimmed != "" {
		msg.Metadata.Set(MetadataKeyContextStage, trimmed)
	}
	msg.Metadata.Set(MetadataKeyContextSnapshot, true)
}
