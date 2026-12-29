package commands

import (
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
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

func chatDisplayRequestCount(session *ChatSession, provider, model string) historyguard.RequestCount {
	count, _ := chatRuntimeSessionRead(session, func(s *runtimechat.Session) historyguard.RequestCount {
		item := s.RequestProgress().Get(provider, model)
		// A restored snapshot may already include the response or a newer
		// checkpoint. Only project +1 on the exact base we started from.
		pending := session.pendingRequest
		if pending.sessionID == s.ID && pending.requestID != "" && pending.base == item {
			return item.Next(pending.source)
		}
		return item
	})
	return count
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
		pending := session.pendingRequest
		if number > 0 {
			if requestID == "" {
				return
			}
			// The actor may have compacted or a previous finish may have
			// been missed. Only the preceding successes are durable.
			count = number - 1
			if pending.sessionID == s.ID && pending.requestID != requestID &&
				pending.base.Provider == item.Provider && pending.base.Model == item.Model &&
				(generation < pending.base.Generation ||
					(generation == pending.base.Generation && count < pending.base.Count)) {
				return
			}
		} else {
			if requestID != "" && pending.sessionID == s.ID && pending.requestID == requestID {
				session.pendingRequest = chatPendingRequest{}
				changed = true
			}
			if count == 0 || !payloadBoolValue(payload, "success") {
				return
			}
		}
		if generation < item.Generation || (generation == item.Generation && count < item.Count) {
			return
		}
		// Started events carry the committed breakdown *before* the pending
		// call. Finished events include the successful call in both totals.
		next := historyguard.RequestCount{
			Provider: item.Provider, Model: item.Model, Count: count, Generation: generation,
			UserRequests:      firstPositivePayloadInt(payload, "compact_user_requests"),
			AssistantRequests: firstPositivePayloadInt(payload, "compact_assistant_requests"),
		}
		if generation != item.Generation || count != item.Count || (!item.HasBreakdown() && next.HasBreakdown()) {
			item = next
			s.SetContext(historyguard.RequestProgressKey, progress.With(item))
			changed = true
		}
		if number > 0 {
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

// Legacy messages have neither timestamps nor a reliable provider/model.
// Bound the analytics lookup to the number of assistant replies since the
// last checkpoint, excluding any retained pre-checkpoint replay tail.
func legacyRequestWindow(messages []types.Message) int {
	count := 0
	for _, msg := range historyguard.SinceCompaction(messages) {
		if msg.Role == "assistant" && !msg.Metadata.GetBool("context_snapshot", false) {
			count++
		}
	}
	return count
}

// Called on restore and after the local analytics service becomes available,
// never from status rendering. The next normal session save persists the seed.
func restoreLegacyRequestProgress(session *ChatSession) {
	if session == nil || session.LocalRuntimeHost == nil {
		return
	}
	progress := chatRequestProgress(session)
	if progress.SessionID == "" || len(progress.Models) != 0 {
		return
	}
	session.promptMessagesMu.RLock()
	limit := legacyRequestWindow(session.Messages)
	session.promptMessagesMu.RUnlock()
	if limit == 0 {
		return
	}
	service := ensureLocalUsageService(session.LocalRuntimeHost)
	if service == nil {
		return
	}
	counts, err := service.Query().RecentModelRequestCounts(progress.SessionID, limit)
	if err != nil || len(counts) == 0 {
		return
	}
	for _, entry := range counts {
		progress = progress.With(historyguard.RequestCount{
			Provider: entry.Provider, Model: entry.Model, Count: entry.Count,
		})
	}
	withChatRuntimeSessionWrite(session, func(s *runtimechat.Session) {
		if s.ID == progress.SessionID && len(s.RequestProgress().Models) == 0 {
			s.SetContext(historyguard.RequestProgressKey, progress)
		}
	})
}
