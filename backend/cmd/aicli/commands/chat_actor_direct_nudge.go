package commands

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

type localSupervisionNudgeKey struct {
	root   string
	parent string
}

type localSupervisionNudge struct {
	// pending/wake belong to independent edges (child completion, gate release,
	// sweep). A worker's own busy result must never manufacture a pending edge.
	pending bool
	wake    chan struct{}
	// deferred is set by deferSettlementNudge: the settlement was ready but the
	// parent was not admissible, so the worker must look again shortly.
	deferred bool
	retries  int
}

const (
	// localSettlementRetryInitialDelay / MaxDelay / MaxAttempts bound the
	// in-process re-check of a settlement that was skipped because the parent
	// was not admissible. The actor releases its run ownership before publishing
	// session_end, but the host/executor can still own the turn gate until the
	// terminal reply and UI cleanup finish. Gate release supplies a fresh edge;
	// bounded retries cover other admission/ownership transitions. The periodic
	// sweep and future independent edges remain the long stops.
	localSettlementRetryInitialDelay = 1500 * time.Millisecond
	localSettlementRetryMaxDelay     = 60 * time.Second
	localSettlementRetryMaxAttempts  = 12
)

func localSettlementRetryDelay(attempt int) time.Duration {
	if attempt <= 1 {
		return localSettlementRetryInitialDelay
	}
	delay := localSettlementRetryInitialDelay
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= localSettlementRetryMaxDelay {
			return localSettlementRetryMaxDelay
		}
	}
	return delay
}

// requestSupervisionNudge delivers pending settlement/progress work for one
// parent through the wake-free resume path.
func (h *localChatRuntimeHost) requestSupervisionNudge(ctx context.Context, rootScopeID, parentSessionID string) {
	if h == nil || h.SubagentBatches == nil {
		return
	}
	_, _ = supervisionNudgeParent(ctx, h, rootScopeID, parentSessionID)
}

func supervisionNudgeParent(ctx context.Context, h *localChatRuntimeHost, rootScopeID, parentSessionID string) (bool, error) {
	return supervision.NudgeParentParked(ctx, h.turnResumeHost(rootScopeID), parentSessionID)
}

// turnResumeHost is the single wiring of the settlement/resume control plane for
// the local chat host. Every nudge entry point uses it so the runnable gate, the
// partial-report sink and the deferred re-check cannot drift between call sites.
func (h *localChatRuntimeHost) turnResumeHost(rootScopeID string) supervision.TurnResumeHost {
	if h == nil {
		return supervision.TurnResumeHost{}
	}
	return supervision.TurnResumeHost{
		Batches:         h.SubagentBatches,
		Resolvers:       h.obligationResolvers(),
		RootScopeID:     rootScopeID,
		Drain:           h.requestSupervisedWakeDrain,
		PartialReport:   h.deliverPartialReport,
		InjectResume:    h.turnResumeInjector(),
		Runnable:        h.turnResumeRunnable(),
		DeferSettlement: h.deferSettlementNudge,
	}
}

// deferSettlementNudge re-arms the coalesced nudge worker for one parked turn.
// The settlement service calls it when admission is unavailable (actor state,
// host turn gate, or session lease). session_end precedes the normal terminal
// reply, not the actor's idle state: a host gate can outlive actor ownership.
func (h *localChatRuntimeHost) deferSettlementNudge(_ context.Context, record *subagentbatch.TurnSuspension) {
	if h == nil || record == nil {
		return
	}
	key := localSupervisionNudgeKey{
		root:   rootScopeIDFor(record),
		parent: strings.TrimSpace(record.SessionID),
	}
	if key.parent == "" {
		return
	}
	h.subagentMu.Lock()
	if state := h.supervisionNudges[key]; state != nil {
		state.deferred = true
		h.subagentMu.Unlock()
		return
	}
	h.subagentMu.Unlock()
	// A synchronous nudge (child terminal path) owns no worker: start one. Its
	// first pass is immediate and the following passes are the bounded retries.
	h.enqueueSupervisionNudge(key.root, key.parent)
}

func (h *localChatRuntimeHost) requestSupervisedWakeDrain(rootScopeID, parentSessionID string) {
	h.enqueueSupervisionNudge(rootScopeID, parentSessionID)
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
	h.enqueueSupervisionNudge(rootScopeID, parentSessionID)
}

