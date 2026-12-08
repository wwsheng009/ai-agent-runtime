package supervision

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// AutoWakePrompt is the fixed parent turn prompt used for auto-scheduled
// supervision wakes (doc 6.5 rule 5: the wake prompt references only the
// lifecycle digest; the digest itself is injected by the preflight step on
// the parent turn start path).
const AutoWakePrompt = types.SupervisionPromptTag +
	" 存在待处理的子 Agent / Team 关键生命周期事件，请检查生命周期摘要（lifecycle digest）并继续。"

// AutoWakePromptFor renders the wake prompt for one delivery. When a resume
// context was assembled from the obligation ledger (plan C2-1) the prompt
// carries the rollup digest so the resumed turn needs no history replay (H4);
// otherwise it stays byte-identical to AutoWakePrompt (legacy path).
func AutoWakePromptFor(rc *ResumeContext) string {
	if rc == nil || strings.TrimSpace(rc.Text) == "" {
		return AutoWakePrompt
	}
	return ResumePrompt(rc)
}

// ResumeDispatcher wires the durable wake scheduler into a host-provided parent
// turn delivery path. It is the concrete P2 closure for doc 6.5: there is no
// resident polling goroutine; the consumer is invoked at runnable state
// transition points (child completion projection, parent turn end) and, when
// the parent is runnable and the auto-turn budget allows it, delivers the
// aggregated lifecycle digest as one parent turn.
// ResumeDispatcher is the host delivery shim kept after the durable wake
// subsystem was deleted. It only decides *when* to nudge a parked parent;
// settlement, lease and completion state live in TurnResumeService.
type ResumeDispatcher struct {
	// Runnable decides whether the parent may start another turn right now.
	Runnable ParentRunnable
	// Deliver submits an aggregated lifecycle digest as one parent turn.
	Deliver func(ctx context.Context, parentSessionID, rootScopeID string, digest *Digest, wakeIDs []string) error
	// NudgeParent delivers pending settlement/progress work for one parent
	// without a durable wake row.
	NudgeParent func(ctx context.Context, parentSessionID, rootScopeID string) (bool, error)
	// DeliverResume optionally receives the same-turn resume context next to
	// the digest. Hosts that can inject into the parked turn use it to resume
	// with the same turn_id; when nil, delivery falls back to Deliver.
	DeliverResume func(ctx context.Context, parentSessionID, rootScopeID string, digest *Digest, wakeIDs []string, resume *ResumeContext) error
	// ResumeBuilder optionally overrides how the resume context is assembled.
	ResumeBuilder func(ctx context.Context, req ResumeContextRequest) *ResumeContext
}

// MaybeWakeParent is called at every parent runnable state-transition point.
// With durable wakes gone it nudges the parent's parked turns and lets the
// periodic critical-notification scan retry anything that is not ready yet.
func (c *ResumeDispatcher) MaybeWakeParent(ctx context.Context, parentSessionID, parentTeamID, rootScopeID string) error {
	if c == nil {
		return nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	rootScopeID = strings.TrimSpace(rootScopeID)
	if parentSessionID == "" || rootScopeID == "" {
		return nil
	}
	if c.Runnable != nil && !c.Runnable(ctx, rootScopeID, parentSessionID, parentTeamID) {
		return nil
	}
	if c.NudgeParent != nil {
		_, err := c.NudgeParent(ctx, parentSessionID, rootScopeID)
		return err
	}

	return nil
}
