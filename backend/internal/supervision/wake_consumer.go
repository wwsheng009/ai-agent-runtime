package supervision

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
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

// WakeConsumer wires the durable wake scheduler into a host-provided parent
// turn delivery path. It is the concrete P2 closure for doc 6.5: there is no
// resident polling goroutine; the consumer is invoked at runnable state
// transition points (child completion projection, parent turn end) and, when
// the parent is runnable and the auto-turn budget allows it, delivers the
// aggregated lifecycle digest as one parent turn.
type WakeConsumer struct {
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
	// Projection supplies parked-turn settlement rows for the drain. It is
	// independent of Admission so a legacy host can still deliver settlements.
	Projection subagentbatch.BatchStore
	// settlementDelivered fences repeat drains in this process by settlement
	// identity. Cross-process exactly-once remains the projection claim.
	settlementDelivered sync.Map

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

// MaybeWakeParent is called at every parent runnable state-transition point:
// after a child completion projection and after the parent's own turn ends.
// It is safe to call when no wake is pending and when the parent is busy;
// both are no-ops that keep the durable wake row for a later runnable point.
func (c *WakeConsumer) MaybeWakeParent(ctx context.Context, parentSessionID, parentTeamID, rootScopeID string) error {
	if c == nil || c.Wakes == nil {
		return nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	rootScopeID = strings.TrimSpace(rootScopeID)
	if parentSessionID == "" || rootScopeID == "" {
		return nil
	}
	if c.Admission != nil {
		// Converge claims abandoned between `claimed` and `submitted` before a
		// new drain evaluates them. Recovery never retries the model turn.
		_, _ = c.Admission.RecoverStaleClaims(ctx)
		if err := c.recoverStaleSubmittingWakes(ctx, parentSessionID, parentTeamID, rootScopeID); err != nil {
			return err
		}
	}
	admissionResults := map[string]ResumeAdmissionResult{}
	var claimed []WakePending
	var digest *Digest
	var err error
	if c.Admission != nil {
		claimed, digest, err = c.Wakes.DrainRunnableWithAdmission(ctx, parentSessionID, parentTeamID, rootScopeID, c.Runnable,
			func(admitCtx context.Context, w WakePending) (ResumeAdmissionDecision, error) {
				// A results-consumption retry is control-plane-only and must
				// remain eligible even when the parent turn has already ended:
				// it never starts a model turn.
				if IsResultsConsumptionRetryWake(w.WakeReason) {
					return ResumeLegacy, nil
				}
				result, admitErr := c.Admission.Evaluate(admitCtx, ResumeAdmissionInputFromWake(w))
				if admitErr != nil {
					// A read failure is retryable, never "idle means resume".
					return RetryAdmission, nil
				}
				admissionResults[w.WakeID] = result
				return result.Decision, nil
			})
	} else {
		claimed, digest, err = c.Wakes.DrainRunnable(ctx, parentSessionID, parentTeamID, rootScopeID, c.Runnable)
	}
	if err != nil {
		// ErrWakeParentBusy / ErrWakeRateLimited: keep the wake durable;
		// the next runnable point (or the next natural turn preflight)
		// delivers the digest.
		if hasControlPlaneWake(claimed) {
			if releaseErr := c.releaseForRetry(ctx, claimed); releaseErr != nil {
				return joinDeliveryErrors(err, releaseErr)
			}
		}
		return err
	}
	if c.Projection != nil {
		extra, extraErr := BuildProjectionSettlementWakes(ctx, c.Projection, rootScopeID)
		if extraErr == nil {
			extra = c.filterDeliveredSettlements(extra)
			claimed = mergeTransientWakes(claimed, extra)
		}
		if len(extra) > 0 && digest == nil {
			digest = &Digest{}
		}
		if c.Admission != nil {
			for _, w := range claimed {
				if !w.Transient {
					continue
				}
				if _, ok := admissionResults[w.WakeID]; ok {
					continue
				}
				result, admitErr := c.Admission.Evaluate(ctx, ResumeAdmissionInputFromWake(w))
				if admitErr != nil {
					continue
				}
				admissionResults[w.WakeID] = result
			}
		}
	}
	if len(claimed) == 0 {
		return nil
	}

	deliveryCtx, stopWakeClaimRenewal := c.startWakeClaimRenewal(ctx, claimed)
	defer stopWakeClaimRenewal()
	// Marker-only repair must run before digest delivery checks. It does not
	// need lifecycle content and must never reach Deliver/DeliverResume.
	if hasControlPlaneWake(claimed) {
		return c.deliverResultsConsumptionRetry(deliveryCtx, parentSessionID, rootScopeID, claimed)
	}
	if digest == nil {
		return nil
	}
	// Delivery-time idempotency (C2-4 #15 / B4): a wake whose notify key was
	// already delivered — a replayed terminal event, or a row persisted right
	// before a crash — must not start a second resume (AC-P1-4a). The dropped
	// rows are still released below so their coalescing slot frees up.
	deliverable := c.Wakes.FilterDeliveredWakes(ctx, claimed)
	if len(deliverable) == 0 {
		c.releasePending(ctx, claimed)
		return nil
	}
	// Build the same-turn resume from the wakes that will actually be delivered.
	// The obligation ledger, not the lifecycle digest, is the authority for a
	// settlement wake: a cohort whose rows were already delivered to the parent
	// yields an empty digest (repeatInjectionSuppressed), but the parked turn
	// still has to resume.
	resume := c.buildResume(deliveryCtx, parentSessionID, rootScopeID, deliverable, digest)
	// The underlying notification may have been acknowledged, actioned, or
	// resolved while the parent was busy. DrainRunnable still claims that
	// stale durable wake so it can be cleaned up, but a digest without
	// deliverable content must not launch a content-free supervision turn.
	// A progress wake (P2-D) is the one family whose digest content is the
	// P0-B rollup instead of lifecycle items; see digestDeliverable. A
	// settlement wake is the second: its content is the ledger resume context.

	if c.DeliverResume == nil && hasTransientSettlementWakes(deliverable) &&
		!settlementResumeDeliverable(deliverable, resume) {
		resume = &ResumeContext{Text: "child obligations settled", Terminal: true, TotalCount: 1}
	}
	if !digestDeliverable(claimed, digest) && !settlementResumeDeliverable(deliverable, resume) {
		c.releasePending(ctx, claimed)
		return nil
	}
	// A6 (C2-5): a resume is a turn start, so it must pass the same capacity
	// gates as any spawn (MaxConcurrent / MaxDepth / visibility). A denial
	// keeps the wake durable — release the claim, never resolve it — and the
	// bounded-FIFO policy decides whether the stall escalates.
	if c.ResumeCapacity != nil {
		verdict, gateErr := c.ResumeCapacity.CanResume(ctx, c.resumeCapacityRequest(ctx, parentSessionID, parentTeamID, rootScopeID, deliverable))
		if gateErr == nil {
			if !verdict.Allowed {
				return c.deferResume(ctx, parentSessionID, parentTeamID, rootScopeID, claimed, deliverable, verdict)
			}
			// A6 静态门控（深度 / 可见性）：不排队、不升级——静态策略等不到，
			// 排队就是 G12 的"永久排队变相死锁"。resume 照常投递，但 digest
			// 显式带上限制，模型不必先撞一次派发面的拒绝。
			if verdict.Restricted {
				digest.SetResumeGate(verdict.Reason, verdict.Detail)
			}
		}
	}
	// Exactly-once: claim the settlement before building/submitting a resume.
	// Multiple wake rows for the same episode share one claim and one model
	// turn. A lost claim means another process already owns the continuation;
	// the local row is consumed as notification-only.
	claims := map[string]ResumeClaim{}
	if c.Admission != nil {
		kept := make([]WakePending, 0, len(deliverable))
		for _, w := range deliverable {
			result, ok := admissionResults[w.WakeID]
			if !ok || result.Decision != ResumeSameParkedTurn {
				if w.Transient {
					if !c.claimTransientDelivery(ctx, w) {
						continue
					}
				}
				kept = append(kept, w)
				continue
			}
			claimKey := strings.TrimSpace(result.ClaimKey)
			if claimKey == "" {
				claimKey = DeriveResumeClaimKey(result.Input.ParentSessionID, result.Input.ParentTurnID, result.Input.ParentEpisodeID, result.Input.SettlementCohortID, result.Input.SettlementID)
			}
			if _, exists := claims[claimKey]; exists {
				kept = append(kept, w)
				continue
			}
			claim, won, claimErr := c.Admission.Claim(ctx, result)
			if claimErr != nil {
				for _, held := range claims {
					_ = c.Admission.Release(ctx, held)
				}
				c.releasePending(ctx, claimed)
				return claimErr
			}
			if !won {
				_ = c.Wakes.markConsumed(ctx, w, "notification_only", "settlement_already_claimed")
				continue
			}
			claims[claimKey] = claim
			kept = append(kept, w)
		}
		deliverable = kept
		if len(deliverable) == 0 {
			for _, held := range claims {
				_ = c.Admission.Release(ctx, held)
			}
			c.releasePending(ctx, claimed)
			return nil
		}
	}
	// Keep every claimed settlement warm while buildResume/Deliver can take
	// longer than ClaimStaleAfter. The stop function is deferred so every
	// success/failure/early-return path cancels the heartbeat.
	stopClaimRenewal := c.startClaimRenewal(claims)
	defer stopClaimRenewal()
	wakeIDs := make([]string, 0, len(deliverable))
	storeWakeIDs := make([]string, 0, len(deliverable))
	for _, w := range deliverable {
		wakeIDs = append(wakeIDs, w.WakeID)
		if !w.Transient {
			storeWakeIDs = append(storeWakeIDs, w.WakeID)
		}
	}
	// Assemble the resume context from the ledger (best-effort: a missing or
	// failing projection degrades to the legacy digest prompt, never drops the
	// wake). The claimed wake's TurnID is only the scheduling-time hint; the
	// authoritative identity is the ledger's ParentTurnID, which the builder
	// prefers when it is present (I3 保底).
	c.attachResumeSuspensionIdentity(resume, deliverable, admissionResults)
	// Close the replay window before crossing the host's acceptance boundary.
	// A submitting row is intentionally ambiguous: recovery may repair it, but
	// no later drain may submit the original prompt a second time.
	wakeOwner := wakeClaimOwner(deliverable)
	if c.DeliverResume == nil && c.Deliver == nil {
		stopClaimRenewal()
		stopWakeClaimRenewal()
		if ctx.Err() != nil || wakeDeliveryLeaseLost(deliveryCtx) {
			return fmt.Errorf("wake delivery lease lost: %w", ErrWakeClaimFenceLost)
		}
		var releaseErr error
		for _, held := range claims {
			if c.Admission != nil {
				releaseErr = joinDeliveryErrors(releaseErr, c.Admission.Release(ctx, held))
			}
		}
		resolveErr := c.resolveWakeIDs(ctx, deliverable)
		return joinDeliveryErrors(releaseErr, resolveErr)
	}
	if len(storeWakeIDs) > 0 {
		if err := c.Wakes.store.MarkWakeDeliverySubmittingOwned(deliveryCtx, storeWakeIDs, wakeOwner, false, c.Wakes.wakeClaimValidAfter()); err != nil {
			return joinDeliveryErrors(err, c.releaseForRetry(ctx, deliverable))
		}
	}
	delivered := false
	if c.DeliverResume != nil {
		if err := c.DeliverResume(deliveryCtx, parentSessionID, rootScopeID, digest, wakeIDs, resume); err != nil {
			if deliveryCtx.Err() != nil {
				return fmt.Errorf("wake delivery lease lost: %w", ErrWakeClaimFenceLost)
			}
			return c.handleDeliveryError(ctx, deliveryCtx, parentSessionID, rootScopeID, digest, deliverable, resume, wakeIDs, claims, stopClaimRenewal, stopWakeClaimRenewal, err)
		}
		delivered = true
	} else if c.Deliver != nil {
		if err := c.Deliver(deliveryCtx, parentSessionID, rootScopeID, digest, wakeIDs); err != nil {
			if deliveryCtx.Err() != nil {
				return fmt.Errorf("wake delivery lease lost: %w", ErrWakeClaimFenceLost)
			}
			return c.handleDeliveryError(ctx, deliveryCtx, parentSessionID, rootScopeID, digest, deliverable, resume, wakeIDs, claims, stopClaimRenewal, stopWakeClaimRenewal, err)
		}
		delivered = true
	}
	if deliveryCtx.Err() != nil {
		return fmt.Errorf("wake delivery lease lost: %w", ErrWakeClaimFenceLost)
	}
	// The renewal loop may have advanced the claim version while the host was
	// accepting the prompt. Stop it before the terminal CAS and refresh the
	// claim snapshots so the accepted delivery is recorded with the new fence.
	stopClaimRenewal()
	stopWakeClaimRenewal()
	if ctx.Err() != nil || wakeDeliveryLeaseLost(deliveryCtx) {
		return fmt.Errorf("wake delivery lease lost: %w", ErrWakeClaimFenceLost)
	}
	if len(storeWakeIDs) > 0 {
		acceptedErr := c.Wakes.store.MarkWakeDeliveryAcceptedOwned(ctx, storeWakeIDs, wakeOwner, false, c.Wakes.wakeClaimValidAfter())
		if acceptedErr != nil {
			return acceptedErr
		}
	}
	// §6.8 / 审计 G3：announce only after the current wake owner persisted the
	// acceptance receipt. A stale delivery result cannot publish a late resume.
	if delivered {
		c.announceResume(ctx, parentSessionID, rootScopeID, deliverable, resume)
	}
	// A settlement wake can be delivered from an empty digest. DrainRunnable
	// could not account for that turn, so record it here to keep the invariant
	// "a started turn spends budget".
	if delivered && !digestDeliverable(claimed, digest) {
		c.Wakes.NoteDeliveredTurn(ctx, rootScopeID, parentSessionID, claimedWakeReasons(deliverable), c.clock())
	}
	var submittedErr error
	if delivered && c.Admission != nil {
		submittedErr = c.markClaimsSubmitted(ctx, claims, wakeIDs)

	}
	// The delivery ledger and wake resolution share one owned transaction. A
	// stale worker must not leave a ledger row behind after its delete CAS loses
	// the lease, because that would suppress the successor's wake.
	var consumptionErr error
	persisted := persistedWakes(deliverable)
	if submittedErr == nil {
		if len(persisted) > 0 {
			consumptionErr = c.Wakes.store.CommitWakeConsumptionOwned(
				ctx,
				persisted,
				wakeOwner,
				c.Wakes.wakeClaimValidAfter(),
				c.clock(),
				"model_turn",
				"",
			)
		}
		if consumptionErr != nil {
			consumptionErr = joinDeliveryErrors(consumptionErr, c.releaseForRetry(ctx, deliverable))
		}
	} else {
		consumptionErr = c.releaseForRetry(ctx, deliverable)
	}
	return joinDeliveryErrors(submittedErr, consumptionErr)
}

// settlementResumeDeliverable reports whether a settlement wake may start the
// same-turn resume even when the lifecycle digest has no items. A settlement
// wake is scheduled only after the durable ledger proves every obligation
// terminal; the resume context built from that ledger is its content. Requiring
// digest items here released the wake without a turn whenever the child rows had
// already been delivered to the parent, leaving the turn parked forever.

func hasTransientSettlementWakes(wakes []WakePending) bool {
	for _, w := range wakes {
		if w.Transient && strings.EqualFold(strings.TrimSpace(w.WakeReason), WakeReasonObligationSettled) {
			return true
		}
	}
	return false
}

func settlementResumeDeliverable(claimed []WakePending, resume *ResumeContext) bool {
	if resume == nil || !resume.Terminal || resume.TotalCount <= 0 {
		return false
	}
	for _, wake := range claimed {
		if strings.EqualFold(strings.TrimSpace(wake.WakeReason), WakeReasonObligationSettled) {
			return true
		}
	}
	return false
}

// recoverStaleSubmittingWakes closes the crash window between the durable
// "submitting" fence and the host acceptance receipt. The wake row cannot be
// blindly replayed: the actor may already have accepted the prompt. Resume
// admission has stronger parent-state evidence, so it is the authority here:
//
//   - recovered_unsubmitted / released => reopen the original wake;
//   - recovered_submitted / submitted => retain an accepted marker-repair row;
//   - recovery_pending / missing claim => leave the fenced row visible.
//
// Leaving an unknown row durable is intentional. It keeps the lifecycle
// notification auditable and avoids both duplicate parent turns and silently
// stranding a parked parent by deleting its only wake edge.
func (c *WakeConsumer) recoverStaleSubmittingWakes(ctx context.Context, parentSessionID, parentTeamID, rootScopeID string) error {
	if c == nil || c.Admission == nil || c.Wakes == nil || c.Wakes.store == nil {
		return nil
	}
	pending, err := c.Wakes.store.ListWakePending(ctx, WakeFilter{
		RootScopeID:           rootScopeID,
		TargetParentSessionID: parentSessionID,
		TargetParentTeamID:    parentTeamID,
	})
	if err != nil {
		return err
	}
	now := c.Wakes.now().UTC()
	staleAfter := c.Wakes.claimStaleAfter
	if staleAfter <= 0 {
		staleAfter = defaultWakeClaimStaleAfter
	}
	before := now.Add(-staleAfter)
	for _, wake := range pending {
		if strings.TrimSpace(wake.DeliveryState) != WakeDeliveryStateSubmitting || !staleWakeRow(wake, before) {
			continue
		}
		input := ResumeAdmissionInputFromWake(wake)
		claimKey := DeriveResumeClaimKey(
			input.ParentSessionID,
			input.ParentTurnID,
			input.ParentEpisodeID,
			input.SettlementCohortID,
			input.SettlementID,
		)
		if claimKey == "" {
			continue
		}
		claim, claimErr := c.Admission.LookupClaim(ctx, claimKey)
		if claimErr != nil {
			return claimErr
		}
		if claim == nil {
			continue
		}
		switch claim.State {
		case ResumeClaimStateReleased:
			if _, reopenErr := c.Wakes.store.ReopenStaleSubmittingWakePending(ctx, []string{wake.WakeID}, before); reopenErr != nil {
				return reopenErr
			}
		case ResumeClaimStateSubmitted:
			if _, acceptErr := c.Wakes.store.AcceptStaleSubmittingWakePending(ctx, []string{wake.WakeID}, before); acceptErr != nil {
				return acceptErr
			}
		}
	}
	return nil
}

func staleWakeRow(wake WakePending, before time.Time) bool {
	if wake.ClaimedAt != nil {
		return wake.ClaimedAt.Before(before)
	}
	return !wake.CreatedAt.IsZero() && wake.CreatedAt.Before(before)
}

func (c *WakeConsumer) handleDeliveryError(
	ctx context.Context,
	deliveryCtx context.Context,
	parentSessionID, rootScopeID string,
	digest *Digest,
	deliverable []WakePending,
	resume *ResumeContext,
	wakeIDs []string,
	claims map[string]ResumeClaim,
	stopClaimRenewal func(),
	stopWakeClaimRenewal func(),
	deliveryErr error,
) error {
	if stopClaimRenewal != nil {
		stopClaimRenewal()
	}
	if stopWakeClaimRenewal != nil {
		stopWakeClaimRenewal()
	}
	if ctx.Err() != nil || deliveryCtx.Err() != nil && wakeDeliveryLeaseLost(deliveryCtx) {
		return fmt.Errorf("wake delivery lease lost: %w", ErrWakeClaimFenceLost)
	}
	accepted, wasAccepted := AcceptedDelivery(deliveryErr)
	storeIDs := wakeIDsOf(persistedWakes(deliverable))
	if !wasAccepted {
		var claimErr error
		for _, held := range claims {
			if c.Admission != nil {
				claimErr = joinDeliveryErrors(claimErr, c.Admission.Release(ctx, held))
			}
		}
		wakeOwner := wakeClaimOwner(deliverable)
		var rejectErr error
		if len(storeIDs) > 0 {
			rejectErr = c.Wakes.store.MarkWakeDeliveryRejectedOwned(ctx, storeIDs, wakeOwner, c.Wakes.wakeClaimValidAfter())
		}
		releaseErr := c.releaseForRetry(ctx, deliverable)
		return joinDeliveryErrors(deliveryErr, joinDeliveryErrors(claimErr, joinDeliveryErrors(rejectErr, releaseErr)))
	}

	wakeOwner := wakeClaimOwner(deliverable)
	var acceptedFenceErr error
	if len(storeIDs) > 0 {
		acceptedFenceErr = c.Wakes.store.MarkWakeDeliveryAcceptedOwned(ctx, storeIDs, wakeOwner, accepted.RetryMarker, c.Wakes.wakeClaimValidAfter())
	}
	if acceptedFenceErr != nil {
		return joinDeliveryErrors(accepted, acceptedFenceErr)
	}
	var repairErr error
	if accepted.RetryMarker {
		if c.OnAcceptedDeliveryError == nil {
			repairErr = fmt.Errorf("accepted wake requires marker repair but no post-acceptance repair hook is configured")
		} else {
			repairErr = c.OnAcceptedDeliveryError(ctx, parentSessionID, rootScopeID, digest, deliverable, resume, accepted)
		}
	}

	// The actor accepted the prompt; even a later model error must not put the
	// original prompt back on the queue. Preserve evidence before closing it.
	c.announceResume(ctx, parentSessionID, rootScopeID, deliverable, resume)
	submittedErr := c.markClaimsSubmitted(ctx, claims, wakeIDs)
	var consumptionErr error
	if repairErr == nil && submittedErr == nil {
		consumptionErr = c.Wakes.store.CommitWakeConsumptionOwned(
			ctx,
			deliverable,
			wakeOwner,
			c.Wakes.wakeClaimValidAfter(),
			c.clock(),
			"model_turn",
			"",
		)
		if consumptionErr != nil {
			consumptionErr = joinDeliveryErrors(consumptionErr, c.releaseForRetry(ctx, deliverable))
		}
	} else {
		consumptionErr = c.releaseForRetry(ctx, deliverable)
	}
	return joinDeliveryErrors(accepted, joinDeliveryErrors(repairErr, joinDeliveryErrors(submittedErr, consumptionErr)))
}

// hasControlPlaneWake identifies rows that must never re-enter model delivery.
// The durable acceptance fence is authoritative even when the original wake
// reason was an ordinary lifecycle reason.
func hasControlPlaneWake(wakes []WakePending) bool {
	for _, wake := range wakes {
		if IsResultsConsumptionRetryWake(wake.WakeReason) ||
			strings.EqualFold(strings.TrimSpace(wake.DeliveryState), WakeDeliveryStateAccepted) {
			return true
		}
	}
	return false
}

func (c *WakeConsumer) markClaimsSubmitted(ctx context.Context, claims map[string]ResumeClaim, wakeIDs []string) error {
	if c == nil || c.Admission == nil {
		return nil
	}
	var firstErr error
	wakeID := strings.Join(wakeIDs, ",")
	for _, held := range claims {
		if err := c.Admission.MarkSubmitted(ctx, held, resumeClaimModelTurnID(held, wakeID)); err != nil {
			firstErr = joinDeliveryErrors(firstErr, err)
		}
	}
	return firstErr
}

func (c *WakeConsumer) resolveWakeIDs(ctx context.Context, wakes []WakePending) error {
	if c == nil || c.Wakes == nil {
		return nil
	}
	var firstErr error
	for _, wake := range persistedWakes(wakes) {
		if err := c.Wakes.ResolveWakeOwned(ctx, wake); err != nil {
			firstErr = joinDeliveryErrors(firstErr, fmt.Errorf("resolve wake %s: %w", wake.WakeID, err))
		}
	}
	return firstErr
}

func (c *WakeConsumer) deliverResultsConsumptionRetry(ctx context.Context, parentSessionID, rootScopeID string, claimed []WakePending) error {
	var repairWakes, otherWakes []WakePending
	for _, wake := range claimed {
		if IsResultsConsumptionRetryWake(wake.WakeReason) ||
			strings.EqualFold(strings.TrimSpace(wake.DeliveryState), WakeDeliveryStateAccepted) {
			repairWakes = append(repairWakes, wake)
		} else {
			otherWakes = append(otherWakes, wake)
		}
	}
	releaseOtherErr := c.releaseForRetry(ctx, otherWakes)
	if len(repairWakes) == 0 {
		return releaseOtherErr
	}
	// A failed accepted-delivery marker creates both an accepted original wake
	// (marker_repair_required) and an explicit marker-only retry wake. The
	// accepted row may predate the snapshot identity fields, so inherit identity
	// only from the retry wake for the same turn+episode in this claimed batch.
	// If there is no unique exact identity, fail closed below.
	retryIdentities := make(map[string]string)
	retryIdentityConflicts := make(map[string]bool)
	for _, wake := range repairWakes {
		if !IsResultsConsumptionRetryWake(wake.WakeReason) {
			continue
		}
		turnID := firstNonEmptyString(strings.TrimSpace(wake.ParentTurnID), strings.TrimSpace(wake.TurnID))
		episodeID := strings.TrimSpace(wake.ParentEpisodeID)
		identity, identityErr := wakeSettlementIdentity(wake)
		if turnID == "" || episodeID == "" || identityErr != nil || identity == "" {
			continue
		}
		key := strings.Join([]string{turnID, episodeID}, "|")
		if prior := retryIdentities[key]; prior != "" && prior != identity {
			retryIdentityConflicts[key] = true
		} else {
			retryIdentities[key] = identity
		}
	}
	for index := range repairWakes {
		wake := &repairWakes[index]
		if IsResultsConsumptionRetryWake(wake.WakeReason) || !wake.MarkerRepairRequired {
			continue
		}
		if _, identityErr := wakeSettlementIdentity(*wake); identityErr != nil {
			continue
		}
		if strings.TrimSpace(wake.SettlementID) != "" || strings.TrimSpace(wake.SettlementCohortID) != "" {
			continue
		}
		turnID := firstNonEmptyString(strings.TrimSpace(wake.ParentTurnID), strings.TrimSpace(wake.TurnID))
		episodeID := strings.TrimSpace(wake.ParentEpisodeID)
		key := strings.Join([]string{turnID, episodeID}, "|")
		if identity := retryIdentities[key]; identity != "" && !retryIdentityConflicts[key] {
			wake.SettlementID = identity
			wake.SettlementCohortID = identity
		}
	}
	groups := make(map[string][]WakePending)
	groupIdentities := make(map[string][3]string)
	var groupKeys []string
	for _, wake := range repairWakes {
		turnID := firstNonEmptyString(strings.TrimSpace(wake.ParentTurnID), strings.TrimSpace(wake.TurnID))
		// Accepted rows whose marker was already recorded only need the
		// delivery ledger/replay fence and can be repaired without a turn
		// identity. Results-consumption retry wakes and accepted rows carrying
		// marker_repair_required still need the parent turn identity for the
		// marker-only host callback.
		if turnID == "" && (IsResultsConsumptionRetryWake(wake.WakeReason) || wake.MarkerRepairRequired) {
			releaseErr := c.releaseForRetry(ctx, repairWakes)
			return joinDeliveryErrors(fmt.Errorf("results-consumption retry wake %s has no turn identity", wake.WakeID), joinDeliveryErrors(releaseOtherErr, releaseErr))
		}
		if turnID == "" {
			turnID = wake.WakeID
		}
		episodeID := strings.TrimSpace(wake.ParentEpisodeID)
		settlementIdentity, identityErr := wakeSettlementIdentity(wake)
		if identityErr != nil {
			releaseErr := c.releaseForRetry(ctx, repairWakes)
			return joinDeliveryErrors(identityErr, joinDeliveryErrors(releaseOtherErr, releaseErr))
		}
		groupKey := strings.Join([]string{turnID, episodeID, settlementIdentity}, "|")
		if _, exists := groups[groupKey]; !exists {
			groupKeys = append(groupKeys, groupKey)
			groupIdentities[groupKey] = [3]string{turnID, episodeID, settlementIdentity}
		}
		groups[groupKey] = append(groups[groupKey], wake)
	}
	for groupIndex, groupKey := range groupKeys {
		groupWakes := groups[groupKey]
		identity := groupIdentities[groupKey]
		turnID, episodeID, settlementIdentity := identity[0], identity[1], identity[2]
		needsMarkerRepair := false
		for _, wake := range groupWakes {
			if IsResultsConsumptionRetryWake(wake.WakeReason) || wake.MarkerRepairRequired {
				needsMarkerRepair = true
				break
			}
		}
		if needsMarkerRepair {
			if turnID == "" || episodeID == "" || settlementIdentity == "" {
				releaseErr := c.releaseResultsConsumptionRetryGroups(ctx, groupKeys[groupIndex:], groups)
				return joinDeliveryErrors(
					fmt.Errorf("results-consumption retry wake %s is missing complete suspension identity", groupWakes[0].WakeID),
					joinDeliveryErrors(releaseOtherErr, releaseErr),
				)
			}
			if c.DeliverResultsConsumptionRetryIdentity == nil {
				releaseErr := c.releaseResultsConsumptionRetryGroups(ctx, groupKeys[groupIndex:], groups)
				return joinDeliveryErrors(fmt.Errorf("results-consumption retry handler is not configured"), joinDeliveryErrors(releaseOtherErr, releaseErr))
			}
			err := c.DeliverResultsConsumptionRetryIdentity(ctx, parentSessionID, rootScopeID, turnID, episodeID, settlementIdentity)
			if err != nil {
				releaseErr := c.releaseResultsConsumptionRetryGroups(ctx, groupKeys[groupIndex:], groups)
				return joinDeliveryErrors(err, joinDeliveryErrors(releaseOtherErr, releaseErr))
			}
		}
		if ctx.Err() != nil || wakeDeliveryLeaseLost(ctx) {
			releaseErr := c.releaseResultsConsumptionRetryGroups(ctx, groupKeys[groupIndex:], groups)
			return joinDeliveryErrors(fmt.Errorf("wake delivery lease lost: %w", ErrWakeClaimFenceLost), joinDeliveryErrors(releaseOtherErr, releaseErr))
		}
		commitErr := c.Wakes.store.CommitWakeConsumptionOwned(
			ctx,
			groupWakes,
			wakeClaimOwner(groupWakes),
			c.Wakes.wakeClaimValidAfter(),
			c.clock(),
			"results_consumption_repair",
			"marker_repaired",
		)
		if commitErr != nil {
			releaseErr := c.releaseResultsConsumptionRetryGroups(ctx, groupKeys[groupIndex:], groups)
			return joinDeliveryErrors(commitErr, joinDeliveryErrors(releaseOtherErr, releaseErr))
		}
	}
	return releaseOtherErr
}

func wakeSettlementIdentity(wake WakePending) (string, error) {
	settlementID := strings.TrimSpace(wake.SettlementID)
	cohortID := strings.TrimSpace(wake.SettlementCohortID)
	if settlementID != "" && cohortID != "" && settlementID != cohortID {
		return "", fmt.Errorf("supervision: conflicting settlement identities on wake %s", strings.TrimSpace(wake.WakeID))
	}
	return firstNonEmptyString(cohortID, settlementID), nil
}

func (c *WakeConsumer) releaseResultsConsumptionRetryGroups(ctx context.Context, groupKeys []string, groups map[string][]WakePending) error {
	var remaining []WakePending
	for _, groupKey := range groupKeys {
		remaining = append(remaining, groups[groupKey]...)
	}
	return c.releaseForRetry(ctx, remaining)
}

func (c *WakeConsumer) filterDeliveredSettlements(wakes []WakePending) []WakePending {
	kept := make([]WakePending, 0, len(wakes))
	for _, w := range wakes {
		key := strings.TrimSpace(w.NotifyKey)
		if key != "" {
			if _, loaded := c.settlementDelivered.LoadOrStore(key, struct{}{}); loaded {
				continue
			}
		}
		kept = append(kept, w)
	}
	return kept
}

// claimTransientDelivery serializes a projection wake even on hosts without an
// admission service.
func (c *WakeConsumer) claimTransientDelivery(ctx context.Context, w WakePending) bool {
	projection, ok := c.Projection.(subagentbatch.ParkedTurnStateStore)
	if !ok {
		return true
	}
	won, err := projection.ClaimParkedTurnResume(
		ctx, w.TargetParentSessionID, w.ParentTurnID, "delivery:"+w.WakeID, time.Now().UTC(),
	)
	return err == nil && won
}

// mergeTransientWakes appends projection-synthesized wakes that do not already
// have a persisted row for the same notify key.
func mergeTransientWakes(claimed, extra []WakePending) []WakePending {
	if len(extra) == 0 {
		return claimed
	}
	seen := make(map[string]struct{}, len(claimed))
	for _, w := range claimed {
		if key := strings.TrimSpace(w.NotifyKey); key != "" {
			seen[key] = struct{}{}
		}
	}
	for _, w := range extra {
		key := strings.TrimSpace(w.NotifyKey)
		if key != "" {
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
		}
		claimed = append(claimed, w)
	}
	return claimed
}

// persistedWakes drops transient wakes before any wake-row store operation.
func persistedWakes(wakes []WakePending) []WakePending {
	kept := make([]WakePending, 0, len(wakes))
	for _, w := range wakes {
		if !w.Transient {
			kept = append(kept, w)
		}
	}
	return kept
}

func wakeIDsOf(wakes []WakePending) []string {
	ids := make([]string, 0, len(wakes))
	for _, wake := range wakes {
		if id := strings.TrimSpace(wake.WakeID); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// resumeCapacityRequest describes the resume the claimed wakes would start, in
// the terms the host gate needs (A6). QueueDepth counts the wakes already
// waiting unclaimed for the same parent: those are the rows this resume would
// join when denied.
func (c *WakeConsumer) resumeCapacityRequest(ctx context.Context, parentSessionID, parentTeamID, rootScopeID string, claimed []WakePending) ResumeCapacityRequest {
	req := ResumeCapacityRequest{
		RootScopeID:           rootScopeID,
		TargetParentSessionID: parentSessionID,
		TargetParentTeamID:    parentTeamID,
		TurnID:                claimedTurnID(claimed),
		QueuedAt:              earliestWakeCreatedAt(claimed),
	}
	for _, w := range claimed {
		req.WakeIDs = append(req.WakeIDs, w.WakeID)
		if reason := strings.TrimSpace(w.WakeReason); reason != "" {
			req.WakeReasons = append(req.WakeReasons, reason)
		}
	}
	if depth, err := c.Wakes.PendingDepth(ctx, rootScopeID, parentSessionID, parentTeamID); err == nil {
		req.QueueDepth = depth
	}
	return req
}

// deferResume is the A6 denial path: the resume may not start now, so the
// wakes stay durable and keep their FIFO slot instead of being dropped or
// marked delivered. Already-delivered rows (a replayed terminal event) are
// dropped exactly like the delivery path does — keeping them queued would only
// re-drain and re-drop them forever. When the bounded FIFO is exceeded the
// stall escalates as one durable critical + action_required notification.
func (c *WakeConsumer) deferResume(ctx context.Context, parentSessionID, parentTeamID, rootScopeID string, claimed, deliverable []WakePending, verdict ResumeCapacityVerdict) error {
	keep := make(map[string]bool, len(deliverable))
	for _, w := range deliverable {
		keep[w.WakeID] = true
	}
	for _, w := range claimed {
		if keep[w.WakeID] {
			continue
		}
		_ = c.Wakes.ResolveWakeOwned(ctx, w)
	}
	for _, w := range deliverable {
		// Release (not resolve): the row stays pending for the next runnable
		// window, which is what makes the queue durable across parent turns.
		_ = c.Wakes.ReleaseWake(ctx, w.WakeID, w.ClaimedBy)
	}
	now := c.clock()
	state := ResumeQueueState{
		RootScopeID:           rootScopeID,
		TargetParentSessionID: parentSessionID,
		TargetParentTeamID:    parentTeamID,
		TurnID:                claimedTurnID(deliverable),
		QueuedAt:              earliestWakeCreatedAt(deliverable),
		Gate:                  strings.TrimSpace(verdict.Reason),
		GateDetail:            strings.TrimSpace(verdict.Detail),
	}
	if len(deliverable) > 0 {
		state.WakeID = deliverable[0].WakeID
		state.WakeReason = deliverable[0].WakeReason
		if pos, err := c.Wakes.QueuePosition(ctx, rootScopeID, parentSessionID, parentTeamID, state.WakeID); err == nil {
			state.Position = pos.Position
			state.Depth = pos.Total
		}
	}
	if !state.QueuedAt.IsZero() {
		state.Waited = now.Sub(state.QueuedAt)
	}
	if c.OnResumeDeferred != nil {
		func() {
			defer func() { _ = recover() }()
			c.OnResumeDeferred(ctx, state)
		}()
	}
	if cause, escalate := ResumeQueueEscalation(state, c.ResumeQueue, now); escalate {
		if _, err := c.Wakes.store.UpsertNotification(ctx, resumeQueueNotification(state, cause, now)); err != nil {
			return fmt.Errorf("escalate deferred resume: %w", err)
		}
	}
	return nil
}

// clock reads the scheduler's injectable clock, falling back to wall time so a
// hand-built consumer (tests, embedders) never panics on a nil clock.
func (c *WakeConsumer) clock() time.Time {
	if c != nil && c.Wakes != nil && c.Wakes.now != nil {
		return c.Wakes.now().UTC()
	}
	return time.Now().UTC()
}

// buildResume assembles the same-turn resume context for the claimed wakes.
// It is best-effort by construction: any missing projection yields nil (the
// caller then keeps the legacy digest prompt) rather than an error that would
// swallow the wake.
func (c *WakeConsumer) buildResume(ctx context.Context, parentSessionID, rootScopeID string, claimed []WakePending, digest *Digest) *ResumeContext {
	req := ResumeContextRequest{
		ParentSessionID:    parentSessionID,
		RootScopeID:        rootScopeID,
		TurnID:             claimedTurnID(claimed),
		ParentEpisodeID:    claimedEpisodeID(claimed),
		SettlementIdentity: claimedSettlementIdentity(claimed),
		Digest:             digest,
		WakeReasons:        claimedWakeReasons(claimed),
	}
	builder := c.ResumeBuilder
	if builder == nil {
		if c.Wakes == nil {
			return nil
		}
		builder = c.Wakes.BuildResumeContext
	}
	var resume *ResumeContext
	func() {
		defer func() {
			if recover() != nil {
				resume = nil
			}
		}()
		resume = builder(ctx, req)
	}()
	if resume == nil || strings.TrimSpace(resume.Text) == "" {
		return nil
	}
	// A custom builder may omit identity fields. Restore the authoritative
	// wake-bound values without erasing values the builder derived from the
	// durable suspension. Lifecycle wakes intentionally carry only turn_id, so
	// an unconditional empty-value assignment would turn a valid parked resume
	// into a notification-only one.
	if value := strings.TrimSpace(req.ParentEpisodeID); value != "" {
		resume.EpisodeID = value
	}
	if value := strings.TrimSpace(req.SettlementIdentity); value != "" {
		resume.SettlementIdentity = value
	}
	return resume
}

// attachResumeSuspensionIdentity copies a CAS snapshot from the admission
// decision into the resume context. The result-consumption receipt must refer
// to the same park/settlement segment that admission validated, not whichever
// suspension happens to exist when the asynchronous host callback runs.
func (c *WakeConsumer) attachResumeSuspensionIdentity(
	resume *ResumeContext,
	claimed []WakePending,
	admissionResults map[string]ResumeAdmissionResult,
) {
	if resume == nil || c == nil || c.Admission == nil {
		return
	}
	var snapshot *subagentbatch.TurnSuspension
	identity := ""
	episodeID := ""
	for _, wake := range claimed {
		result, ok := admissionResults[wake.WakeID]
		if !ok || result.Suspension == nil {
			continue
		}
		record := result.Suspension
		recordTurnID := strings.TrimSpace(record.TurnID)
		resumeTurnID := strings.TrimSpace(resume.TurnID)
		if recordTurnID == "" || resumeTurnID == "" || recordTurnID != resumeTurnID {
			continue
		}
		recordEpisodeID := strings.TrimSpace(record.EpisodeID)
		resumeEpisodeID := strings.TrimSpace(resume.EpisodeID)
		if recordEpisodeID == "" {
			continue
		}
		if resumeEpisodeID != "" && recordEpisodeID != resumeEpisodeID {
			continue
		}
		if episodeID != "" && episodeID != recordEpisodeID {
			// Coalesced wakes resolved to different park episodes. A single
			// boolean receipt cannot acknowledge both segments.
			resume.SettlementIdentity = ""
			resume.ParkedAt = time.Time{}
			resume.SettlementEpoch = 0
			return
		}
		episodeID = recordEpisodeID
		currentIdentity := record.SettlementIdentity()
		if currentIdentity == "" {
			continue
		}
		if identity != "" && identity != currentIdentity {
			// Multiple settlement snapshots were coalesced. A single boolean
			// receipt cannot safely acknowledge more than one segment.
			resume.SettlementIdentity = ""
			resume.ParkedAt = time.Time{}
			resume.SettlementEpoch = 0
			return
		}
		identity = currentIdentity
		snapshot = record
	}
	if snapshot == nil || identity == "" {
		return
	}
	// A lifecycle wake may target only turn_id. The admission snapshot is the
	// durable row the gate actually validated, so it is allowed to fill the
	// missing episode as well as the result-segment identity.
	if strings.TrimSpace(resume.EpisodeID) == "" {
		resume.EpisodeID = episodeID
	}
	wakeIdentity := strings.TrimSpace(resume.SettlementIdentity)
	if wakeIdentity != "" && wakeIdentity != identity {
		// The wake was scheduled for a prior result segment. It may remain a
		// notification, but must not acknowledge the current segment.
		resume.SettlementIdentity = ""
		resume.ParkedAt = time.Time{}
		resume.SettlementEpoch = 0
		return
	}
	resume.SettlementIdentity = identity
	resume.ParkedAt = snapshot.ParkedAt
	resume.SettlementEpoch = snapshot.SettlementEpoch
}

// claimedWakeReasons lists the claimed wakes' reasons in claim order (trimmed,
// empties dropped). The resume builder only uses them to phrase the prompt
// trigger — the join verdict always comes from the ledger projection.
func claimedWakeReasons(claimed []WakePending) []string {
	reasons := make([]string, 0, len(claimed))
	for _, w := range claimed {
		if reason := strings.TrimSpace(w.WakeReason); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

// announceResume forwards one bounded resume milestone to the host hook. The
// supervision package never knows how the host renders it; the trigger class
// and the ledger verdict are what make it useful (UI: "托管挂起 → 恢复";
// 审计: 这次恢复消费了哪些 wake、当时账本是否全终态).
func (c *WakeConsumer) announceResume(ctx context.Context, parentSessionID, rootScopeID string, claimed []WakePending, resume *ResumeContext) {
	if c == nil || c.Announce == nil {
		return
	}
	reasons := make([]string, 0, len(claimed))
	ann := ResumeAnnouncement{
		TurnID:          claimedTurnID(claimed),
		EpisodeID:       claimedEpisodeID(claimed),
		ParentSessionID: parentSessionID,
		RootScopeID:     rootScopeID,
		WakeIDs:         make([]string, 0, len(claimed)),
		PendingCount:    -1,
		Status:          "unknown",
	}
	for _, w := range claimed {
		ann.WakeIDs = append(ann.WakeIDs, w.WakeID)
		if reason := strings.TrimSpace(w.WakeReason); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	ann.WakeReasons = reasons
	ann.Trigger = ResumeTriggerForReasons(reasons)
	if resume != nil {
		if turnID := strings.TrimSpace(resume.TurnID); turnID != "" {
			ann.TurnID = turnID
		}
		ann.PendingCount = resume.PendingCount
		if status := strings.TrimSpace(resume.Status); status != "" {
			ann.Status = status
		}
		ann.Terminal = resume.Terminal
		ann.Summary = boundedResumeSummary(resume.DigestText)
	}
	func() {
		defer func() { _ = recover() }()
		c.Announce(ctx, ann)
	}()
}

// claimedTurnID returns the scheduling-time turn hint of the claimed wakes.
// Coalesced wakes for the same parent share one turn in practice; the first
// non-empty hint wins and the ledger backfill remains authoritative.
func claimedTurnID(claimed []WakePending) string {
	for _, w := range claimed {
		if turnID := strings.TrimSpace(w.TurnID); turnID != "" {
			return turnID
		}
	}
	return ""
}

// claimedSettlementIdentity returns a value only when all claimed wakes that
// carry one agree. A mixed batch is intentionally identity-less: coalescing
// different settlement segments into one marker would be unsafe.
func claimedSettlementIdentity(claimed []WakePending) string {
	identity := ""
	for _, w := range claimed {
		value := firstNonEmptyString(strings.TrimSpace(w.SettlementCohortID), strings.TrimSpace(w.SettlementID))
		if value == "" {
			continue
		}
		if identity == "" {
			identity = value
			continue
		}
		if identity != value {
			return ""
		}
	}
	return identity
}

// claimedEpisodeID returns the logical episode carried by the claimed wake
// rows. The durable settlement wake records the parked episode; a legacy row
// without one simply omits the field from the announcement.
func claimedEpisodeID(claimed []WakePending) string {
	for _, w := range claimed {
		if episodeID := strings.TrimSpace(w.ParentEpisodeID); episodeID != "" {
			return episodeID
		}
	}
	return ""
}

func (c *WakeConsumer) release(ctx context.Context, wakes []WakePending) {
	for _, wake := range persistedWakes(wakes) {
		_ = c.Wakes.ResolveWakeOwned(ctx, wake)
	}
}

// releaseForRetry drops the current claim without resolving the durable wake.
// A failed delivery has no receipt, so a later runnable-point drain must be
// able to retry the same wake instead of depending on a new lifecycle event.
func (c *WakeConsumer) releaseForRetry(ctx context.Context, wakes []WakePending) error {
	var releaseErr error
	for _, wake := range persistedWakes(wakes) {
		id := strings.TrimSpace(wake.WakeID)
		if err := c.Wakes.ReleaseWake(ctx, id, wake.ClaimedBy); err != nil {
			if releaseErr == nil {
				releaseErr = fmt.Errorf("wake %s: %w", id, err)
			} else {
				releaseErr = fmt.Errorf("%v; wake %s: %w", releaseErr, id, err)
			}
		}
	}
	return releaseErr
}

// releasePending resolves the claimed rows that admission/coalescing left out
// of the final delivery set. Notification evidence remains durable; only the
// pending wake row is closed.
func (c *WakeConsumer) releasePending(ctx context.Context, wakes []WakePending) {
	c.release(ctx, wakes)
}
