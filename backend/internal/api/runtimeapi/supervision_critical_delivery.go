package runtimeapi

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// deliverCriticalLifecycle nudges the parked turn named by the critical event
// instead of persisting a wake row. When no parked record matches, it returns
// false so the legacy scheduler remains the fallback.
func (h *Handler) deliverCriticalLifecycle(ctx context.Context, notification supervision.Notification, req supervision.WakeRequest) (bool, error) {
	if h == nil {
		return false, nil
	}
	batches := h.getSubagentBatchStore()
	if batches == nil || notification.TargetParentSessionID == "" {
		return false, nil
	}
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches:      batches,
		Resolvers:    h.obligationResolvers(),
		RootScopeID:  notification.RootScopeID,
		InjectResume: h.turnResumeInjector(),
		Runnable:     h.turnResumeRunnable(),
	}}
	result, err := service.Nudge(ctx, notification.TargetParentSessionID, req.TurnID)
	if err != nil {
		return false, err
	}
	return result.Injected, nil
}
