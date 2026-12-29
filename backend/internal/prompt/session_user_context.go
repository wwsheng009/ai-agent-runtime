package prompt

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// SessionUserContext is model input, not a submitted turn. Keep it separate
// from the operator's system policy and from the durable conversation.
type SessionUserContext struct {
	Workspace   string
	Environment string
}

func RenderWorkspaceInstructions(layers *Layers) string {
	if !layers.HasAny() {
		return ""
	}
	var sections []string
	for _, fragment := range layers.Fragments {
		body := strings.TrimSpace(fragment.Body)
		if body == "" {
			continue
		}
		if title := strings.TrimSpace(fragment.Title); title != "" {
			body = title + ":\n" + body
		}
		sections = append(sections, body)
	}
	if len(sections) == 0 {
		return ""
	}
	return "# AGENTS.md instructions\n\n<INSTRUCTIONS>\n" + strings.Join(sections, "\n\n") + "\n</INSTRUCTIONS>"
}

func (c SessionUserContext) Message() *types.Message {
	var texts []string
	for _, text := range []string{c.Workspace, c.Environment} {
		if text = strings.TrimSpace(text); text != "" {
			texts = append(texts, text)
		}
	}
	if len(texts) == 0 {
		return nil
	}
	msg := types.NewUserMessage(strings.Join(texts, "\n\n"))
	types.MarkRequestScopedContext(msg, types.ContextStageSessionUser)
	msg.Metadata.Set("prompt_layer", LayerUser)
	for _, text := range texts {
		msg.ContentParts = append(msg.ContentParts, types.ContentPart{Type: types.ContentPartText, Text: text})
	}
	return msg
}

func IsSessionUserContext(msg types.Message) bool {
	return msg.Role == "user" && msg.Metadata.GetString(types.MetadataKeyContextStage, "") == types.ContextStageSessionUser &&
		msg.Metadata.GetBool(types.MetadataKeyContextSnapshot, false)
}

// HistoryBudget reserves the prefix once for builders that price history
// fragments separately. Zero means unlimited, not an exhausted budget.
func (c SessionUserContext) HistoryBudget(limit int, count func([]types.Message) int) int {
	if limit <= 0 || count == nil {
		return limit
	}
	if msg := c.Message(); msg != nil {
		return max(1, limit-count([]types.Message{*msg}))
	}
	return limit
}

func instructionEnd(messages []types.Message) int {
	for i, msg := range messages {
		switch strings.ToLower(strings.TrimSpace(msg.Role)) {
		case RoleSystem, RoleDeveloper:
		default:
			return i
		}
	}
	return len(messages)
}

// Inject returns a request view. A caller may append the actual prompt later.
// Never identify context by its text: a real prompt may quote an entire
// AGENTS.md or environment block.
func (c SessionUserContext) Inject(messages []types.Message) []types.Message {
	if c == (SessionUserContext{}) {
		return messages
	}
	// A routed skill can inherit a richer, already frozen prefix. Keep the
	// first snapshot even if another projection moved it or copied it twice.
	messages, msg := splitSessionUserContext(messages)
	if msg == nil {
		msg = c.Message()
	}
	if msg == nil {
		return messages
	}
	at := instructionEnd(messages)
	out := make([]types.Message, 0, len(messages)+1)
	out = append(out, messages[:at]...)
	out = append(out, *msg)
	return append(out, messages[at:]...)
}

// WithoutSessionUserContext is used when returning from the model view to
// history (cache comparisons, compaction and subsequent tool-loop steps).
func WithoutSessionUserContext(messages []types.Message) []types.Message {
	history, _ := splitSessionUserContext(messages)
	return history
}

func splitSessionUserContext(messages []types.Message) ([]types.Message, *types.Message) {
	var out []types.Message
	var first *types.Message
	for i := range messages {
		if IsSessionUserContext(messages[i]) {
			if out == nil {
				first = &messages[i]
				out = make([]types.Message, i, len(messages)-1)
				copy(out, messages[:i])
			}
		} else if out != nil {
			out = append(out, messages[i])
		}
	}
	if out == nil {
		return messages, nil
	}
	return out, first
}
