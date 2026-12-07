package runtimeapi

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// projectAPIStandaloneScanWake 复刻监督器扫描侧的产物：critical + action_required
// 的生命周期通知会在控制面排一条 durable wake（与 CLI 测试 projectScanWake 同形）。
func projectAPIStandaloneScanWake(t *testing.T, handler *Handler) {
	t.Helper()
	_, err := supervision.ProjectLifecycle(context.Background(), handler.getSupervisionStore(), handler.getSupervisionWakeScheduler(), supervision.LifecycleProjection{
		RootScopeID:           apiProgressCheckParentSession,
		TargetParentSessionID: apiProgressCheckParentSession,
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "run-stalled-api-wake-ready",
		EventType:             "progress_stalled",
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionStalled,
		Reason:                "scan produced a stalled lifecycle wake",
	})
	require.NoError(t, err)
}

// TestAPIExecutionSupervisorWiresWakeReadyDrain pins the API half of the
// 2026-10-04 parity fix: the lazily built execution supervisor must carry the
// scan-edge hook, and the hook must drain a scan-produced wake to an idle
// parent asynchronously (the scan loop must never block on delivery).
func TestAPIExecutionSupervisorWiresWakeReadyDrain(t *testing.T) {
	handler, _ := newAPIProgressCheckFixture(t, "api-wake-ready-drain", subagentbatch.BatchRunning)
	supervisor := handler.getExecutionSupervisor()
	require.NotNil(t, supervisor, "a configured supervision store must yield the watchdog")
	t.Cleanup(handler.stopExecutionSupervisor)
	require.NotNil(t, supervisor.WakeReady,
		"without the hook a scan wake for an idle parent has no drain edge (CLI parity)")

	// 投递在异步 goroutine 里发生：夹具的普通 int 计数会有数据竞争，换成原子计数。
	var deliveries int32
	handler.supervisionWakeMu.Lock()
	handler.supervisionWake.Deliver = func(context.Context, string, string, *supervision.Digest, []string) error {
		atomic.AddInt32(&deliveries, 1)
		return nil
	}
	handler.supervisionWakeMu.Unlock()

	projectAPIStandaloneScanWake(t, handler)
	supervisor.WakeReady(context.Background(), apiProgressCheckParentSession, apiProgressCheckParentSession, "")

	require.Eventually(t, func() bool { return atomic.LoadInt32(&deliveries) == 1 }, 5*time.Second, 10*time.Millisecond,
		"the scan wake must be delivered through the normal wake path")
	requireNoPendingAPIWake(t, handler, apiProgressCheckParentSession, "the delivered scan wake is claimed")
}

// TestAPIRequestSupervisedWakeDrainGuards keeps the hook body fail-quiet: a nil
// host or a blank parent identity never touches the control plane.
func TestAPIRequestSupervisedWakeDrainGuards(t *testing.T) {
	var nilHandler *Handler
	nilHandler.requestSupervisedWakeDrain("scope", "parent") // nil receiver: no panic

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.requestSupervisedWakeDrain("scope", "   ")            // blank parent: strict no-op
	handler.requestSupervisedWakeDrain("scope", "parent-unwired") // unwired control plane: background drain no-ops
}

