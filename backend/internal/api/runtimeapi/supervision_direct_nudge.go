package runtimeapi

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// requestSupervisionNudge delivers pending settlement/progress work for one
// parent without a durable wake row. Drain entry points are kept as thin
// wake-free adapters because event callbacks still fire at the same edges.
func (h *Handler) requestSupervisionNudge(ctx context.Context, rootScopeID, parentSessionID string) {
	if h == nil {
		return
	}
	batches := h.getSubagentBatchStore()
	if batches == nil {
		return
	}
	_, _ = supervision.NudgeParentParked(ctx, supervision.TurnResumeHost{
		Batches:       batches,
		Resolvers:     h.obligationResolvers(),
		RootScopeID:   rootScopeID,
		PartialReport: h.deliverPartialReport,
		InjectResume:  h.turnResumeInjector(),
		Runnable:      h.turnResumeRunnable(),
	}, parentSessionID)
}

func (h *Handler) requestSupervisedWakeDrain(rootScopeID, parentSessionID string) {
	h.requestSupervisionNudge(context.Background(), rootScopeID, parentSessionID)
}

func (h *Handler) requestSupervisedWakeDrainAndWait(ctx context.Context, rootScopeID, parentSessionID string) error {
	h.requestSupervisionNudge(ctx, rootScopeID, parentSessionID)
	return nil
}

func (h *Handler) requestSupervisedWakeDrainAndWaitForTeam(ctx context.Context, rootScopeID, parentSessionID, _ string) error {
	h.requestSupervisionNudge(ctx, rootScopeID, parentSessionID)
	return nil
}

func (h *Handler) requestSupervisionTurnEndWakeDrain(rootScopeID, parentSessionID string) {
	h.requestSupervisionNudge(context.Background(), rootScopeID, parentSessionID)
}

func (h *Handler) requestPendingSupervisionWakeDrains(context.Context) int { return 0 }

func (h *Handler) startSupervisionWakeDispatcher() bool { return false }

func (h *Handler) CloseSupervisionWakeDispatcher() {}
