package commands

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func newDirectNudgeGateTestHost(t *testing.T) *localChatRuntimeHost {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.sqlite"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	now := time.Now().UTC()
	created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "batch-done", RootScopeID: "parent", ParentSessionID: "parent",
		ParentTurnID: "turn", Status: subagentbatch.BatchCompleted,
		CreatedAt: now, UpdatedAt: now,
	}, nil)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: "parent", RootScopeID: "parent", TurnID: "turn",
		ObligationIDs: []string{"batch-done"}, ParkedAt: now.Add(-time.Minute),
	}))
	lifecycleCtx, lifecycleCancel := context.WithCancel(ctx)
	host := &localChatRuntimeHost{
		SubagentBatches: store,
		EventBus:        runtimeevents.NewBusWithRetention(16),
		BaseSession:     &ChatSession{RuntimeSession: &runtimechat.Session{ID: "parent"}},
		lifecycleCtx:    lifecycleCtx, lifecycleCancel: lifecycleCancel,
		supervisionWake: &supervision.ResumeDispatcher{
			Runnable: func(context.Context, string, string, string) bool { return true },
		},
	}
	t.Cleanup(host.Close)
	return host
}

// The actor has released run ownership when it publishes session_end, but has
// not replied to the foreground executor yet. That executor still holds the
// host gate. Publishing must never wait for the resume to acquire that gate.
func TestLocalTurnEndNudgeDoesNotWaitForForegroundGate(t *testing.T) {
	host := newDirectNudgeGateTestHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	release, err := host.acquireActorTurnGateWithNudge(ctx, "parent", "parent")
	require.NoError(t, err)
	defer release()
	started := make(chan struct{}, 1)
	acquired := make(chan error, 1)
	host.supervisionWake.DeliverResume = func(ctx context.Context, parent, _ string, _ *supervision.Digest, _ []string, _ *supervision.ResumeContext) error {
		started <- struct{}{}
		unlock, gateErr := host.acquireActorTurnGate(ctx, parent)
		if gateErr == nil {
			unlock()
		}
		acquired <- gateErr
		return gateErr
	}
	host.bindSupervisionResumeDispatcher()
	published := make(chan struct{})
	defer func() {
		release()
		select {
		case <-published:
		case <-time.After(5 * time.Second):
			t.Error("event publisher did not stop during cleanup")
		}
	}()
	go func() {
		host.EventBus.Publish(runtimeevents.Event{
			Type: runtimechat.EventSessionEnd, SessionID: "parent",
		})
		close(published)
	}()
	select {
	case <-published:
	case <-time.After(time.Second):
		t.Fatal("session_end publication is waiting for its own foreground turn gate")
	}
	select {
	case <-started:
		t.Fatal("resume attempted admission while the executor still owned the gate")
	default:
	}
	select {
	case <-acquired:
		t.Fatal("resume acquired a gate still owned by the foreground executor")
	default:
	}
	release()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("gate-release nudge did not start")
	}
	select {
	case err := <-acquired:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("resume did not proceed after the foreground gate was released")
	}
	host.asyncWG.Wait()
}

// No SQLite/syscall waits in the fake-clock tests: only the read surface used
// before Runnable=false is implemented. Any accidental management write panics
// through the nil embedded interface instead of hiding a budget regression.
type blockedDirectNudgeStore struct {
	subagentbatch.BatchStore
	subagentbatch.TurnStateStore
}

func (*blockedDirectNudgeStore) ListTurnSuspensions(ctx context.Context, parent string) ([]*subagentbatch.TurnSuspension, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []*subagentbatch.TurnSuspension{{
		SessionID: parent, RootScopeID: parent, TurnID: "turn",
		Status: subagentbatch.TurnStatusParked, ObligationIDs: []string{"batch-done"},
	}}, nil
}

func (*blockedDirectNudgeStore) GetBatch(ctx context.Context, id string) (*subagentbatch.SubagentBatch, error) {
	return &subagentbatch.SubagentBatch{BatchID: id, Status: subagentbatch.BatchCompleted}, ctx.Err()
}

func TestLocalSupervisionNudgeAlwaysBusyRetiresAtRetryCeiling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var calls atomic.Int32
		host := &localChatRuntimeHost{
			SubagentBatches: &blockedDirectNudgeStore{},
			lifecycleCtx:    ctx,
			supervisionWake: &supervision.ResumeDispatcher{
				Runnable: func(context.Context, string, string, string) bool {
					// Make a broken hot loop fail promptly instead of hanging
					// synctest (or leaving a CPU-burning goroutine behind).
					if calls.Add(1) > 1+localSettlementRetryMaxAttempts {
						cancel()
					}
					return false
				},
			},
		}
		defer host.Close()
		host.enqueueSupervisionNudge("parent", "parent")
		host.asyncWG.Wait()
		require.EqualValues(t, 1+localSettlementRetryMaxAttempts, calls.Load())
		require.NoError(t, ctx.Err(), "must retire by budget, not by the hot-loop guard")
		require.Empty(t, host.supervisionNudges)
		time.Sleep(2 * localSettlementRetryMaxDelay)
		require.EqualValues(t, 1+localSettlementRetryMaxAttempts, calls.Load(), "no residual retry loop")
	})
}

