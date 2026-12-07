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
func TestLocalHostTurnEndCheck_TerminalWakeDrainsWithoutOptIn(t *testing.T) {
	host, store, deliveries := newResumeDispatcherTestHostWithTurnEndCheck(t, "aicli-turn-end-terminal", supervision.WakeSchedulerConfig{}, false)
	ctx := context.Background()
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: "root-session",
		Status:    runtimechat.SessionIdle,
		UpdatedAt: time.Now().UTC(),
	}))
	scheduleCriticalWake(t, store, host.supervisionWake.Wakes)

	host.EventBus.Publish(runtimeevents.Event{
		Type:      runtimechat.EventSessionEnd,
		SessionID: "root-session",
		Payload:   map[string]interface{}{"success": true},
	})

	deliveries.wait(t, 5*time.Second)
	require.Equal(t, 1, deliveries.count(), "子代理终态类 wake 不得被 turn_end_check 开关挡住")
}

// TestLocalHostTurnEndCheck_ProgressOnlyWakeStaysPendingWithoutOptIn pins the
// preserved opt-in semantics: a scope whose only pending wake is the periodic
// progress check keeps it durable when turn_end_check is off (the switch still
// governs the progress self-check family).
func TestLocalHostTurnEndCheck_ProgressOnlyWakeStaysPendingWithoutOptIn(t *testing.T) {
	host, store, deliveries := newResumeDispatcherTestHostWithTurnEndCheck(t, "aicli-turn-end-progress", supervision.WakeSchedulerConfig{}, false)
	ctx := context.Background()
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: "root-session",
		Status:    runtimechat.SessionIdle,
		UpdatedAt: time.Now().UTC(),
	}))
	_, err := host.supervisionWake.Wakes.ScheduleWake(ctx, supervision.WakeRequest{
		RootScopeID:           "root-session",
		TargetParentSessionID: "root-session",
		WakeReason:            supervision.WakeReasonProgressCheck,
	})
	require.NoError(t, err)

	host.EventBus.Publish(runtimeevents.Event{
		Type:      runtimechat.EventSessionEnd,
		SessionID: "root-session",
		Payload:   map[string]interface{}{"success": true},
	})
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, 0, deliveries.count(), "progress 自检仍受 turn_end_check 约束")

	pending, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:   "root-session",
		UnclaimedOnly: true,
	})
	require.NoError(t, err)
	require.Len(t, pending, 1, "progress wake 必须保持 durable，等待显式投递或开关打开")
}

// syncWaitDeliveries records wake deliveries with a channel for waiting.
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
func TestLocalHostResumeDispatcher_ParentTurnEndDrainsWake(t *testing.T) {
	host, store, deliveries := newResumeDispatcherTestHost(t, "aicli-wake-sessionend")
	ctx := context.Background()

	// Parent currently running (busy): completion-time drain must not fire.
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: "root-session",
		Status:    runtimechat.SessionRunning,
		UpdatedAt: time.Now().UTC(),
	}))
	scheduleCriticalWake(t, store, host.supervisionWake.Wakes)
	err := host.wakeSupervisedParent(ctx, "root-session", "root-session")
	require.ErrorIs(t, err, supervision.ErrWakeParentBusy)
	require.Equal(t, 0, deliveries.count(), "busy parent must not receive a wake turn")

	// Parent finishes its turn and becomes idle.
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: "root-session",
		Status:    runtimechat.SessionIdle,
		UpdatedAt: time.Now().UTC(),
	}))
	host.EventBus.Publish(runtimeevents.Event{
		Type:      runtimechat.EventSessionEnd,
		SessionID: "root-session",
		Payload:   map[string]interface{}{"success": true},
	})

	deliveries.wait(t, 5*time.Second)
	require.Equal(t, 1, deliveries.count())
	require.Equal(t, "root-session", deliveries.lastParent())

	// The wake was resolved: nothing left to drain.
	claimed, digest, err := host.supervisionWake.Wakes.DrainRunnable(ctx, "root-session", "", "root-session", func(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, claimed)
	require.Nil(t, digest)
}

// TestLocalHostResumeDispatcher_CompletionTimeWakeWhenIdle verifies the aicli
// completion projection point: an idle parent is woken immediately when a
// critical child completion arrives (no explicit wait needed).
func TestLocalHostResumeDispatcher_CompletionTimeWakeWhenIdle(t *testing.T) {
	host, store, deliveries := newResumeDispatcherTestHost(t, "aicli-wake-completion")
	ctx := context.Background()
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: "root-session",
		Status:    runtimechat.SessionIdle,
		UpdatedAt: time.Now().UTC(),
	}))
	scheduleCriticalWake(t, store, host.supervisionWake.Wakes)

	require.NoError(t, host.wakeSupervisedParent(ctx, "root-session", "root-session"))
	deliveries.wait(t, 5*time.Second)
	require.Equal(t, 1, deliveries.count())
}

