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

// SentWindow is the role split of one logical model input, not a running
// total, a count of human submissions or the transcript after the reply.
// Known distinguishes a real zero from a legacy receipt without a snapshot.
type SentWindow struct {
	Users        int        `json:"users"`
	Assistants   int        `json:"assistants"`
	Known        bool       `json:"known"`
	ModelOutputs int        `json:"model_outputs,omitempty"`
	Codex        CodexInput `json:"codex_input,omitzero"`
}

type CodexInput struct {
	Items          int  `json:"items"`
	Users          int  `json:"users"`
	AssistantText  int  `json:"assistant_text"`
	Commentary     int  `json:"commentary"`
	PartialAnswers int  `json:"partial_answers"`
	FinalAnswers   int  `json:"final_answers"`
	FunctionCalls  int  `json:"function_calls"`
	CustomCalls    int  `json:"custom_calls"`
	ToolResults    int  `json:"tool_results"`
	Reasoning      int  `json:"reasoning"`
	WebSocketBytes int  `json:"websocket_bytes,omitempty"`
	WebSocketItems int  `json:"websocket_items"`
	Incremental    bool `json:"incremental"`
}

func (w *SentWindow) count(msg types.Message) {
	if msg.ToolCallID != "" {
		return
	}
	switch strings.ToLower(strings.TrimSpace(msg.Role)) {
	case "user":
		w.Users++
	case "assistant":
		if types.ConversationRole(msg) == "assistant" {
			w.ModelOutputs++
		}
		// Native Responses checkpoints are opaque items, not replies.
		if msg.Metadata.GetString("compact_mode", "") != "native" || !types.IsCompactionMessage(msg) {
			w.Assistants++
		}
	}
}

func (w SentWindow) AddEventSnapshot(payload map[string]any) {
	if w.Known {
		payload["window_users"] = w.Users
		payload["window_assistants"] = w.Assistants
		payload["window_model_outputs"] = w.ModelOutputs
		if w.Codex.Items > 0 {
			payload["codex_input"] = w.Codex
		}
	}
}

type Progress struct {
	WindowID                  int
	Unit                      string
	Left, Right, Total, Limit int
	SplitKnown                bool
}

// SelectProgress displays one request receipt. Neither a transcript nor a
// prepared checkpoint is proof that any of its messages reached the model.
func SelectProgress(item RequestCount, mode string, limit int) Progress {
	p := Progress{WindowID: item.Generation, Unit: "turn", Limit: limit, SplitKnown: item.Sent.Known}
	if p.SplitKnown {
		p.Left, p.Right = item.Sent.Users, item.Sent.Assistants
		p.Total = p.Left + p.Right
	}
	if CountsRequests(mode) {
		p.Unit, p.Total = "req", item.Count
	}
	return p
}

// LimitReached takes the outgoing message view for turn mode and committed
// request counts for request mode. A pending request never gates another send.
func (p RequestProgress) LimitReached(history []types.Message, item RequestCount, mode string, limit int) bool {
	if limit <= 0 || item.Generation != p.WindowID {
		return false
	}
	if CountsRequests(mode) {
		return item.Count >= limit
	}
	// Gate the proposed request, not the last send displayed in the UI.
	window := IndexWindow(history)
	return window.Users+window.Assistants >= limit && window.dialogueTurns() > p.RetainedTurns
}
