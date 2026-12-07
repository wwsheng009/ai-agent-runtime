package commands

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimeserver "github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// newResumeDispatcherTestHost builds a minimal localChatRuntimeHost wired with a
// durable supervision store and a wake consumer whose Deliver records calls.
func newResumeDispatcherTestHost(t *testing.T, name string) (*localChatRuntimeHost, *supervision.SQLiteSupervisionStore, *syncWaitDeliveries) {
	t.Helper()
	return newResumeDispatcherTestHostWithConfig(t, name, supervision.WakeSchedulerConfig{})
}

// newResumeDispatcherTestHostWithConfig is the same harness with explicit wake
// scheduler tuning. The turn-end self-check (plan P1-6 方案 4) needs a
// one-unit class budget plus its own allowance to be observable.
func newResumeDispatcherTestHostWithConfig(t *testing.T, name string, schedulerConfig supervision.WakeSchedulerConfig) (*localChatRuntimeHost, *supervision.SQLiteSupervisionStore, *syncWaitDeliveries) {
	t.Helper()
	// 2026-09-22 手动核查调整（docs/plan/supervision-manual-audit-plan-20260922.md）：
	// turn 结束自动 drain 现在默认关闭，本夹具显式打开
	// （supervision.turn_end_check=true）以覆盖灰度回退语义；默认关闭的对照见
	// TestLocalHostTurnEndCheck_DefaultOffKeepsWakePending。
	return newResumeDispatcherTestHostWithTurnEndCheck(t, name, schedulerConfig, true)
}

// newResumeDispatcherTestHostWithTurnEndCheck additionally controls the
// supervision.turn_end_check fallback switch: true restores the historical
// turn-end auto drain (2026-09-16 §6.5 规则 2), false keeps the manual audit
// default where a pending wake stays durable until the next natural turn
// preflight or an explicit /supervision wake --deliver.
func newResumeDispatcherTestHostWithTurnEndCheck(t *testing.T, name string, schedulerConfig supervision.WakeSchedulerConfig, turnEndCheck bool) (*localChatRuntimeHost, *supervision.SQLiteSupervisionStore, *syncWaitDeliveries) {
	t.Helper()
	store, err := supervision.NewSQLiteSupervisionStore(&supervision.StoreConfig{
		DSN: "file:" + name + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	scheduler := supervision.NewWakeScheduler(store, schedulerConfig)
	deliveries := &syncWaitDeliveries{}
	turnEnd := turnEndCheck

	var host *localChatRuntimeHost
	host = &localChatRuntimeHost{
		EventBus: runtimeevents.NewBusWithRetention(16),
		BaseSession: &ChatSession{
			RuntimeSession: &runtimechat.Session{ID: "root-session"},
		},
		RuntimeStore:      runtimechat.NewInMemoryRuntimeStore(16),
		supervisionConfig: supervision.Config{TurnEndCheck: &turnEnd},
		supervisionWake: &supervision.ResumeDispatcher{
			Wakes: scheduler,
			Runnable: func(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) bool {
				if host == nil || host.RuntimeStore == nil {
					return false
				}
				state, err := host.RuntimeStore.LoadState(ctx, parentSessionID)
				if err != nil || state == nil {
					return false
				}
				return !state.Summary().Busy()
			},
			Deliver: func(ctx context.Context, parentSessionID, rootScopeID string, digest *supervision.Digest, wakeIDs []string) error {
				deliveries.record(parentSessionID, digest, wakeIDs)
				return nil
			},
		},
	}
	// 控制面（projector 与 turn-end 判定读 host.Supervision.Store/Wakes）。
	host.Supervision = &runtimeserver.SupervisionControlPlane{Store: store, Wakes: scheduler}
	// Settlement no longer travels as a transient wake: the runnable
	// transition nudges the parked row and delivers through the injector.
	host.supervisionWake.DeliverResume = func(ctx context.Context, parentSessionID, rootScopeID string, digest *supervision.Digest, wakeIDs []string, resume *supervision.ResumeContext) error {
		deliveries.record(parentSessionID, digest, wakeIDs)
		return nil
	}
	host.supervisionWake.NudgeSettlement = func(ctx context.Context, parentSessionID, rootScopeID string) (bool, error) {
		if host.SubagentBatches == nil {
			return false, nil
		}
		pending, pendingErr := store.ListWakePending(ctx, supervision.WakeFilter{
			TargetParentSessionID: parentSessionID, UnclaimedOnly: true,
		})
		if pendingErr != nil || len(pending) > 0 {
			return false, pendingErr
		}
		nudged, err := supervision.NudgeSession(ctx, supervision.TurnResumeHost{
			Batches:     host.SubagentBatches,
			Resolvers:   host.obligationResolvers(),
			RootScopeID: rootScopeID,
			InjectResume: func(_ context.Context, delivery supervision.ResumeDelivery) error {
				deliveries.record(delivery.Record.SessionID, nil, nil)
				return nil
			},
			Runnable: host.supervisionWake.Runnable,
		}, parentSessionID)
		return nudged > 0, err
	}
	host.bindSupervisionResumeDispatcher()
	t.Cleanup(host.Close)
	return host, store, deliveries
}

// TestLocalHostTurnEndCheck_TerminalWakeDrainsWithoutOptIn pins the 2026-09-30
// fix: with supervision.turn_end_check unset/false the turn-end consumer still
// drains **non-progress** wakes (child terminal / approval / failure / settled
// obligation). Without this, an interactive parent that has no natural turn
// would never be woken when a child agent ends (真机 W6 现场：子代理结束而父会话
// 永久 idle)。开关仍然约束 progress 类自检，opt-in 语义不变。
type syncWaitDeliveries struct {
	mu     sync.Mutex
	calls  int
	parent string
	ch     chan struct{}
}

func (d *syncWaitDeliveries) record(parentSessionID string, digest *supervision.Digest, wakeIDs []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	d.parent = parentSessionID
	if d.ch == nil {
		d.ch = make(chan struct{}, 1)
	}
	select {
	case d.ch <- struct{}{}:
	default:
	}
}

func (d *syncWaitDeliveries) wait(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		d.mu.Lock()
		ch := d.ch
		d.mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
				return
			case <-ticker.C:
			case <-deadline.C:
				t.Fatalf("timed out waiting for wake delivery")
			}
			continue
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for wake delivery")
		}
	}
}

