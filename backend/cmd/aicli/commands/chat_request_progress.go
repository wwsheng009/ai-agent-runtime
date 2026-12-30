package commands

import (
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
)

func chatRequestProgress(session *ChatSession) historyguard.RequestProgress {
	progress, _ := chatRuntimeSessionRead(session, (*runtimechat.Session).RequestProgress)
	return progress
}

type chatPendingRequest struct {
	sessionID string
	requestID string
	base      historyguard.RequestCount
	source    historyguard.RequestSource
}

func chatDisplayProgressInputs(session *ChatSession, provider, model string) (historyguard.RequestCount, bool) {
	var hasPrefix bool
	count, _ := chatRuntimeSessionRead(session, func(s *runtimechat.Session) historyguard.RequestCount {
		// Use only frozen data. A repaint must never load AGENTS.md or
		// probe the environment, especially during a session restore.
		hasPrefix = sessionmeta.String(s.Metadata.Context, sessionmeta.EnvironmentContextBlock) != "" ||
			sessionmeta.String(s.Metadata.Context, sessionmeta.WorkspaceInstructions) != ""
		item := s.RequestProgress().Get(provider, model)
		// A restored snapshot may already include the response or a newer
		// checkpoint. Only project +1 on the exact base we started from.
		pending := session.pendingRequest
		if pending.sessionID == s.ID && pending.requestID != "" && pending.base == item {
			return item.Next(pending.source)
		}
		return item
	})
	return count, hasPrefix
}

func saveChatRequestProgress(session *ChatSession, progress historyguard.RequestProgress) {
	withChatRuntimeSessionWrite(session, func(s *runtimechat.Session) {
		current := s.RequestProgress()
		if s.ID == progress.SessionID && (progress.WindowID > current.WindowID ||
			(progress.WindowID == current.WindowID && progress.Revision >= current.Revision)) {
			s.SetContext(historyguard.RequestProgressKey, progress)
		}
	})
}

// The actor and the TUI hold separate session snapshots. Mirror absolute
// counters, not deltas, so replayed and out-of-order events cannot double count.
func applyChatRequestProgress(session *ChatSession, event events.Event) {
	payload := event.Payload
	requestID := payloadStringValue(payload["llm_request_id"])
	generation := firstPositivePayloadInt(payload, "window_id")
	revision := firstPositivePayloadInt(payload, "window_revision")
	_, hasWindow := payload["window_id"]
	_, versioned := payload["window_revision"]
	// Legacy generations belonged to one model, not the whole session. A
	// partial event cannot advance the window or erase another model's count.
	if hasWindow != versioned {
		return
	}
	if _, ok := payload["compact_request_generation"]; ok && firstPositivePayloadInt(payload, "compact_request_generation") != generation {
		return
	}
	changed := false
	withChatRuntimeSessionWrite(session, func(s *runtimechat.Session) {
		if s.ID != event.SessionID {
			return
		}
		progress := s.RequestProgress()
		if generation < progress.WindowID || (generation == progress.WindowID && revision < progress.Revision) {
			return
		}
		item := progress.Get(payloadStringValue(payload["provider"]), payloadStringValue(payload["model"]))
		if item.Provider == "" || item.Model == "" {
			return
		}
		pending := session.pendingRequest
		var count int
		started := false
		switch event.Type {
		case runtimechat.EventLLMRequestStarted, "llm.request.started":
			// Only the successes preceding this provisional call are durable.
			count = firstPositivePayloadInt(payload, "compact_request_number") - 1
			if requestID == "" || count < 0 {
				return
			}
			started = true
			if pending.sessionID == s.ID && pending.requestID != requestID &&
				pending.base.Provider == item.Provider && pending.base.Model == item.Model &&
				(generation < pending.base.Generation ||
					(generation == pending.base.Generation && count < pending.base.Count)) {
				return
			}
		case runtimechat.EventLLMRequestFinished, "llm.request.finished":
			if requestID != "" && pending.sessionID == s.ID && pending.requestID == requestID {
				session.pendingRequest = chatPendingRequest{}
				changed = true
			}
			count = firstPositivePayloadInt(payload, "compact_request_count")
			if count == 0 || !payloadBoolValue(payload, "success") {
				return
			}
		case "context.window.updated":
			if !versioned {
				return
			}
			count = firstPositivePayloadInt(payload, "compact_request_count")
		case "context.mid_turn_compact.completed", "context.pre_turn_compact.completed", runtimechat.EventSessionCompactCompleted:
			// A checkpoint opens an empty window. An old event with no
			// generation cannot safely reset a possibly newer snapshot.
			if generation == 0 {
				return
			}
		default:
			return
		}
		if generation < item.Generation || (generation == item.Generation && count < item.Count) {
			return
		}
		// During a long actor run Messages is the last CLI sync, not the
		// committed window. Apply absolute, versioned role counts together.
		_, usersKnown := payload["window_users"]
		_, assistantsKnown := payload["window_assistants"]
		if versioned && usersKnown && assistantsKnown {
			users := firstPositivePayloadInt(payload, "window_users")
			assistants := firstPositivePayloadInt(payload, "window_assistants")
			session.promptMessagesMu.Lock()
			old := session.actorWindow
			// User inputs can shrink when a transient reminder expires. At
			// the same revision and assistant count the next send supersedes
			// the last checkpoint, not the other way around.
			if generation > progress.WindowID || old == nil || assistants > old.Assistants ||
				(assistants == old.Assistants && users != old.Users && (started || revision > progress.Revision)) {
				session.actorWindow = &historyguard.ConversationWindow{Users: users, Assistants: assistants}
				changed = true
			}
			session.promptMessagesMu.Unlock()
		} else if generation > progress.WindowID {
			session.promptMessagesMu.Lock()
			session.actorWindow = nil
			session.promptMessagesMu.Unlock()
		}
		// Started events carry the committed breakdown *before* the pending
		// call. Finished events include the successful call in both totals.
		next := historyguard.RequestCount{
			Provider: item.Provider, Model: item.Model, Count: count, Generation: generation,
			UserRequests:      firstPositivePayloadInt(payload, "compact_user_requests"),
			AssistantRequests: firstPositivePayloadInt(payload, "compact_assistant_requests"),
		}
		if generation != item.Generation || count != item.Count || revision > progress.Revision ||
			(!item.HasBreakdown() && next.HasBreakdown()) {
			if generation > progress.WindowID {
				progress = historyguard.RequestProgress{SessionID: s.ID, WindowID: generation,
					RetainedTurns: firstPositivePayloadInt(payload, "retained_turns")}
				session.pendingRequest = chatPendingRequest{}
			}
			item = next
			if count > 0 {
				progress = progress.With(item)
			}
			// Only the owner assigns revisions. Legacy totals are usable in
			// the initial unversioned window but cannot supersede a newer one.
			progress.Revision = revision
			if versioned {
				progress.RetainedTurns = firstPositivePayloadInt(payload, "retained_turns")
			}
			s.SetContext(historyguard.RequestProgressKey, progress)
			changed = true
		}
		if started {
			session.pendingRequest = chatPendingRequest{
				sessionID: s.ID,
				requestID: requestID,
				base:      item,
				source:    historyguard.RequestSource(payloadStringValue(payload["compact_request_source"])),
			}
			changed = true
		}
	})
	if changed && session != nil && session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
}
