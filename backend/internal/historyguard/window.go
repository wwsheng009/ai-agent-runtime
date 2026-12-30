package historyguard

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// ConversationWindow is a derived index. It owns neither message bodies nor
// wire data. Rebuild on replacement, append only under the history owner lock.
type ConversationWindow struct {
	Users, Assistants int
	Rows              int
	seen              map[string]struct{}
	injectedUsers     int
	hasSessionUser    bool
}

// AddEventSnapshot mirrors counts, never the transcript or the wire view.
// Zero is significant: a checkpoint can replace the entire conversation.
func (w ConversationWindow) AddEventSnapshot(payload map[string]any) {
	payload["window_users"] = w.Users
	payload["window_assistants"] = w.Assistants
}

func IndexWindow(history []types.Message) ConversationWindow {
	var w ConversationWindow
	for _, msg := range history {
		w.Append(msg)
	}
	return w
}

func (w *ConversationWindow) Append(msg types.Message) {
	w.Rows++
	role := types.ConversationRole(msg)
	// Count user-role inputs as sent, without reclassifying host messages
	// as human submissions for request receipts, replay or memory.
	user := msg.ToolCallID == "" && strings.EqualFold(strings.TrimSpace(msg.Role), "user")
	if !user && role == "" {
		return
	}
	prefix := user && msg.Metadata.GetString(types.MetadataKeyContextStage, "") == types.ContextStageSessionUser
	if prefix && w.hasSessionUser {
		return
	}
	if id := types.MessageID(msg); id != "" {
		if _, ok := w.seen[id]; ok {
			return
		}
		if w.seen == nil {
			w.seen = make(map[string]struct{})
		}
		w.seen[id] = struct{}{}
	}
	if user {
		w.Users++
		if role == "" {
			w.injectedUsers++
		}
		if prefix {
			w.hasSessionUser = true
		}
	} else {
		w.Assistants++
	}
}

// WithSessionUserContext restores the one frozen prefix omitted from stored
// history. It is never a standalone turn in a newly opened, empty session.
func (w ConversationWindow) WithSessionUserContext() ConversationWindow {
	if !w.hasSessionUser && w.Users+w.Assistants > 0 {
		w.Users++
		w.injectedUsers++
		w.hasSessionUser = true
	}
	return w
}

// Keep the durable checkpoint watermark independent of request-only layers.
// Reinjecting the prefix must not retrigger compaction of the same dialogue.
func (w ConversationWindow) dialogueTurns() int {
	return w.Users - w.injectedUsers + w.Assistants
}

type Progress struct {
	WindowID                  int
	Unit                      string
	Left, Right, Total, Limit int
	SplitKnown                bool
}

func SelectProgress(w ConversationWindow, item RequestCount, mode string, limit int) Progress {
	if CountsRequests(mode) {
		return Progress{WindowID: item.Generation, Unit: "req", Limit: limit,
			Left: item.UserRequests, Right: item.AssistantRequests, Total: item.Count, SplitKnown: item.HasBreakdown()}
	}
	return Progress{WindowID: item.Generation, Unit: "turn", Limit: limit,
		Left: w.Users, Right: w.Assistants, Total: w.Users + w.Assistants, SplitKnown: true}
}

// LimitReached takes the outgoing message view for turn mode and committed
// request counts for request mode. A pending request never gates another send.
func (p RequestProgress) LimitReached(history []types.Message, item RequestCount, mode string, limit int) bool {
	if limit <= 0 || item.Generation != p.WindowID {
		return false
	}
	var window ConversationWindow
	if !CountsRequests(mode) {
		window = IndexWindow(history)
	}
	progress := SelectProgress(window, item, mode, limit)
	return progress.Total >= limit && (progress.Unit == "req" || window.dialogueTurns() > p.RetainedTurns)
}
