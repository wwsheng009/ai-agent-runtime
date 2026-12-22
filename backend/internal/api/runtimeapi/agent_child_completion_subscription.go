package runtimeapi

import (
	"strings"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// The entry identity fences callbacks already copied by Bus.Publish when a
// subscription is replaced. A child container survives individual terminal runs.
type apiChildCompletionSubscription struct {
	unsubscribe func()
	bus         *runtimeevents.Bus
	handler     func(runtimeevents.Event)
}

func (h *Handler) replaceAgentChildCompletionSubscription(bus *runtimeevents.Bus, childID string, handler func(runtimeevents.Event)) {
	h.childCompletionReplayMu.Lock()
	if h.supervisionRuntimeClosed.Load() {
		h.childCompletionReplayMu.Unlock()
		return
	}
	if h.childCompletionSubscriptions == nil {
		h.childCompletionSubscriptions = make(map[string]*apiChildCompletionSubscription)
	}
	previous := h.childCompletionSubscriptions[childID]
	if previous != nil && previous.bus == bus {
		// Keep the bus subscriber stable: replacing it would lose an event
		// whose Publish already copied the old subscriber but not the new one.
		previous.handler = handler
		h.childCompletionReplayMu.Unlock()
		return
	}
	entry := &apiChildCompletionSubscription{bus: bus, handler: handler}
	entry.unsubscribe = bus.SubscribeCancelable("", func(event runtimeevents.Event) {
		if !strings.EqualFold(strings.TrimSpace(event.SessionID), childID) {
			return
		}
		h.childCompletionReplayMu.Lock()
		if h.supervisionRuntimeClosed.Load() || h.childCompletionSubscriptions[childID] != entry {
			h.childCompletionReplayMu.Unlock()
			return
		}
		h.childCompletionHandlers.Add(1)
		currentHandler := entry.handler
		h.childCompletionReplayMu.Unlock()
		defer h.childCompletionHandlers.Done()
		currentHandler(event)
	})
	h.childCompletionSubscriptions[childID] = entry
	if previous != nil {
		previous.unsubscribe()
	}
	h.childCompletionReplayMu.Unlock()
}

func (h *Handler) hasAgentChildCompletionSubscription(childID string) bool {
	h.childCompletionReplayMu.Lock()
	defer h.childCompletionReplayMu.Unlock()
	return h.childCompletionSubscriptions[childID] != nil
}

// Admission and WaitGroup.Add share the subscription lock with teardown, so
// copied bus callbacks cannot enter after shutdown starts waiting for handlers.
func (h *Handler) stopAgentChildCompletionSubscriptions() {
	h.childCompletionReplayMu.Lock()
	for childID, entry := range h.childCompletionSubscriptions {
		entry.unsubscribe()
		delete(h.childCompletionSubscriptions, childID)
	}
	h.childCompletionReplayMu.Unlock()
	h.childCompletionHandlers.Wait()
}
