package runtimeapi

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// deliverCriticalLifecycle delivers a critical notice without persisting a wake
// row: it first nudges a matching parked turn, then falls back to a generic
// attention turn when the parent is runnable. A busy parent returns false and
// the durable notification scan retries later.
func (h *Handler) deliverCriticalLifecycle(ctx context.Context, notification supervision.Notification, req supervision.WakeRequest) (bool, error) {
	if h == nil || notification.TargetParentSessionID == "" {
		return false, nil
	}
	parentSessionID := notification.TargetParentSessionID
	rootScopeID := notification.RootScopeID
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	if batches := h.getSubagentBatchStore(); batches != nil {
		resumeHost := supervision.TurnResumeHost{
			Batches:       batches,
			Resolvers:     h.obligationResolvers(),
			RootScopeID:   rootScopeID,
			PartialReport: h.deliverPartialReport,
			InjectResume:  h.turnResumeInjector(),
			Runnable:      h.turnResumeRunnable(),
		}
		if strings.TrimSpace(req.TurnID) == "" {
			delivered, err := supervision.NudgeParentParked(ctx, resumeHost, parentSessionID)
			if err != nil {
				return false, err
			}
			if delivered {
				h.markCriticalNotificationDelivered(ctx, notification)
				return true, nil
			}
		} else {
			service := supervision.TurnResumeService{Host: resumeHost}
			result, err := service.Nudge(ctx, parentSessionID, req.TurnID)
			if err != nil {
				return false, err
			}
			if result.Injected {
				h.markCriticalNotificationDelivered(ctx, notification)
				return true, nil
			}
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

func (h *Handler) markCriticalNotificationDelivered(ctx context.Context, notification supervision.Notification) {
	if h == nil {
		return
	}
	if store, ok := h.getSupervisionStore().(supervision.CriticalNotificationStore); ok {
		_, _ = store.MarkNotificationNotified(ctx, notification.NotificationID, notification.EventSeq, time.Now().UTC())
	}
}
