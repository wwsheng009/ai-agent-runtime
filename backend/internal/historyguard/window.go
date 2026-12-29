package historyguard

import "github.com/wwsheng009/ai-agent-runtime/internal/types"

// ConversationWindow is a derived index. It owns neither message bodies nor
// wire data. Rebuild on replacement, append only under the history owner lock.
type ConversationWindow struct {
	Users, Assistants int
	Rows              int
	seen              map[string]struct{}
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
	if role == "" {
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
	if role == "user" {
		w.Users++
	} else {
		w.Assistants++
	}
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

// LimitReached uses committed values only. The TUI may independently project
// a pending call through SelectProgress; that call never gates another send.
func (p RequestProgress) LimitReached(history []types.Message, item RequestCount, mode string, limit int) bool {
	if limit <= 0 || item.Generation != p.WindowID {
		return false
	}
	var window ConversationWindow
	if !CountsRequests(mode) {
		window = IndexWindow(history)
	}
	progress := SelectProgress(window, item, mode, limit)
	return progress.Total >= limit && (progress.Unit == "req" || progress.Total > p.RetainedTurns)
}
