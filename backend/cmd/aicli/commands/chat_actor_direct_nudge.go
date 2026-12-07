package commands

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// requestSupervisionNudge delivers pending settlement/progress work for one
// parent through the wake-free resume path.
func (h *localChatRuntimeHost) requestSupervisionNudge(ctx context.Context, rootScopeID, parentSessionID string) {
	if h == nil || h.SubagentBatches == nil {
		return
	}
	_, _ = supervisionNudgeParent(ctx, h, rootScopeID, parentSessionID)
}

func supervisionNudgeParent(ctx context.Context, h *localChatRuntimeHost, rootScopeID, parentSessionID string) (bool, error) {
	return supervision.NudgeParentParked(ctx, supervision.TurnResumeHost{
		Batches:       h.SubagentBatches,
		Resolvers:     h.obligationResolvers(),
		RootScopeID:   rootScopeID,
		PartialReport: h.deliverPartialReport,
		InjectResume:  h.turnResumeInjector(),
		Runnable:      h.turnResumeRunnable(),
	}, parentSessionID)
}

func (h *localChatRuntimeHost) requestSupervisedWakeDrain(rootScopeID, parentSessionID string) {
	h.requestSupervisionNudge(context.Background(), rootScopeID, parentSessionID)
}

func (h *localChatRuntimeHost) requestSupervisedWakeDrainAndWait(ctx context.Context, rootScopeID, parentSessionID string) error {
	h.requestSupervisionNudge(ctx, rootScopeID, parentSessionID)
	return nil
}

func (h *localChatRuntimeHost) requestSupervisedWakeDrainAndWaitForTeam(ctx context.Context, rootScopeID, parentSessionID, _ string) error {
	h.requestSupervisionNudge(ctx, rootScopeID, parentSessionID)
	return nil
}

func (h *localChatRuntimeHost) requestSupervisionTurnEndWakeDrain(rootScopeID, parentSessionID string) {
	h.requestSupervisionNudge(context.Background(), rootScopeID, parentSessionID)
}

func (h *localChatRuntimeHost) stopLocalSupervisionWakeDispatcher() {}

func (h *localChatRuntimeHost) startLocalSupervisionWakeDispatcher() bool { return false }

func (h *localChatRuntimeHost) requestTurnEndWakeDrain(rootScopeID, parentSessionID string) {
	h.requestSupervisionNudge(context.Background(), rootScopeID, parentSessionID)
}

func (h *localChatRuntimeHost) startLocalSupervisionWakeFallback() {}