// TestLocalHostResumeDispatcher_ParentSessionEndIgnoresOtherSessions verifies
// the turn-end subscription only reacts to the root parent session.
func TestLocalHostResumeDispatcher_ParentSessionEndIgnoresOtherSessions(t *testing.T) {
	host, store, deliveries := newResumeDispatcherTestHost(t, "aicli-wake-filter")
	ctx := context.Background()
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: "root-session",
		Status:    runtimechat.SessionIdle,
		UpdatedAt: time.Now().UTC(),
	}))
	scheduleCriticalWake(t, store, host.supervisionWake.Wakes)

	// A child session end must not consume the parent's wake.
	host.EventBus.Publish(runtimeevents.Event{
		Type:      runtimechat.EventSessionEnd,
		SessionID: "child-1",
		Payload:   map[string]interface{}{"success": true},
	})
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, 0, deliveries.count())

	// The root parent turn end does.
	host.EventBus.Publish(runtimeevents.Event{
		Type:      runtimechat.EventSessionEnd,
		SessionID: "root-session",
		Payload:   map[string]interface{}{"success": true},
	})
	deliveries.wait(t, 5*time.Second)
	require.Equal(t, 1, deliveries.count())
}

// TestLocalHostResumeDispatcher_WakeTurnAppliesRunEpochProtocol is the
// regression test for the blank-parent-UI bug: the supervision wake turn
// used to be submitted without BeginRun, so every runtime event it emitted
// was captured with run epoch 0 and rejected by the epoch fence
// (isRunEpochCurrent) — the parent UI stayed blank for the whole wake while
// the debug log filled with "render suppressed ... closed run epoch". The
// wake turn must join the run-epoch protocol like every other turn.
func TestLocalHostResumeDispatcher_WakeTurnAppliesRunEpochProtocol(t *testing.T) {
	host, _, _ := newResumeDispatcherTestHost(t, "aicli-wake-epoch")
	require.NotNil(t, host.BaseSession)

	bridge := ensureChatRuntimeEventBridge(host.BaseSession)
	require.NotNil(t, bridge)

	// Bug precondition: before any run has begun the fence rejects every
	// event ("closed run epoch") — this is exactly what blanked the UI.
	require.Zero(t, bridge.currentRunEpoch())
	require.False(t, bridge.isRunEpochCurrent(1))

	// Engaging the wake-turn run protocol advances the epoch.
	endRun := host.beginWakeTurnRun(supervision.AutoWakePrompt)
	require.Equal(t, uint64(1), bridge.currentRunEpoch())
	require.True(t, bridge.isRunEpochCurrent(1), "wake turn events must clear the epoch fence")

	// EndRun keeps the epoch at 1: late ambient events of the same run stay
	// renderable (documented isRunEpochCurrent contract).
	endRun()
	require.Equal(t, uint64(1), bridge.currentRunEpoch())
	require.True(t, bridge.isRunEpochCurrent(1))
}

// TestLocalHostResumeDispatcher_WakeTurnOwnsComposerStatus is the regression test
// for the "Worked for 28m 41s but still running" report. The foreground
// sendMessage releases the actor turn gate when its executor returns and only
// then reaches its deferred CompleteWaiting, so a supervision auto-wake can
// begin an internal run in between. The internal run owns the status line: the
// late foreground completion must not freeze a "Worked for …" summary over
// the wake turn, and the wake turn must keep the composer in a running state.
func TestLocalHostResumeDispatcher_WakeTurnOwnsComposerStatus(t *testing.T) {
	host, _, _ := newResumeDispatcherTestHost(t, "aicli-wake-composer-status")
	session := host.BaseSession
	require.NotNil(t, session)
	interaction := newTestChatInteractionCoordinator(t, session)
	t.Cleanup(interaction.Shutdown)
	session.Interaction = interaction

	// Foreground turn in flight: sendMessage already called StartWaiting and
	// the executor has returned, releasing the actor turn gate.
	interaction.StartWaiting()
	interaction.mu.Lock()
	interaction.dynamicStatusStarted = time.Now().Add(-5 * time.Second)
	interaction.mu.Unlock()

	// The wake wins the released gate and starts its internal run.
	endRun := host.beginWakeTurnRun(supervision.AutoWakePrompt)

	// sendMessage now reaches its deferred CompleteWaiting.
	interaction.CompleteWaiting()
	interaction.mu.Lock()
	completed := interaction.dynamicStatusCompleted
	waiting := interaction.waitingActive
	interaction.mu.Unlock()
	require.False(t, completed, "wake turn must not inherit the foreground Worked for summary")
	require.False(t, waiting, "CompleteWaiting must still release the foreground waiting flag")
	require.NotEqual(t, "Ready", interaction.currentSurfaceStateForTest(),
		"wake turn must own a running composer state, not the foreground Ready state")

	endRun()
}

// projectCriticalWake writes one critical lifecycle notification plus its
// durable wake under an explicit subject id.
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