// enqueueSupervisionNudge keeps policy queries and actor admission off lifecycle
// callback stacks. In particular session_end can run with actor ownership
// already released but the foreground executor still owning the host turn gate.
func (h *localChatRuntimeHost) enqueueSupervisionNudge(rootScopeID, parentSessionID string) {
	if h == nil || h.SubagentBatches == nil {
		return
	}
	key := localSupervisionNudgeKey{
		root: strings.TrimSpace(rootScopeID), parent: strings.TrimSpace(parentSessionID),
	}
	if key.parent == "" {
		return
	}
	if key.root == "" {
		key.root = key.parent
	}
	h.subagentMu.Lock()
	if h.closing {
		h.subagentMu.Unlock()
		return
	}
	if current := h.supervisionNudges[key]; current != nil {
		current.pending = true
		select {
		case current.wake <- struct{}{}:
		default:
		}
		h.subagentMu.Unlock()
		return
	}
	if h.supervisionNudges == nil {
		h.supervisionNudges = make(map[localSupervisionNudgeKey]*localSupervisionNudge)
	}
	if h.supervisionNudgeCtx == nil {
		baseCtx := h.lifecycleCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		h.supervisionNudgeCtx, h.supervisionNudgeCancel = context.WithCancel(baseCtx)
	}
	ctx := h.supervisionNudgeCtx
	nudge := &localSupervisionNudge{wake: make(chan struct{}, 1)}
	h.supervisionNudges[key] = nudge
	// Close sets closing under this same lock before waiting for asyncWG.
	h.asyncWG.Add(1)
	h.subagentMu.Unlock()
	go h.runSupervisionNudges(ctx, key, nudge)
}

func (h *localChatRuntimeHost) runSupervisionNudges(ctx context.Context, key localSupervisionNudgeKey, nudge *localSupervisionNudge) {
	defer h.asyncWG.Done()
	for {
		h.subagentMu.Lock()
		if h.closing || ctx.Err() != nil {
			delete(h.supervisionNudges, key)
			h.subagentMu.Unlock()
			return
		}
		// This pass consumes every edge preceding it. Only edges arriving during
		// the query/delivery below need a trailing pass.
		nudge.pending = false
		nudge.deferred = false
		select {
		case <-nudge.wake:
		default:
		}
		h.subagentMu.Unlock()
		h.requestSupervisionNudge(ctx, key.root, key.parent)

		h.subagentMu.Lock()
		if h.closing || ctx.Err() != nil {
			delete(h.supervisionNudges, key)
			h.subagentMu.Unlock()
			return
		}
		if nudge.pending {
			// A genuine edge (especially gate release) supersedes a busy result
			// from this pass. Do not delay it behind the retry timer.
			h.subagentMu.Unlock()
			continue
		}
		if nudge.deferred {
			if nudge.retries < localSettlementRetryMaxAttempts {
				nudge.retries++
				delay := localSettlementRetryDelay(nudge.retries)
				h.subagentMu.Unlock()
				if !waitLocalSettlementRetry(ctx, delay, nudge.wake) {
					h.subagentMu.Lock()
					delete(h.supervisionNudges, key)
					h.subagentMu.Unlock()
					return
				}
				continue
			}
			// Initial pass + at most MaxAttempts automatic retries per worker.
			// Busy results do not set pending or reset this budget; at the
			// ceiling we retire, leaving the durable turn parked and uncharged.
			// A later independent edge/sweep may start a new worker.
		}
		delete(h.supervisionNudges, key)
		h.subagentMu.Unlock()
		return
	}
}

// waitLocalSettlementRetry waits for a bounded retry slot or an independent
// nudge edge. Close cancels this wait even on hosts without a lifecycle context.
func waitLocalSettlementRetry(ctx context.Context, delay time.Duration, wake <-chan struct{}) bool {
	if ctx == nil {
		return false
	}
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return ctx.Err() == nil
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func (h *localChatRuntimeHost) stopLocalSupervisionWakeDispatcher() {
	if h == nil {
		return
	}
	h.subagentMu.Lock()
	defer h.subagentMu.Unlock()
	if h.supervisionNudgeCancel != nil {
		h.supervisionNudgeCancel()
	}
}

func (h *localChatRuntimeHost) startLocalSupervisionWakeDispatcher() bool { return false }

func (h *localChatRuntimeHost) requestTurnEndWakeDrain(rootScopeID, parentSessionID string) {
	h.enqueueSupervisionNudge(rootScopeID, parentSessionID)
}

func (h *localChatRuntimeHost) startLocalSupervisionWakeFallback() {}
