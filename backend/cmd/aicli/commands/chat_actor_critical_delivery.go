package commands

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// deliverCriticalLifecycle delivers a critical notice without persisting a wake
// row: it first nudges a matching parked turn (or every parked turn when the
// event carries no turn id), then falls back to a generic attention turn when
// the parent is runnable. A busy parent returns false and the durable
// notification scan retries later.
func (h *localChatRuntimeHost) deliverCriticalLifecycle(ctx context.Context, notification supervision.Notification, req supervision.WakeRequest) (bool, error) {
	if h == nil || notification.TargetParentSessionID == "" {
		return false, nil
	}
	parentSessionID := notification.TargetParentSessionID
	rootScopeID := notification.RootScopeID
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	var nudgeErr error
	if h.SubagentBatches != nil {
		resumeHost := h.turnResumeHost(rootScopeID)
		delivered := false
		if strings.TrimSpace(req.TurnID) == "" {
			delivered, nudgeErr = supervision.NudgeParentParked(ctx, resumeHost, parentSessionID)
		} else {
			result, err := (&supervision.TurnResumeService{Host: resumeHost}).Nudge(ctx, parentSessionID, req.TurnID)
			delivered, nudgeErr = result.Injected, err
		}
		// Acceptance wins over post-acceptance bookkeeping errors. Falling
		// through here would submit a second prompt for an accepted nudge.
		if delivered {
			h.markCriticalNotificationDelivered(ctx, notification)
			return true, nil
		}
	}
	// A resolver/read failure is not an attention-delivery failure: a runnable
	// parent can still accept the generic critical prompt.
	if runnable := h.turnResumeRunnable(); runnable != nil && !runnable(ctx, rootScopeID, parentSessionID, "") {
		return false, nudgeErr
	}
	if h.supervisionWake == nil || h.supervisionWake.Deliver == nil {
		return false, nudgeErr
	}
	if err := h.supervisionWake.Deliver(ctx, parentSessionID, rootScopeID, nil, nil); err != nil {
		if _, accepted := supervision.AcceptedDelivery(err); !accepted {
			return false, errors.Join(nudgeErr, err)
		}
	}
	h.markCriticalNotificationDelivered(ctx, notification)
	return true, nil
}

func (h *localChatRuntimeHost) markCriticalNotificationDelivered(ctx context.Context, notification supervision.Notification) {
	if h == nil || h.Supervision == nil {
		return
	}
	if store, ok := h.Supervision.Store.(supervision.CriticalNotificationStore); ok {
		_, _ = store.MarkNotificationNotified(ctx, notification.NotificationID, notification.EventSeq, time.Now().UTC())
	}
}
