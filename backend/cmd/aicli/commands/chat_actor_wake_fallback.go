package commands

import (
	"context"
	"errors"
	"strings"
	"time"

	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// localWakeFallbackInterval resolves the effective wake-fallback cadence:
//
//   - unset (0) => supervision.DefaultWakeFallbackInterval (default-on: the
//     edge-triggered drain has no other guarantee when the parent is idle);
//   - negative => disabled, restoring the historical "next natural turn
//     preflight / explicit /supervision wake" semantics;
//   - positive => clamped to supervision.MinWakeFallbackInterval.
//
// The interpretation lives here (not in WithDefaults) so existing config
// goldens stay byte-identical while the default stays on for every host.
func localWakeFallbackInterval(cfg supervision.Config) time.Duration {
	switch {
	case cfg.WakeFallbackInterval < 0:
		return 0
	case cfg.WakeFallbackInterval == 0:
		return supervision.DefaultWakeFallbackInterval
	case cfg.WakeFallbackInterval < supervision.MinWakeFallbackInterval:
		return supervision.MinWakeFallbackInterval
	default:
		return cfg.WakeFallbackInterval
	}
}

// startLocalSupervisionWakeFallback starts the default-on bounded sweep that
// delivers durable wakes to an idle parent. The sweep is deliberately cheap:
// it probes for unclaimed wakes targeting this host's parent session and only
// then attempts a drain; with nothing pending it performs a single indexed
// read per tick. Like the other host loops it is bound to lifecycleCtx and
// tracked by asyncWG, so Close() waits for it instead of leaving a stray
// goroutine behind.
func (h *localChatRuntimeHost) startLocalSupervisionWakeFallback() {
	if h == nil || h.Supervision == nil || h.Supervision.Store == nil || h.Supervision.Wakes == nil || h.supervisionWake == nil {
		return
	}
	interval := localWakeFallbackInterval(h.supervisionConfig)
	if interval <= 0 {
		return
	}
	if h.lifecycleCtx == nil || h.lifecycleCtx.Err() != nil {
		// Host is closing or was never fully initialized: keep the once
		// helper callable for tests, but never start a loop Close() would
		// no longer wait for.
		return
	}
	h.wakeFallbackOnce.Do(func() {
		ctx, cancel := context.WithCancel(h.lifecycleCtx)
		h.wakeFallbackStop = cancel
		h.asyncWG.Add(1)
		go func() {
			defer h.asyncWG.Done()
			h.runLocalSupervisionWakeFallbackLoop(ctx, interval)
		}()
	})
}

// stopLocalSupervisionWakeFallback lets tests/debug paths stop the sweep
// without closing the whole host (Close() goes through lifecycleCtx).
func (h *localChatRuntimeHost) stopLocalSupervisionWakeFallback() {
	if h == nil || h.wakeFallbackStop == nil {
		return
	}
	h.wakeFallbackStop()
}

// localSettledParkedSweepInterval bounds how often the default-on wake fallback
// tick re-scans the parked-turn ledger. The agent-control reconciler also runs
// this sweep, but only every 10 minutes and only when a durable registry store
// is configured; a parked parent must not depend on that.
const localSettledParkedSweepInterval = 5 * time.Minute

func (h *localChatRuntimeHost) runLocalSupervisionWakeFallbackLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	lastSettledSweep := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// The settlement sweep runs before the pending-wake probe so a wake
			// scheduled by this tick can be drained by the same tick.
			if now := time.Now().UTC(); lastSettledSweep.IsZero() || now.Sub(lastSettledSweep) >= localSettledParkedSweepInterval {
				lastSettledSweep = now
				if _, err := h.sweepSettledParkedTurns(ctx, now); err != nil {
					logpkg.Warnf("supervision: settled parked-turn sweep failed: %v", err)
				}
			}
			// Best-effort: one failed read skips this tick, never the loop.
			if _, err := h.runLocalSupervisionWakeFallbackOnce(ctx); err != nil {
				logpkg.Warnf("supervision: wake fallback sweep failed: %v", err)
			}
		}
	}
}