func (d *syncWaitDeliveries) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func (d *syncWaitDeliveries) lastParent() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.parent
}

// scheduleCriticalWake writes one critical lifecycle notification plus its
// durable wake for the root parent.
func scheduleCriticalWake(t *testing.T, store *supervision.SQLiteSupervisionStore, scheduler *supervision.WakeScheduler) {
	t.Helper()
	_, err := supervision.ProjectLifecycle(context.Background(), store, scheduler, supervision.LifecycleProjection{
		RootScopeID:           "root-session",
		TargetParentSessionID: "root-session",
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "child-1",
		EventType:             "exception",
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionBlocked,
	})
	require.NoError(t, err)
}

// TestLocalHostResumeDispatcher_ParentTurnEndDrainsWake verifies the P2 closure
// on the aicli host: wakes accumulated while the parent was busy are drained
// and delivered as a parent turn as soon as the parent session ends a turn.
func projectCriticalWake(t *testing.T, store *supervision.SQLiteSupervisionStore, scheduler *supervision.WakeScheduler, subjectID string) {
	t.Helper()
	_, err := supervision.ProjectLifecycle(context.Background(), store, scheduler, supervision.LifecycleProjection{
		RootScopeID:           "root-session",
		TargetParentSessionID: "root-session",
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             subjectID,
		EventType:             "exception",
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionBlocked,
	})
	require.NoError(t, err)
}

// EventSessionEnd is published before SessionActor.run.complete. A lifecycle
// subscriber must therefore never wait for the actor-turn gate owned by the
// foreground SubmitPrompt caller; doing so closes the event/actor/gate cycle
// and prevents the caller from ever releasing that gate.
func TestLocalHostEventSessionEndDoesNotWaitForActorTurnGate(t *testing.T) {
	host, store, deliveries := newResumeDispatcherTestHost(t, "aicli-turn-end-gate-deadlock")
	ctx := context.Background()
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: "root-session",
		Status:    runtimechat.SessionIdle,
		UpdatedAt: time.Now().UTC(),
	}))
	deliverStarted := make(chan struct{})
	host.supervisionWake.Deliver = func(ctx context.Context, parentSessionID, _ string, digest *supervision.Digest, wakeIDs []string) error {
		close(deliverStarted)
		release, err := host.acquireActorTurnGate(ctx, parentSessionID)
		if err != nil {
			return err
		}
		defer release()
		deliveries.record(parentSessionID, digest, wakeIDs)
		return nil
	}
	scheduleCriticalWake(t, store, host.supervisionWake.Wakes)

	releaseGate, err := host.acquireActorTurnGate(ctx, "root-session")
	require.NoError(t, err)
	published := make(chan struct{})
	go func() {
		host.EventBus.Publish(runtimeevents.Event{
			Type:      runtimechat.EventSessionEnd,
			SessionID: "root-session",
			Payload:   map[string]interface{}{"success": true},
		})
		close(published)
	}()

	select {
	case <-published:
		// The publication path must be independent of the turn-admission gate.
	case <-time.After(100 * time.Millisecond):
		releaseGate()
		select {
		case <-published:
		case <-time.After(5 * time.Second):
			t.Fatal("event publication remained blocked even after releasing the actor gate")
		}
		t.Fatal("EventSessionEnd waited for the actor-turn gate")
	}
	releaseGate()
	select {
	case <-deliverStarted:
	case <-time.After(time.Second):
		t.Fatal("wake dispatcher never reached the delivery callback")
	}
	deliveries.wait(t, 5*time.Second)
	require.Equal(t, 1, deliveries.count())
}