func TestLocalSupervisionNudgeCloseCancelsRetry(t *testing.T) {
	for _, withLifecycle := range []bool{false, true} {
		name := "without_lifecycle"
		if withLifecycle {
			name = "with_lifecycle"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				host := &localChatRuntimeHost{
					SubagentBatches: &blockedDirectNudgeStore{},
					supervisionWake: &supervision.ResumeDispatcher{
						Runnable: func(context.Context, string, string, string) bool {
							calls.Add(1)
							return false
						},
					},
				}
				if withLifecycle {
					host.lifecycleCtx, host.lifecycleCancel = context.WithCancel(context.Background())
				}
				defer host.Close()
				host.enqueueSupervisionNudge("parent", "parent")
				synctest.Wait() // worker is in its first backoff slot
				require.EqualValues(t, 1, calls.Load())
				start := time.Now()
				host.Close()
				require.Equal(t, start, time.Now(), "Close must cancel, not wait out the retry slot")
				require.ErrorIs(t, host.supervisionNudgeCtx.Err(), context.Canceled)
				require.Empty(t, host.supervisionNudges)
				host.enqueueSupervisionNudge("parent", "parent")
				synctest.Wait()
				require.EqualValues(t, 1, calls.Load(), "closed hosts reject new workers")
			})
		})
	}
}

func TestLocalSupervisionNudgeExternalEdgeInterruptsBackoffAndCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		releaseRetry := make(chan struct{})
		var releaseOnce sync.Once
		unblockRetry := func() { releaseOnce.Do(func() { close(releaseRetry) }) }
		host := &localChatRuntimeHost{
			SubagentBatches: &blockedDirectNudgeStore{},
			supervisionWake: &supervision.ResumeDispatcher{
				Runnable: func(context.Context, string, string, string) bool {
					if calls.Add(1) == 2 {
						<-releaseRetry
					}
					return false
				},
			},
		}
		defer host.Close()
		defer unblockRetry()
		host.enqueueSupervisionNudge("parent", "parent")
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load())
		now := time.Now()
		host.enqueueSupervisionNudge("parent", "parent")
		synctest.Wait()
		require.Equal(t, now, time.Now(), "edge must not wait for the retry timer")
		require.EqualValues(t, 2, calls.Load())
		// Hold this query while the entire burst arrives. Without the barrier,
		// edges could legitimately land in different passes under -race.
		// All twenty edges in this query must coalesce into one trailing pass.
		for i := 0; i < 20; i++ {
			host.enqueueSupervisionNudge("parent", "parent")
		}
		unblockRetry()
		synctest.Wait()
		require.Equal(t, now, time.Now(), "trailing pass must not wait for the retry timer")
		require.EqualValues(t, 3, calls.Load())
		host.asyncWG.Wait()
		require.EqualValues(t, 2+localSettlementRetryMaxAttempts, calls.Load(), "one trailing edge pass must not reset the automatic retry budget")
		require.Empty(t, host.supervisionNudges)
	})
}

func TestLocalSupervisionNudgeCloseCancelsAdmissionRace(t *testing.T) {
	host := newDirectNudgeGateTestHost(t)
	host.ActorRegistry = newLocalActorRegistry(host)
	// Runnable is advisory. Reproduce a foreground caller winning the gate
	// just after that check, before DeliverResume reaches actual admission.
	var release func()
	host.supervisionWake.Runnable = func(ctx context.Context, _, parent, _ string) bool {
		var err error
		release, err = host.acquireActorTurnGate(ctx, parent)
		return err == nil
	}
	started := make(chan struct{})
	delivered := make(chan error, 1)
	host.supervisionWake.DeliverResume = func(ctx context.Context, parent, root string, _ *supervision.Digest, _ []string, resume *supervision.ResumeContext) error {
		close(started)
		err := host.deliverSupervisionWake(ctx, parent, root, nil, "resume", resume, false)
		delivered <- err
		return err
	}
	host.enqueueSupervisionNudge("parent", "parent")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not reach the admission race")
	}
	defer release()
	closed := make(chan struct{})
	go func() {
		host.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close is waiting for a foreground gate instead of cancelling admission")
	}
	require.ErrorIs(t, <-delivered, context.Canceled)
	require.False(t, host.actorTurnGateAvailable("parent"), "Close must not steal the foreground gate")
	require.Empty(t, host.supervisionNudges)
}
