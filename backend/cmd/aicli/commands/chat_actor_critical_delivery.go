package commands

import (
	"context"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// deliverCriticalLifecycle nudges the parked turn named by the critical event
// instead of persisting a wake row. When no parked record matches, it returns
// false so the legacy scheduler remains the fallback.
func (h *localChatRuntimeHost) deliverCriticalLifecycle(ctx context.Context, notification supervision.Notification, req supervision.WakeRequest) (bool, error) {
	if h == nil || h.SubagentBatches == nil || notification.TargetParentSessionID == "" {
		return false, nil
	}
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches:      h.SubagentBatches,
		Resolvers:    h.obligationResolvers(),
		RootScopeID:  notification.RootScopeID,
		InjectResume: h.turnResumeInjector(),
		Runnable:     h.turnResumeRunnable(),
	}}
	result, err := service.Nudge(ctx, notification.TargetParentSessionID, req.TurnID)
	if err != nil {
		return false, err
	}
	if result.Injected && h.Supervision != nil {
		if store, ok := h.Supervision.Store.(supervision.CriticalNotificationStore); ok {
			_, _ = store.MarkNotificationNotified(ctx, notification.NotificationID, notification.EventSeq, time.Now().UTC())
		}
	}
	return result.Injected, nil
}
