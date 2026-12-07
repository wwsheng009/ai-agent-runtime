package runtimeapi

import (
	"context"
	"errors"
	"strings"
	"time"

	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// apiSupervisedWakeDrainTimeout bounds one serialized scan-wake drain; the
// drain talks to the durable control plane and must never outlive its purpose
// (the CLI host carries the same 30s bound).
const apiSupervisedWakeDrainTimeout = 30 * time.Second
const apiSupervisedWakeDispatchQueueLimit = 512
const apiSupervisionWakeRecoveryLimit = 256

type apiWakeDispatchRequest struct {
	rootScopeID        string
	parentSessionID    string
	parentTeamID       string
	checkTurnEndPolicy bool
	waiters            []chan error
}

func apiWakeDispatchKey(rootScopeID, parentSessionID, parentTeamID string) string {
	return strings.TrimSpace(rootScopeID) + "\x00" + strings.TrimSpace(parentSessionID) + "\x00" + strings.TrimSpace(parentTeamID)
}

func (h *Handler) startSupervisionWakeDispatcher() bool {
	if h == nil {
		return false
	}
	h.supervisionWakeDispatchMu.Lock()
	if h.supervisionWakeDispatchRunning {
		h.supervisionWakeDispatchMu.Unlock()
		return true
	}
	if h.supervisionWakeDispatchStopped {
		h.supervisionWakeDispatchMu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.supervisionWakeDispatchCtx = ctx
	h.supervisionWakeDispatchCancel = cancel
	h.supervisionWakeDispatchRequests = make(map[string]apiWakeDispatchRequest)
	h.supervisionWakeDispatchOverflowRoots = make(map[string]struct{})
	h.supervisionWakeDispatchActive = make(map[string]struct{})
	h.supervisionWakeDispatchRerun = make(map[string]apiWakeDispatchRequest)
	h.supervisionWakeDispatchSignal = make(chan struct{}, 1)
	h.supervisionWakeDispatchRunning = true
	h.supervisionWakeDispatchWG.Add(1)
	h.supervisionWakeDispatchMu.Unlock()

	go func() {
		defer h.supervisionWakeDispatchWG.Done()
		h.runSupervisionWakeDispatcher(ctx)
	}()
	return true
}

// requestSupervisedWakeDrain enqueues one parent drain after a scan or
// lifecycle projection scheduled a durable wake (ExecutionSupervisor.WakeReady).
//
// Wake delivery is otherwise edge-triggered: a progress_stalled /
// execution_timed_out wake produced by a standalone scan while the parent is
// idle has no state transition to carry it, so the scheduling edge itself must
// try a delivery (2026-10-04 field gap; the CLI host fixed the same hole and
// this is its API twin). Runnable / budget gates stay inside MaybeWakeParent
// and keep the wake durable when they deny.
//
// The event publisher must not block on actor admission. A single
// lifecycle-owned dispatcher serializes attempts and coalesces duplicate edges,
// so a busy parent cannot accumulate one actor-gate waiter per child event.
func (h *Handler) requestSupervisedWakeDrain(rootScopeID, parentSessionID string) {
	h.ensureSettlementNudge()
	h.enqueueSupervisedWakeDrain(apiWakeDispatchRequest{
		rootScopeID:     rootScopeID,
		parentSessionID: parentSessionID,
	})
}

// requestPendingSupervisionWakeDrains turns the durable wake table itself into
// recovery edges. Edge notifications are still the fast path; this bounded
// reconciliation covers the cases where the edge was lost (publisher restart,
// transient admission failure, a submitting row left by a crash). It only
// enqueues, so the maintenance tick never waits for actor admission and the
// single dispatcher keeps its serialization/coalescing guarantees.
func (h *Handler) requestPendingSupervisionWakeDrains(ctx context.Context) int {
	if h == nil || h.getSupervisionStore() == nil || h.getSupervisionWakeScheduler() == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pending, err := h.getSupervisionStore().ListWakePending(ctx, supervision.WakeFilter{
		Limit: apiSupervisionWakeRecoveryLimit,
	})
	if err != nil {
		logpkg.Warnf("api supervision: durable wake recovery scan failed: %v", err)
		return 0
	}
	seen := make(map[string]struct{}, len(pending))
	enqueued := 0
	for _, wake := range pending {
		deliveryState := strings.TrimSpace(wake.DeliveryState)
		if strings.EqualFold(deliveryState, supervision.WakeDeliveryStateAccepted) && !wake.MarkerRepairRequired {
			continue
		}
		parentSessionID := strings.TrimSpace(wake.TargetParentSessionID)
		parentTeamID := strings.TrimSpace(wake.TargetParentTeamID)
		if parentSessionID == "" {
			// ResumeDispatcher admission is keyed by the parent session; a team-only
			// row has no actor to resume and stays visible in the inbox.
			continue
		}
		rootScopeID := strings.TrimSpace(wake.RootScopeID)
		if rootScopeID == "" {
			rootScopeID = parentSessionID
		}
		key := apiWakeDispatchKey(rootScopeID, parentSessionID, parentTeamID)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if h.enqueueSupervisedWakeDrain(apiWakeDispatchRequest{
			rootScopeID:     rootScopeID,
			parentSessionID: parentSessionID,
			parentTeamID:    parentTeamID,
		}) {
			enqueued++
		}
	}
	return enqueued
}

// requestSupervisedWakeDrainAndWait is reserved for startup, maintenance and
// other non-event callers that need the outcome of a dispatcher attempt. It
// never performs actor admission on the caller's stack; all work is still
// serialized by the lifecycle-owned dispatcher.
func (h *Handler) requestSupervisedWakeDrainAndWait(ctx context.Context, rootScopeID, parentSessionID string) error {
	return h.requestSupervisedWakeDrainAndWaitForTeam(ctx, rootScopeID, parentSessionID, "")
}

func (h *Handler) requestSupervisedWakeDrainAndWaitForTeam(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) error {
	if h == nil {
		return nil
	}
	if strings.TrimSpace(parentSessionID) == "" && strings.TrimSpace(parentTeamID) == "" {
		return nil
	}
	h.ensureSettlementNudge()
	if h.getSupervisionWakeScheduler() == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result := make(chan error, 1)
	if !h.enqueueSupervisedWakeDrain(apiWakeDispatchRequest{
		rootScopeID:     rootScopeID,
		parentSessionID: parentSessionID,
		parentTeamID:    parentTeamID,
		waiters:         []chan error{result},
	}) {
		return context.Canceled
	}
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Handler) enqueueSupervisedWakeDrain(request apiWakeDispatchRequest) bool {
	if h == nil {
		completeAPIWakeDispatchWaiters(request.waiters, context.Canceled)
		return false
	}
	parentSessionID := strings.TrimSpace(request.parentSessionID)
	parentTeamID := strings.TrimSpace(request.parentTeamID)
	if parentSessionID == "" && parentTeamID == "" {
		completeAPIWakeDispatchWaiters(request.waiters, nil)
		return false
	}
	rootScopeID := strings.TrimSpace(request.rootScopeID)
	if rootScopeID == "" {
		rootScopeID = parentSessionID
		if rootScopeID == "" {
			rootScopeID = parentTeamID
		}
	}
	if h.getSupervisionWakeScheduler() == nil || !h.startSupervisionWakeDispatcher() {
		completeAPIWakeDispatchWaiters(request.waiters, nil)
		return false
	}
	request.rootScopeID = rootScopeID
	request.parentSessionID = parentSessionID
	request.parentTeamID = parentTeamID
	key := apiWakeDispatchKey(rootScopeID, parentSessionID, parentTeamID)
	h.supervisionWakeDispatchMu.Lock()
	if h.supervisionWakeDispatchCtx == nil || h.supervisionWakeDispatchCtx.Err() != nil {
		h.supervisionWakeDispatchMu.Unlock()
		completeAPIWakeDispatchWaiters(request.waiters, context.Canceled)
		return false
	}
	if _, active := h.supervisionWakeDispatchActive[key]; active {
		if existing, ok := h.supervisionWakeDispatchRerun[key]; ok {
			h.supervisionWakeDispatchRerun[key] = mergeAPIWakeDispatchRequests(existing, request)
		} else {
			h.supervisionWakeDispatchRerun[key] = request
		}
		h.supervisionWakeDispatchMu.Unlock()
		return true
	}
	if existing, ok := h.supervisionWakeDispatchRequests[key]; ok {
		h.supervisionWakeDispatchRequests[key] = mergeAPIWakeDispatchRequests(existing, request)
	} else if len(h.supervisionWakeDispatchRequests) < apiSupervisedWakeDispatchQueueLimit {
		h.supervisionWakeDispatchRequests[key] = request
	} else {
		h.supervisionWakeDispatchOverflowRoots[rootScopeID] = struct{}{}
		// The in-memory queue is only a coalescing hint; durable wake rows are
		// recovered by the overflow scan. A synchronous maintenance waiter,
		// however, needs a completion edge for this exact target.
		if len(request.waiters) > 0 {
			h.supervisionWakeDispatchRequests[key] = request
		}
	}
	signal := h.supervisionWakeDispatchSignal
	h.supervisionWakeDispatchMu.Unlock()
	if signal != nil {
		select {
		case signal <- struct{}{}:
		default:
		}
	}
	return true
}

func (h *Handler) requestSupervisionTurnEndWakeDrain(rootScopeID, parentSessionID string) {
	h.enqueueSupervisedWakeDrain(apiWakeDispatchRequest{
		rootScopeID:        rootScopeID,
		parentSessionID:    parentSessionID,
		checkTurnEndPolicy: true,
	})
}

func mergeAPIWakeDispatchRequests(existing, incoming apiWakeDispatchRequest) apiWakeDispatchRequest {
	// An explicit lifecycle trigger is stronger than the turn-end policy filter,
	// which is intended only for progress/self-check wakes.
	existing.checkTurnEndPolicy = existing.checkTurnEndPolicy && incoming.checkTurnEndPolicy
	if len(incoming.waiters) > 0 {
		existing.waiters = append(existing.waiters, incoming.waiters...)
	}
	return existing
}

func completeAPIWakeDispatchWaiters(waiters []chan error, err error) {
	for _, waiter := range waiters {
		if waiter == nil {
			continue
		}
		select {
		case waiter <- err:
		default:
			// Buffered result channels let a canceled caller leave without
			// blocking dispatcher shutdown or the next parent admission.
		}
	}
}

func (h *Handler) runSupervisionWakeDispatcher(ctx context.Context) {
	if h == nil {
		return
	}
	defer func() {
		h.supervisionWakeDispatchMu.Lock()
		h.supervisionWakeDispatchRunning = false
		h.supervisionWakeDispatchMu.Unlock()
		h.failQueuedAPIWakeDispatchWaiters(ctx.Err())
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.supervisionWakeDispatchSignal:
		}
		h.supervisionWakeDispatchMu.Lock()
		requests := make([]apiWakeDispatchRequest, 0, len(h.supervisionWakeDispatchRequests))
		for key, request := range h.supervisionWakeDispatchRequests {
			requests = append(requests, request)
			delete(h.supervisionWakeDispatchRequests, key)
		}
		overflowRoots := make([]string, 0, len(h.supervisionWakeDispatchOverflowRoots))
		for rootScopeID := range h.supervisionWakeDispatchOverflowRoots {
			overflowRoots = append(overflowRoots, rootScopeID)
			delete(h.supervisionWakeDispatchOverflowRoots, rootScopeID)
		}
		h.supervisionWakeDispatchMu.Unlock()
		for _, rootScopeID := range overflowRoots {
			requests = append(requests, h.pendingSupervisionWakeTargets(ctx, rootScopeID)...)
		}
		requests = dedupeAPIWakeDispatchRequests(requests)
		for _, request := range requests {
			key := apiWakeDispatchKey(request.rootScopeID, request.parentSessionID, request.parentTeamID)
			h.supervisionWakeDispatchMu.Lock()
			if _, active := h.supervisionWakeDispatchActive[key]; active {
				if existing, ok := h.supervisionWakeDispatchRerun[key]; ok {
					h.supervisionWakeDispatchRerun[key] = mergeAPIWakeDispatchRequests(existing, request)
				} else {
					h.supervisionWakeDispatchRerun[key] = request
				}
				h.supervisionWakeDispatchMu.Unlock()
				continue
			}
			h.supervisionWakeDispatchActive[key] = struct{}{}
			h.supervisionWakeDispatchMu.Unlock()
			err := h.runSupervisionWakeDispatchAttempt(ctx, request)
			h.finishAPIWakeDispatch(key, request.waiters, err, ctx.Err())
		}
	}
}

func (h *Handler) failQueuedAPIWakeDispatchWaiters(err error) {
	if h == nil {
		return
	}
	if err == nil {
		err = context.Canceled
	}
	h.supervisionWakeDispatchMu.Lock()
	var waiters []chan error
	for key, request := range h.supervisionWakeDispatchRequests {
		waiters = append(waiters, request.waiters...)
		delete(h.supervisionWakeDispatchRequests, key)
	}
	for key, request := range h.supervisionWakeDispatchRerun {
		waiters = append(waiters, request.waiters...)
		delete(h.supervisionWakeDispatchRerun, key)
	}
	h.supervisionWakeDispatchMu.Unlock()
	completeAPIWakeDispatchWaiters(waiters, err)
}

func (h *Handler) finishAPIWakeDispatch(key string, waiters []chan error, err error, stopped error) {
	if h == nil {
		return
	}
	h.supervisionWakeDispatchMu.Lock()
	delete(h.supervisionWakeDispatchActive, key)
	rerun, hasRerun := h.supervisionWakeDispatchRerun[key]
	if hasRerun {
		delete(h.supervisionWakeDispatchRerun, key)
		if stopped == nil {
			if queued, exists := h.supervisionWakeDispatchRequests[key]; exists {
				h.supervisionWakeDispatchRequests[key] = mergeAPIWakeDispatchRequests(queued, rerun)
			} else {
				h.supervisionWakeDispatchRequests[key] = rerun
			}
		} else {
			hasRerun = false
		}
	}
	signal := h.supervisionWakeDispatchSignal
	h.supervisionWakeDispatchMu.Unlock()
	completeAPIWakeDispatchWaiters(waiters, err)
	if stopped != nil && len(rerun.waiters) > 0 {
		completeAPIWakeDispatchWaiters(rerun.waiters, stopped)
	}
	if hasRerun && signal != nil {
		select {
		case signal <- struct{}{}:
		default:
		}
	}
}

func (h *Handler) pendingSupervisionWakeTargets(ctx context.Context, rootScopeID string) []apiWakeDispatchRequest {
	store := h.getSupervisionStore()
	if store == nil {
		return nil
	}
	pending, err := store.ListWakePending(ctx, supervision.WakeFilter{RootScopeID: strings.TrimSpace(rootScopeID)})
	if err != nil {
		logpkg.Warnf("api supervision: wake overflow scan failed (root=%s): %v", rootScopeID, err)
		return nil
	}
	targets := make([]apiWakeDispatchRequest, 0, len(pending))
	for _, wake := range pending {
		parentSessionID := strings.TrimSpace(wake.TargetParentSessionID)
		if parentSessionID == "" {
			continue
		}
		targets = append(targets, apiWakeDispatchRequest{
			rootScopeID:     strings.TrimSpace(wake.RootScopeID),
			parentSessionID: parentSessionID,
			parentTeamID:    strings.TrimSpace(wake.TargetParentTeamID),
		})
	}
	return targets
}

func dedupeAPIWakeDispatchRequests(requests []apiWakeDispatchRequest) []apiWakeDispatchRequest {
	if len(requests) < 2 {
		return requests
	}
	seen := make(map[string]struct{}, len(requests))
	result := make([]apiWakeDispatchRequest, 0, len(requests))
	for _, request := range requests {
		key := apiWakeDispatchKey(request.rootScopeID, request.parentSessionID, request.parentTeamID)
		if _, exists := seen[key]; exists {
			for index := range result {
				if apiWakeDispatchKey(result[index].rootScopeID, result[index].parentSessionID, result[index].parentTeamID) == key {
					result[index] = mergeAPIWakeDispatchRequests(result[index], request)
					break
				}
			}
			continue
		}
		seen[key] = struct{}{}
		result = append(result, request)
	}
	return result
}

func (h *Handler) runSupervisionWakeDispatchAttempt(parent context.Context, request apiWakeDispatchRequest) error {
	ctx, cancel := context.WithTimeout(parent, apiSupervisedWakeDrainTimeout)
	defer cancel()
	if request.checkTurnEndPolicy {
		if h.sessionManager == nil {
			return nil
		}
		session, err := h.sessionManager.Get(ctx, request.parentSessionID)
		if err != nil || session == nil {
			if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				logpkg.Warnf("api supervision: turn-end session lookup failed (parent=%s): %v", request.parentSessionID, err)
			}
			return err
		}
		request.rootScopeID = apiAgentRootSessionID(session, request.parentSessionID)
		// 2026-09-30 现场修正（与 CLI 宿主同构）：子代理终态类 wake 不再受
		// turn_end_check 约束；开关仍只约束 progress 类自检。
		if !h.apiTurnEndWakeDrainAllowed(ctx, request.rootScopeID, request.parentSessionID) {
			return nil
		}
	}
	if request.rootScopeID == "" {
		request.rootScopeID = request.parentSessionID
		if request.rootScopeID == "" {
			request.rootScopeID = request.parentTeamID
		}
	}
	err := h.drainSupervisedParentWakeForTeam(ctx, request.rootScopeID, request.parentSessionID, request.parentTeamID)
	if err != nil && !errors.Is(err, supervision.ErrWakeParentBusy) && !errors.Is(err, supervision.ErrWakeRateLimited) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		logpkg.Warnf("api supervision: wake dispatch failed (parent=%s root=%s): %v", request.parentSessionID, request.rootScopeID, err)
	}
	return err
}

// CloseSupervisionWakeDispatcher stops the serialized wake admission worker.
// It is safe to call before CloseSessionHub; canceling the bounded attempt
// prevents shutdown from waiting behind a foreground actor gate.
func (h *Handler) CloseSupervisionWakeDispatcher() {
	if h == nil {
		return
	}
	h.supervisionWakeDispatchMu.Lock()
	if h.supervisionWakeDispatchStopped {
		h.supervisionWakeDispatchMu.Unlock()
		h.supervisionWakeDispatchWG.Wait()
		return
	}
	h.supervisionWakeDispatchStopped = true
	cancel := h.supervisionWakeDispatchCancel
	h.supervisionWakeDispatchMu.Unlock()
	if cancel != nil {
		cancel()
	}
	h.supervisionWakeDispatchWG.Wait()
}
