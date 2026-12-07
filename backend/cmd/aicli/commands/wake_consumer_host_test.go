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
// newResumeDispatcherTestHostWithConfig is the same harness with explicit wake
// scheduler tuning. The turn-end self-check (plan P1-6 方案 4) needs a
// one-unit class budget plus its own allowance to be observable.
// newResumeDispatcherTestHostWithTurnEndCheck additionally controls the
// supervision.turn_end_check fallback switch: true restores the historical
// turn-end auto drain (2026-09-16 §6.5 规则 2), false keeps the manual audit
// default where a pending wake stays durable until the next natural turn
// preflight or an explicit /supervision wake --deliver.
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
// TestLocalHostResumeDispatcher_ParentTurnEndDrainsWake verifies the P2 closure
// on the aicli host: wakes accumulated while the parent was busy are drained
// and delivered as a parent turn as soon as the parent session ends a turn.
// EventSessionEnd is published before SessionActor.run.complete. A lifecycle
// subscriber must therefore never wait for the actor-turn gate owned by the
// foreground SubmitPrompt caller; doing so closes the event/actor/gate cycle
// and prevents the caller from ever releasing that gate.

func newResumeDispatcherTestHost(t *testing.T, name string) (*localChatRuntimeHost, *supervision.SQLiteSupervisionStore, *syncWaitDeliveries) {
	t.Helper()
	store, err := supervision.NewSQLiteSupervisionStore(&supervision.StoreConfig{
		DSN: "file:" + name + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	deliveries := &syncWaitDeliveries{}
	turnEnd := true
	var host *localChatRuntimeHost
	host = &localChatRuntimeHost{
		EventBus: runtimeevents.NewBusWithRetention(16),
		BaseSession: &ChatSession{
			RuntimeSession: &runtimechat.Session{ID: "root-session"},
		},
		RuntimeStore:      runtimechat.NewInMemoryRuntimeStore(16),
		supervisionConfig: supervision.Config{TurnEndCheck: &turnEnd},
		supervisionWake: &supervision.ResumeDispatcher{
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
	host.Supervision = &runtimeserver.SupervisionControlPlane{Store: store}
	host.supervisionWake.DeliverResume = func(ctx context.Context, parentSessionID, rootScopeID string, digest *supervision.Digest, wakeIDs []string, resume *supervision.ResumeContext) error {
		deliveries.record(parentSessionID, digest, wakeIDs)
		return nil
	}
	host.supervisionWake.NudgeSettlement = func(ctx context.Context, parentSessionID, rootScopeID string) (bool, error) {
		if host.SubagentBatches == nil {
			return false, nil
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
