package commands

import (
	"context"
	"errors"
	"strings"
	"time"

	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

const (
	localWakeDispatchQueueLimit     = 512
	localWakeDispatchAttemptTimeout = 30 * time.Second
)

type localWakeDispatchRequest struct {
	rootScopeID        string
	parentSessionID    string
	parentTeamID       string
	checkTurnEndPolicy bool
	waiters            []chan error
}

func localWakeDispatchKey(rootScopeID, parentSessionID, parentTeamID string) string {
	return strings.TrimSpace(rootScopeID) + "\x00" + strings.TrimSpace(parentSessionID) + "\x00" + strings.TrimSpace(parentTeamID)
}

// startLocalSupervisionWakeDispatcher starts one lifecycle-owned dispatcher.
// The durable supervision wake table is the source of truth; this in-memory
// queue only coalesces edge notifications and never carries the child result.
func (h *localChatRuntimeHost) startLocalSupervisionWakeDispatcher() bool {
	if h == nil {
		return false
	}
	h.wakeDispatchMu.Lock()
	if h.wakeDispatchRunning {
		h.wakeDispatchMu.Unlock()
		return true
	}
	if h.wakeDispatchStopped {
		h.wakeDispatchMu.Unlock()
		return false
	}
	parentCtx := h.lifecycleCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)
	h.wakeDispatchCancel = cancel
	h.wakeDispatchCtx = ctx
	h.wakeDispatchRequests = make(map[string]localWakeDispatchRequest)
	h.wakeDispatchActive = make(map[string]struct{})
	h.wakeDispatchRerun = make(map[string]localWakeDispatchRequest)
	h.wakeDispatchOverflowRoots = make(map[string]struct{})
	h.wakeDispatchSignal = make(chan struct{}, 1)
	h.wakeDispatchRunning = true
	h.asyncWG.Add(1)
	h.wakeDispatchMu.Unlock()

	go func() {
		defer h.asyncWG.Done()
		h.runLocalSupervisionWakeDispatcher(ctx)
	}()
	return true
}

// requestSupervisedWakeDrain is deliberately non-blocking. It is safe to call
// from EventBus subscribers and projection callbacks that are on an actor's
// terminal stack. The actual drain always runs outside the publisher.
func (h *localChatRuntimeHost) requestSupervisedWakeDrain(rootScopeID, parentSessionID string) {
	h.requestSupervisedWakeDrainForTeam(rootScopeID, parentSessionID, "")
}

func (h *localChatRuntimeHost) requestSupervisedWakeDrainForTeam(rootScopeID, parentSessionID, parentTeamID string) {
	h.enqueueSupervisedWakeDrain(localWakeDispatchRequest{
		rootScopeID:     rootScopeID,
		parentSessionID: parentSessionID,
		parentTeamID:    parentTeamID,
	})
}

// requestSupervisedWakeDrainAndWait is for startup/maintenance code that runs
// outside an actor and needs the result of this attempt. It still routes
// through the independent dispatcher; synchronous event and actor callbacks
// must use requestSupervisedWakeDrain instead.
func (h *localChatRuntimeHost) requestSupervisedWakeDrainAndWait(ctx context.Context, rootScopeID, parentSessionID string) error {
	return h.requestSupervisedWakeDrainAndWaitForTeam(ctx, rootScopeID, parentSessionID, "")
}