// runLocalSupervisionWakeFallbackOnce probes for unclaimed wakes that target
// this host's parent session and, when found, attempts one drain per owned
// scope (session + active team). It returns whether a drain attempt was made.
//
// Busy parents and exhausted budgets keep the wake durable (the same gates as
// every other delivery path); a parent that is genuinely idle and inside
// budget gets woken without waiting for the next natural turn.
func (h *localChatRuntimeHost) runLocalSupervisionWakeFallbackOnce(ctx context.Context) (bool, error) {
	if h == nil || h.Supervision == nil || h.Supervision.Store == nil || h.Supervision.Wakes == nil || h.supervisionWake == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parentSessionID := h.localSupervisionProgressCheckSessionID()
	if parentSessionID == "" {
		return false, nil
	}
	// The fallback tick is also the host's periodic claim-maintenance point:
	// recover claims abandoned between `claimed` and `submitted`, and let the
	// admission service opportunistically prune terminal claim history. This
	// must run even when no wake is pending; otherwise an idle host can leave a
	// stale claim (and its duplicate-resume fence) in place indefinitely.
	if h.supervisionWake.Admission != nil {
		_, _ = h.supervisionWake.Admission.RecoverStaleClaims(ctx)
	}
	// 等待期兜底反馈：先按节拍判断是否需要排一次 wait_feedback wake（delta
	// 即时 / 长静默升级一次），再走既有的 pending-wake 排空——同一 tick 里
	// 新排出的 wake 就能被投递。活跃 run、活动等待窗口、排队用户输入与已有
	// 未投递 wake 都会让这一步静默（见 chat_actor_wait_feedback.go）。
	h.maybeScheduleWaitFeedback(ctx, parentSessionID)
	// Bounded probe: any still-actionable wake aimed at this parent (session
	// scope or team-lead scope) is enough to justify a drain attempt. Include
	// `submitting` rows: only a submitting row leaks the edge this fallback is
	// meant to recover, so filtering to claimed_at IS NULL would hide exactly
	// the crash window the consumer's stale-submitting recovery repairs.
	pending, err := h.Supervision.Store.ListWakePending(ctx, supervision.WakeFilter{
		TargetParentSessionID: parentSessionID,
		Limit:                 16,
	})
	if err != nil {
		return false, err
	}
	targets := make(map[string]string, len(pending))
	for _, wake := range pending {
		deliveryState := strings.TrimSpace(wake.DeliveryState)
		if strings.EqualFold(deliveryState, supervision.WakeDeliveryStateAccepted) && !wake.MarkerRepairRequired {
			continue
		}
		scope := strings.TrimSpace(wake.RootScopeID)
		if scope == "" {
			scope = parentSessionID
		}
		if _, exists := targets[scope]; !exists {
			targets[scope] = strings.TrimSpace(wake.TargetParentTeamID)
		}
	}
	if len(targets) == 0 {
		return false, nil
	}
	attempted := false
	for _, scope := range chatDebugSupervisionScopes(h.BaseSession, "") {
		if strings.TrimSpace(scope) == "" {
			continue
		}
		teamID, ok := targets[scope]
		if !ok {
			continue
		}
		err := h.requestSupervisedWakeDrainAndWaitForTeam(ctx, scope, parentSessionID, teamID)
		switch {
		case err == nil:
			attempted = true
		case errors.Is(err, supervision.ErrWakeParentBusy), errors.Is(err, supervision.ErrWakeRateLimited):
			// Durable by design: a busy parent or exhausted budget keeps the
			// wake pending for the next runnable transition.
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			// Host shutdown/caller cancellation is not a projection failure.
		default:
			logpkg.Warnf("supervision: wake fallback drain failed (parent=%s scope=%s): %v", parentSessionID, scope, err)
		}
	}
	return attempted, nil
}