func TestAPIWakeDispatcherWaiterSharesQueuedAttempt(t *testing.T) {
	handler, store, scheduler := newAPIWakeTestHandler(t, "api-wake-dispatch-waiter")
	ctx := context.Background()
	_, err := supervision.ProjectLifecycle(ctx, store, scheduler, supervision.LifecycleProjection{
		RootScopeID:           "wake-dispatch-root",
		TargetParentSessionID: "wake-dispatch-parent",
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "wake-dispatch-child",
		EventType:             supervision.WakeReasonLifecycleFailed,
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionTerminated,
		Reason:                "child failed",
	})
	require.NoError(t, err)

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var deliveries atomic.Int32
	handler.supervisionWake = &supervision.ResumeDispatcher{
		Wakes:    scheduler,
		Runnable: func(context.Context, string, string, string) bool { return true },
		Deliver: func(ctx context.Context, _, _ string, _ *supervision.Digest, _ []string) error {
			if deliveries.Add(1) == 1 {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		},
	}

	handler.requestSupervisedWakeDrain("wake-dispatch-root", "wake-dispatch-parent")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("dispatcher did not enter the initial delivery attempt")
	}

	result := make(chan error, 1)
	go func() {
		result <- handler.requestSupervisedWakeDrainAndWait(
			context.Background(), "wake-dispatch-root", "wake-dispatch-parent")
	}()

	key := apiWakeDispatchKey("wake-dispatch-root", "wake-dispatch-parent", "")
	require.Eventually(t, func() bool {
		handler.supervisionWakeDispatchMu.Lock()
		defer handler.supervisionWakeDispatchMu.Unlock()
		request, ok := handler.supervisionWakeDispatchRerun[key]
		return ok && len(request.waiters) == 1
	}, 3*time.Second, 5*time.Millisecond, "waiter must join the active key's coalesced rerun")
	select {
	case err := <-result:
		t.Fatalf("waiter completed before the dispatcher attempt was released: %v", err)
	default:
	}
	close(release)

	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("dispatcher did not complete the coalesced waiter")
	}
	require.EqualValues(t, 1, deliveries.Load(), "the durable wake must be delivered once")
	pending, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           "wake-dispatch-root",
		TargetParentSessionID: "wake-dispatch-parent",
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	require.Empty(t, pending)
}

func TestAPIWakeDispatcherShutdownCompletesQueuedWaiters(t *testing.T) {
	handler, store, scheduler := newAPIWakeTestHandler(t, "api-wake-dispatch-shutdown")
	ctx := context.Background()
	_, err := supervision.ProjectLifecycle(ctx, store, scheduler, supervision.LifecycleProjection{
		RootScopeID:           "wake-shutdown-root",
		TargetParentSessionID: "wake-shutdown-parent",
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "wake-shutdown-child",
		EventType:             supervision.WakeReasonLifecycleFailed,
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionTerminated,
		Reason:                "child failed",
	})
	require.NoError(t, err)

	entered := make(chan struct{}, 1)
	handler.supervisionWake = &supervision.ResumeDispatcher{
		Wakes:    scheduler,
		Runnable: func(context.Context, string, string, string) bool { return true },
		Deliver: func(ctx context.Context, _, _ string, _ *supervision.Digest, _ []string) error {
			entered <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
	}
	handler.requestSupervisedWakeDrain("wake-shutdown-root", "wake-shutdown-parent")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("dispatcher did not enter the shutdown test delivery")
	}

	result := make(chan error, 1)
	go func() {
		result <- handler.requestSupervisedWakeDrainAndWait(
			context.Background(), "wake-shutdown-root", "wake-shutdown-parent")
	}()
	key := apiWakeDispatchKey("wake-shutdown-root", "wake-shutdown-parent", "")
	require.Eventually(t, func() bool {
		handler.supervisionWakeDispatchMu.Lock()
		defer handler.supervisionWakeDispatchMu.Unlock()
		request, ok := handler.supervisionWakeDispatchRerun[key]
		return ok && len(request.waiters) == 1
	}, 3*time.Second, 5*time.Millisecond, "waiter must be registered before shutdown")

	handler.CloseSupervisionWakeDispatcher()
	select {
	case err := <-result:
		require.True(t, errors.Is(err, context.Canceled), "shutdown must complete waiter with cancellation, got %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("dispatcher shutdown left a waiter blocked")
	}
	pending, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           "wake-shutdown-root",
		TargetParentSessionID: "wake-shutdown-parent",
	})
	require.NoError(t, err)
	require.NotEmpty(t, pending, "canceled/ambiguous delivery must remain durable for recovery")
}
