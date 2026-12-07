package commands

import (
	"context"
	"strings"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func (h *localChatRuntimeHost) maybeScheduleWaitFeedback(ctx context.Context, parentSessionID string) {
	if h == nil || h.SubagentBatches == nil || h.Supervision == nil || h.Supervision.Wakes == nil {
		return
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// User first: a queued interactive input (or its drain) means the next
	// episode belongs to the user, not to the fallback.
	if session := h.BaseSession; session != nil {
		if pending := lenQueuedInteractiveInput(session); pending > 0 || session.queuedInputDrainActive() {
			return
		}
	}
	// Active run / active wait window: the run is busy, so the model is either
	// working or inside an explicit wait — both are progress channels of their
	// own and the fallback must not race them.
	if h.RuntimeStore != nil {
		// 只读 Status：标量投影足够。
		state, err := h.loadRuntimeStatus(ctx, parentSessionID)
		if err != nil || state == nil {
			return
		}
		switch state.Status {
		case runtimechat.SessionRunning, runtimechat.SessionWaitingApproval, runtimechat.SessionRewinding:
			return
		}
	}
	// Lifecycle/approval edges already in flight take priority; a feedback
	// episode on top of them would be a duplicate (they carry the ledger).
	pending, err := h.Supervision.Store.ListWakePending(ctx, supervision.WakeFilter{
		TargetParentSessionID: parentSessionID,
		UnclaimedOnly:         true,
		Limit:                 1,
	})
	if err != nil || len(pending) > 0 {
		return
	}
	rootScopeID := h.baseRuntimeSessionID()
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	// Progress is owned by the edge-triggered partial report and its 5-minute
	// sweep; the turn-end fallback no longer schedules a wake row.
	_ = rootScopeID
}
