package commands

import (
	"context"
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
	if h.SubagentBatches != nil {
		resumeHost := supervision.TurnResumeHost{
			Batches:       h.SubagentBatches,
			Resolvers:     h.obligationResolvers(),
			RootScopeID:   rootScopeID,
			PartialReport: h.deliverPartialReport,
			InjectResume:  h.turnResumeInjector(),
			Runnable:      h.turnResumeRunnable(),
		}
		delivered := false
		if strings.TrimSpace(req.TurnID) == "" {
			nudged, err := supervision.NudgeParentParked(ctx, resumeHost, parentSessionID)
			if err != nil {
				return false, err
			}
			delivered = nudged
		} else {
			result, err := (&supervision.TurnResumeService{Host: resumeHost}).Nudge(ctx, parentSessionID, req.TurnID)
			if err != nil {
				return false, err
			}
			delivered = result.Injected
		}
		if delivered {
			h.markCriticalNotificationDelivered(ctx, notification)
			return true, nil
		}
	}
	if runnable := h.turnResumeRunnable(); runnable != nil && !runnable(ctx, rootScopeID, parentSessionID, "") {
		return false, nil
	}
	if h.supervisionWake == nil || h.supervisionWake.Deliver == nil {
		return false, nil
	}
	if err := h.supervisionWake.Deliver(ctx, parentSessionID, rootScopeID, nil, nil); err != nil {
		return false, err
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
