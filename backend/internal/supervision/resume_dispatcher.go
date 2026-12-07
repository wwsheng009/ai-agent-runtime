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
type ResumeDispatcher struct {
	// Wakes is the durable wake scheduler; required.
	Wakes *WakeScheduler
	// Runnable decides whether the parent may start another turn right now
	// (doc 6.5 rule 2: no concurrent second turn while running / waiting
	// approval / waiting input / rewinding). When nil the parent is always
	// considered runnable; hosts should provide a state-based check so a
	// busy parent keeps the wake pending instead of queueing a second turn.
	Runnable ParentRunnable
	// Deliver submits the aggregated digest as one parent turn. It receives
	// the wake's root scope plus the claimed wake ids so hosts can correlate
	// the delivery and can re-schedule the wake when the turn never started
	// (plan §6-F: a swallowed submission error would consume the parent's
	// only auto-wake). A nil Deliver still drains and resolves wakes
	// (notification stays durable in the inbox and preflight injects it on
	// the next natural turn).
	Deliver func(ctx context.Context, parentSessionID, rootScopeID string, digest *Digest, wakeIDs []string) error
	// NudgeSettlement delivers parked settlements directly at a runnable
	// transition, replacing the transient settlement wake.
	NudgeSettlement func(ctx context.Context, parentSessionID, rootScopeID string) (bool, error)
	// NudgeParent delivers pending settlement/progress work for one parent
	// without a durable wake row.
	NudgeParent func(ctx context.Context, parentSessionID, rootScopeID string) (bool, error)
	// DeliverResume optionally receives the same-turn resume context next to
	// the digest (plan C2-1: wake 升级为 resume). Hosts that can inject into
	// the parked turn use it to resume with the same turn_id (I3); when nil,
	// delivery falls back to Deliver, which keeps the legacy "new turn"
	// semantics for unwired hosts.
	DeliverResume func(ctx context.Context, parentSessionID, rootScopeID string, digest *Digest, wakeIDs []string, resume *ResumeContext) error
	// ResumeBuilder optionally overrides how the resume context is assembled.
	// nil uses the wake scheduler's wired ledger + progress projections
	// (WakeScheduler.BuildResumeContext).
	ResumeBuilder func(ctx context.Context, req ResumeContextRequest) *ResumeContext

	// ResumeCapacity is the host-owned "resume = 起 turn" gate (plan C2-5 /
	// A6). When it denies, the claimed wakes go back to the pending queue
	// (durable, FIFO position preserved) instead of starting a turn. nil keeps
	// the pre-A6 behavior: a runnable parent always resumes. A probe error
	// fails open (deliver): an unreadable limiter must never wedge supervision.
	ResumeCapacity ResumeCapacityProbe
	// ResumeQueue bounds the deferral FIFO (timeout + depth, A6 有界 FIFO).
	// The zero value uses the package defaults.
	ResumeQueue ResumeQueuePolicy
	// OnResumeDeferred optionally observes a deferred resume so the host can
	// surface the queue position in its digest/UI (A6: digest 显示排队位次).
	// A nil hook is a no-op and panics are contained.
	OnResumeDeferred func(ctx context.Context, state ResumeQueueState)
	// Announce optionally publishes the §6.8 turn.resumed milestone after the
	// host actually delivered the resume (G3: 挂起 → 恢复的可观测闭环). It is
	// called only on the success path — a failed delivery keeps the wake durable
	// and must not announce a resume that never started. Like the other hooks it
	// is best-effort: a nil hook is a no-op and panics are contained.
	Announce func(ctx context.Context, announcement ResumeAnnouncement)
	// OnAcceptedDeliveryError repairs a failure that happened after the host
	// durably accepted the prompt. The hook must persist a marker-only retry
	// before returning; the original prompt is never made retryable.
	OnAcceptedDeliveryError func(ctx context.Context, parentSessionID, rootScopeID string, digest *Digest, wakes []WakePending, resume *ResumeContext, cause error) error
	// DeliverResultsConsumptionRetry handles the marker-only wake created by
	// OnAcceptedDeliveryError. It must not submit a model prompt.
	//
	// Deprecated: durable marker-repair wakes require the identity-aware
	// callback below and fail closed when their episode/settlement identity is
	// incomplete. This field remains for source compatibility only.
	DeliverResultsConsumptionRetry func(ctx context.Context, parentSessionID, rootScopeID, turnID string) error
	// DeliverResultsConsumptionRetryIdentity is the identity-fenced form. Hosts
	// must wire this for durable parked turns; a legacy turn-only callback is
	// never used for marker repair.
	DeliverResultsConsumptionRetryIdentity func(ctx context.Context, parentSessionID, rootScopeID, turnID, episodeID, settlementIdentity string) error
	// Admission is the shared resume-admission service. When set, only wakes
	// that resolve to ResumeSameParkedTurn (or the P0 legacy bridge) may start a
	// model turn; late/detached settlements are consumed as durable
	// notifications without spending wake budget.
	Admission *ResumeAdmissionService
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
	if c.NudgeSettlement != nil {
		_, err := c.NudgeSettlement(ctx, parentSessionID, rootScopeID)
		return err
	}
	return nil
}
