package commands

import (
	"encoding/json"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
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
	sent      historyguard.SentWindow
}

func chatDisplayProgressInputs(session *ChatSession, provider, model string) historyguard.RequestCount {
	count, _ := chatRuntimeSessionRead(session, func(s *runtimechat.Session) historyguard.RequestCount {
		item := s.RequestProgress().Get(provider, model)
		// A restored snapshot may already include the response or a newer
		// checkpoint. Only project +1 on the exact base we started from.
		pending := session.pendingRequest
		if pending.sessionID == s.ID && pending.requestID != "" && pending.base == item {
			item = item.Next(pending.source)
			item.Sent = pending.sent
		}
		return item
	})
	return count
}

func saveChatRequestProgress(session *ChatSession, progress historyguard.RequestProgress) {
	withChatRuntimeSessionWrite(session, func(s *runtimechat.Session) {
		current := s.RequestProgress()
		if s.ID == progress.SessionID && (progress.WindowID > current.WindowID ||
			(progress.WindowID == current.WindowID && progress.Revision >= current.Revision)) {
			merged := progress.Merge(current)
			merged.Revision = progress.Revision
			s.SetContext(historyguard.RequestProgressKey, merged)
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
		// Both sides of the split may shrink on the next send. Never take
		// maxima or combine a new input with the last transcript's replies.
		_, usersKnown := payload["window_users"]
		_, assistantsKnown := payload["window_assistants"]
		var sent historyguard.SentWindow
		if versioned && usersKnown && assistantsKnown {
			sent = historyguard.SentWindow{
				ModelOutputs: firstPositivePayloadInt(payload, "window_model_outputs"),
				Users:        firstPositivePayloadInt(payload, "window_users"),
				Assistants:   firstPositivePayloadInt(payload, "window_assistants"),
				Known:        true,
			}
			switch value := payload["codex_input"].(type) {
			case historyguard.CodexInput:
				sent.Codex = value
			case map[string]any:
				if raw, err := json.Marshal(value); err == nil {
					var stats historyguard.CodexInput
					if json.Unmarshal(raw, &stats) == nil {
						sent.Codex = stats
					}
				}
			}
		} else if !started && requestID != "" && pending.sessionID == s.ID && pending.requestID == requestID {
			sent = pending.sent
		}
		// Started events carry the committed breakdown *before* the pending
		// call. Finished events include the successful call in both totals.
		next := historyguard.RequestCount{
			Provider: item.Provider, Model: item.Model, Count: count, Generation: generation,
			UserRequests:      firstPositivePayloadInt(payload, "compact_user_requests"),
			AssistantRequests: firstPositivePayloadInt(payload, "compact_assistant_requests"),
		}
		if !started && count > 0 {
			next.Sent = sent
		}
		if generation > progress.WindowID {
			progress = historyguard.RequestProgress{SessionID: s.ID, WindowID: generation}
			session.pendingRequest = chatPendingRequest{}
		}
		if count > 0 {
			progress = progress.With(next)
		}
		updated := progress.Get(next.Provider, next.Model)
		if updated != item || revision > progress.Revision {
			item = updated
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
				sent:      sent,
			}
			changed = true
		}
	})
	if changed && session != nil && session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
}