func (h *localChatRuntimeHost) requestSupervisedWakeDrainAndWaitForTeam(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result := make(chan error, 1)
	if !h.enqueueSupervisedWakeDrain(localWakeDispatchRequest{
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

func (h *localChatRuntimeHost) requestTurnEndWakeDrain(rootScopeID, parentSessionID string) {
	h.enqueueSupervisedWakeDrain(localWakeDispatchRequest{
		rootScopeID:        rootScopeID,
		parentSessionID:    parentSessionID,
		checkTurnEndPolicy: true,
	})
}

func (h *localChatRuntimeHost) enqueueSupervisedWakeDrain(request localWakeDispatchRequest) bool {
	if h == nil {
		completeLocalWakeDispatchWaiters(request.waiters, context.Canceled)
		return false
	}
	request.rootScopeID = strings.TrimSpace(request.rootScopeID)
	request.parentSessionID = strings.TrimSpace(request.parentSessionID)
	request.parentTeamID = strings.TrimSpace(request.parentTeamID)
	if request.parentSessionID == "" {
		completeLocalWakeDispatchWaiters(request.waiters, nil)
		return false
	}
	if request.rootScopeID == "" {
		request.rootScopeID = request.parentSessionID
	}
	if !h.startLocalSupervisionWakeDispatcher() {
		completeLocalWakeDispatchWaiters(request.waiters, context.Canceled)
		return false
	}
	key := localWakeDispatchKey(request.rootScopeID, request.parentSessionID, request.parentTeamID)

	h.wakeDispatchMu.Lock()
	if h.wakeDispatchCtx == nil || h.wakeDispatchCtx.Err() != nil {
		err := context.Canceled
		if h.wakeDispatchCtx != nil {
			err = h.wakeDispatchCtx.Err()
		}
		h.wakeDispatchMu.Unlock()
		completeLocalWakeDispatchWaiters(request.waiters, err)
		return false
	}
	if _, active := h.wakeDispatchActive[key]; active {
		if existing, ok := h.wakeDispatchRerun[key]; ok {
			h.wakeDispatchRerun[key] = mergeLocalWakeDispatchRequests(existing, request)
		} else {
			h.wakeDispatchRerun[key] = request
		}
		h.wakeDispatchMu.Unlock()
		return true
	}
	if existing, ok := h.wakeDispatchRequests[key]; ok {
		// An explicit lifecycle trigger is stronger than the turn-end policy
		// filter (which only governs progress/self-check wakes).
		h.wakeDispatchRequests[key] = mergeLocalWakeDispatchRequests(existing, request)
	} else if len(h.wakeDispatchRequests) < localWakeDispatchQueueLimit {
		h.wakeDispatchRequests[key] = request
	} else {
		// Requests are merely edges: all wake identity and payload remains in
		// the durable queue. Remember the root for a complete pending-target
		// scan rather than growing memory or dropping the underlying work.
		h.wakeDispatchOverflowRoots[request.rootScopeID] = struct{}{}
		// A waiter needs a completion edge for this exact target; keep that
		// bounded maintenance request in the regular queue.
		if len(request.waiters) > 0 {
			h.wakeDispatchRequests[key] = request
		}
	}
	signal := h.wakeDispatchSignal
	h.wakeDispatchMu.Unlock()
	if signal != nil {
		select {
		case signal <- struct{}{}:
		default:
			// A queued signal already represents all coalesced pending roots.
		}
	}
	return true
}

func mergeLocalWakeDispatchRequests(existing, incoming localWakeDispatchRequest) localWakeDispatchRequest {
	existing.checkTurnEndPolicy = existing.checkTurnEndPolicy && incoming.checkTurnEndPolicy
	if len(incoming.waiters) > 0 {
		existing.waiters = append(existing.waiters, incoming.waiters...)
	}
	return existing
}

func completeLocalWakeDispatchWaiters(waiters []chan error, err error) {
	for _, waiter := range waiters {
		if waiter == nil {
			continue
		}
		select {
		case waiter <- err:
		default:
			// Waiters use buffered channels, so a canceled caller cannot block
			// the dispatcher while it publishes the final attempt result.
		}
	}
}

func (h *localChatRuntimeHost) runLocalSupervisionWakeDispatcher(ctx context.Context) {
	if h == nil {
		return
	}
	defer h.failQueuedLocalWakeDispatchWaiters(ctx.Err())
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.wakeDispatchSignal:
		}

		requests, overflowRoots := h.takeLocalWakeDispatchBatch()
		for _, rootScopeID := range overflowRoots {
			requests = append(requests, h.localPendingWakeTargets(ctx, rootScopeID)...)
		}
		requests = dedupeLocalWakeDispatchRequests(requests)

		for _, request := range requests {
			key := localWakeDispatchKey(request.rootScopeID, request.parentSessionID, request.parentTeamID)
			h.wakeDispatchMu.Lock()
			if _, active := h.wakeDispatchActive[key]; active {
				if existing, ok := h.wakeDispatchRerun[key]; ok {
					h.wakeDispatchRerun[key] = mergeLocalWakeDispatchRequests(existing, request)
				} else {
					h.wakeDispatchRerun[key] = request
				}
				h.wakeDispatchMu.Unlock()
				continue
			}
			h.wakeDispatchActive[key] = struct{}{}
			h.wakeDispatchMu.Unlock()
			// Keep the durable-drain worker independent from the actor/event
			// publisher, but process one admission attempt at a time. A blocked
			// parent cannot fan out an unbounded set of gate waiters; the durable
			// rows remain pending and the next runnable edge retries them.
			err := h.runLocalWakeDispatchAttempt(ctx, request)
			h.finishLocalWakeDispatch(key, request.waiters, err, ctx.Err())
		}
	}
}

func (h *localChatRuntimeHost) failQueuedLocalWakeDispatchWaiters(err error) {
	if h == nil {
		return
	}
	if err == nil {
		err = context.Canceled
	}
	h.wakeDispatchMu.Lock()
	var waiters []chan error
	for key, request := range h.wakeDispatchRequests {
		waiters = append(waiters, request.waiters...)
		delete(h.wakeDispatchRequests, key)
	}
	for key, request := range h.wakeDispatchRerun {
		waiters = append(waiters, request.waiters...)
		delete(h.wakeDispatchRerun, key)
	}
	h.wakeDispatchMu.Unlock()
	completeLocalWakeDispatchWaiters(waiters, err)
}

func (h *localChatRuntimeHost) takeLocalWakeDispatchBatch() ([]localWakeDispatchRequest, []string) {
	h.wakeDispatchMu.Lock()
	defer h.wakeDispatchMu.Unlock()
	requests := make([]localWakeDispatchRequest, 0, len(h.wakeDispatchRequests))
	for _, request := range h.wakeDispatchRequests {
		requests = append(requests, request)
	}
	h.wakeDispatchRequests = make(map[string]localWakeDispatchRequest)
	roots := make([]string, 0, len(h.wakeDispatchOverflowRoots))
	for rootScopeID := range h.wakeDispatchOverflowRoots {
		roots = append(roots, rootScopeID)
	}
	h.wakeDispatchOverflowRoots = make(map[string]struct{})
	return requests, roots
}

func (h *localChatRuntimeHost) localPendingWakeTargets(ctx context.Context, rootScopeID string) []localWakeDispatchRequest {
	if h == nil || h.Supervision == nil || h.Supervision.Store == nil {
		return nil
	}
	pending, err := h.Supervision.Store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID: strings.TrimSpace(rootScopeID),
	})
	if err != nil {
		logpkg.Warnf("supervision: durable wake target scan failed (root=%s): %v", rootScopeID, err)
		return nil
	}
	targets := make([]localWakeDispatchRequest, 0, len(pending))
	for _, wake := range pending {
		parentSessionID := strings.TrimSpace(wake.TargetParentSessionID)
		if parentSessionID == "" {
			continue
		}
		targets = append(targets, localWakeDispatchRequest{
			rootScopeID:     strings.TrimSpace(wake.RootScopeID),
			parentSessionID: parentSessionID,
			parentTeamID:    strings.TrimSpace(wake.TargetParentTeamID),
		})
	}
	return targets
}

