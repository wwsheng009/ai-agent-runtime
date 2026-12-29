package commands

import (
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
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
}

func chatDisplayRequestCount(session *ChatSession, provider, model string) (int, bool) {
	count, _ := chatRuntimeSessionRead(session, func(s *runtimechat.Session) struct {
		count   int
		pending bool
	} {
		item := s.RequestProgress().Get(provider, model)
		// A restored snapshot may already include the response or a newer
		// checkpoint. Only project +1 on the exact base we started from.
		pending := session.pendingRequest
		if pending.sessionID == s.ID && pending.requestID != "" && pending.base == item {
			return struct {
				count   int
				pending bool
			}{count: item.Count + 1, pending: true}
		}
		return struct {
			count   int
			pending bool
		}{count: item.Count}
	})
	return count.count, count.pending
}

func saveChatRequestProgress(session *ChatSession, progress historyguard.RequestProgress) {
	withChatRuntimeSessionWrite(session, func(s *runtimechat.Session) {
		if s.ID == progress.SessionID {
			s.SetContext(historyguard.RequestProgressKey, progress)
		}
	})
}

// The actor and the TUI hold separate session snapshots. Mirror absolute
// counters, not deltas, so replayed and out-of-order events cannot double count.
func applyChatRequestProgress(session *ChatSession, sessionID string, payload map[string]any) {
	requestID := payloadStringValue(payload["llm_request_id"])
	number := firstPositivePayloadInt(payload, "compact_request_number")
	count := firstPositivePayloadInt(payload, "compact_request_count")
	generation := firstPositivePayloadInt(payload, "compact_request_generation")
	changed := false
	withChatRuntimeSessionWrite(session, func(s *runtimechat.Session) {
		if s.ID != sessionID {
			return
		}
		progress := s.RequestProgress()
		item := progress.Get(payloadStringValue(payload["provider"]), payloadStringValue(payload["model"]))
		if item.Provider == "" || item.Model == "" {
			return
		}
		if number > 0 {
			if requestID == "" {
				return
			}
			// The actor may have compacted or a previous finish may have
			// been missed. Only the preceding successes are durable.
			count = number - 1
			pending := session.pendingRequest
			if pending.requestID != "" && pending.requestID != requestID &&
				(generation < pending.base.Generation ||
					(generation == pending.base.Generation && count < pending.base.Count)) {
				return
			}
			if generation < item.Generation || (generation == item.Generation && count < item.Count) {
				return
			}
			if generation != item.Generation || count != item.Count {
				item.Count, item.Generation = count, generation
				s.SetContext(historyguard.RequestProgressKey, progress.With(item))
				changed = true
			}
			session.pendingRequest = chatPendingRequest{
				sessionID: s.ID,
				requestID: requestID,
				base:      item,
			}
			changed = true
			return
		} else {
			if session.pendingRequest.requestID == requestID {
				session.pendingRequest = chatPendingRequest{}
				changed = true
			}
			if count == 0 || !payloadBoolValue(payload, "success") {
				return
			}
		}
		if generation < item.Generation || (generation == item.Generation && count <= item.Count) {
			return
		}
		if generation != item.Generation || count != item.Count {
			item.Count, item.Generation = count, generation
			s.SetContext(historyguard.RequestProgressKey, progress.With(item))
			changed = true
		}
	})
	if changed && session != nil && session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
}