func dedupeLocalWakeDispatchRequests(requests []localWakeDispatchRequest) []localWakeDispatchRequest {
	if len(requests) < 2 {
		return requests
	}
	seen := make(map[string]struct{}, len(requests))
	result := make([]localWakeDispatchRequest, 0, len(requests))
	for _, request := range requests {
		key := localWakeDispatchKey(request.rootScopeID, request.parentSessionID, request.parentTeamID)
		if _, ok := seen[key]; ok {
			for index := range result {
				if localWakeDispatchKey(result[index].rootScopeID, result[index].parentSessionID, result[index].parentTeamID) == key {
					result[index] = mergeLocalWakeDispatchRequests(result[index], request)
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

func (h *localChatRuntimeHost) runLocalWakeDispatchAttempt(parent context.Context, request localWakeDispatchRequest) error {
	if h == nil || h.supervisionWake == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, localWakeDispatchAttemptTimeout)
	defer cancel()
	if request.checkTurnEndPolicy && !h.turnEndWakeDrainAllowed(ctx, request.rootScopeID) {
		return nil
	}
	err := h.wakeSupervisedParentForTeam(ctx, request.parentSessionID, request.parentTeamID, request.rootScopeID)
	if err != nil && !errors.Is(err, supervision.ErrWakeParentBusy) && !errors.Is(err, supervision.ErrWakeRateLimited) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		logpkg.Warnf("supervision: wake dispatch failed (parent=%s root=%s): %v", request.parentSessionID, request.rootScopeID, err)
	}
	return err
}

func (h *localChatRuntimeHost) finishLocalWakeDispatch(key string, waiters []chan error, err error, stopped error) {
	if h == nil {
		return
	}
	h.wakeDispatchMu.Lock()
	delete(h.wakeDispatchActive, key)
	request, rerun := h.wakeDispatchRerun[key]
	if rerun {
		delete(h.wakeDispatchRerun, key)
		if stopped == nil {
			h.wakeDispatchRequests[key] = request
		} else {
			rerun = false
		}
	}
	signal := h.wakeDispatchSignal
	h.wakeDispatchMu.Unlock()
	completeLocalWakeDispatchWaiters(waiters, err)
	if stopped != nil && request.waiters != nil {
		completeLocalWakeDispatchWaiters(request.waiters, stopped)
	}
	if rerun && signal != nil {
		select {
		case signal <- struct{}{}:
		default:
		}
	}
}

func (h *localChatRuntimeHost) stopLocalSupervisionWakeDispatcher() {
	if h == nil {
		return
	}
	h.wakeDispatchMu.Lock()
	h.wakeDispatchStopped = true
	cancel := h.wakeDispatchCancel
	h.wakeDispatchMu.Unlock()
	if cancel != nil {
		cancel()
	}
}
