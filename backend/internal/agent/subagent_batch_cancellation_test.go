package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestBatchCancelRequestsDoNotSettleOrSignalOwner(t *testing.T) {
	for _, state := range []struct {
		name  string
		batch subagentbatch.BatchStatus
		task  subagentbatch.TaskStatus
	}{
		{"queued", subagentbatch.BatchQueued, subagentbatch.TaskReady},
		{"parked", subagentbatch.BatchParked, subagentbatch.TaskParked},
		{"running", subagentbatch.BatchRunning, subagentbatch.TaskRunning},
	} {
		for _, taskOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/task_only=%t", state.name, taskOnly), func(t *testing.T) {
				ctx := context.Background()
				store := testStore(t)
				now := subagentbatch.Now()
				_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
					BatchID: "request-only", Status: state.batch, TaskCount: 1,
					CreatedAt: now, UpdatedAt: now, Version: 1,
				}, []subagentbatch.SubagentTaskRecord{{
					TaskID: "a", Status: state.task, Version: 1, UpdatedAt: now,
				}})
				require.NoError(t, err)
				before, err := store.GetBatch(ctx, "request-only")
				require.NoError(t, err)
				tasksBefore, err := store.ListTasks(ctx, "request-only")
				require.NoError(t, err)
				coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
				signaled := false
				coordinator.cancels["request-only"] = func() { signaled = true }
				if taskOnly {
					require.NoError(t, coordinator.RequestTaskCancel(ctx, "request-only", "a", "request close"))
				} else {
					require.NoError(t, coordinator.RequestCancel(ctx, "request-only", "request close"))
				}
				require.False(t, signaled, "only the recipient relay may cancel its run owner")
				after, err := store.GetBatch(ctx, "request-only")
				require.NoError(t, err)
				expected := *before
				requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, "request-only")
				require.NoError(t, err)
				if taskOnly {
					require.Len(t, requests, 1)
					require.Equal(t, "a", requests[0].TaskID)
					require.Equal(t, "request close", requests[0].Reason)
				} else {
					require.Empty(t, requests)
					require.NotNil(t, after.CancelRequestedAt)
					require.Equal(t, "request close", after.CancelReason)
					expected.CancelRequestedAt, expected.CancelReason = after.CancelRequestedAt, after.CancelReason
					expected.UpdatedAt, expected.Version = after.UpdatedAt, after.Version
				}
				require.Equal(t, &expected, after, "intent must not change status, owner, fence, counts, or results")
				tasksAfter, err := store.ListTasks(ctx, "request-only")
				require.NoError(t, err)
				require.Equal(t, tasksBefore, tasksAfter)
			})
		}
	}
}

// Independent SQLite handles model different runtime processes: no cancel map,
// coordinator pointer or in-memory task state is shared by requester and owner.
func TestCancelTaskAcrossCoordinatorsPreservesReaderSibling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "batch.db")
	ownerStore, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: path})
	require.NoError(t, err)
	defer ownerStore.Close()
	remoteStore, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: path})
	require.NoError(t, err)
	defer remoteStore.Close()
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	provider := &BlockingLLMProvider{name: "task-cancel-provider", release: release, entered: make(chan struct{}, 4)}
	parent := blockingChildParent(t, provider)
	scheduler := NewSubagentScheduler(parent, SubagentSchedulerConfig{MaxConcurrent: 2, MaxDepth: 1})
	owner := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: ownerStore, Scheduler: scheduler})
	defer owner.Shutdown(context.Background(), "test cleanup")
	batch, err := owner.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "parent-cancel", ExecutionMode: subagentbatch.ExecutionModeBackground,
	}, readerTasks("reader", 2))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return provider.RequestCount() == 2 }, 5*time.Second, 10*time.Millisecond)
	requester := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: remoteStore})
	require.NoError(t, requester.RequestTaskCancel(context.Background(), batch.BatchID, "reader-0", "close only A"))
	require.Eventually(t, func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.active == 1
	}, 5*time.Second, 10*time.Millisecond, "only task A should exit while B remains in its provider call")
	live, err := ownerStore.GetBatch(context.Background(), batch.BatchID)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchRunning, live.Status)
	require.Nil(t, live.CancelRequestedAt, "task close must never become batch cancel intent")
	releaseOnce.Do(func() { close(release) })
	term := waitTerminal(t, ownerStore, batch.BatchID)
	require.Equal(t, 1, term.CanceledCount)
	require.Equal(t, 1, term.CompletedCount)
	a, err := ownerStore.GetTask(context.Background(), batch.BatchID, "reader-0")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskCanceled, a.Status)
	var canceled subagentbatch.TaskResult
	require.NoError(t, json.Unmarshal(a.ResultSummary, &canceled))
	require.Contains(t, canceled.Error, "close only A")
	b, err := ownerStore.GetTask(context.Background(), batch.BatchID, "reader-1")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskSucceeded, b.Status)
	var result subagentbatch.TaskResult
	require.NoError(t, json.Unmarshal(b.ResultSummary, &result))
	require.Contains(t, result.Summary, "Expert child summary")
	require.NoError(t, requester.CancelTask(context.Background(), batch.BatchID, "reader-1", "too late"))
}

func TestCancelTaskBeforeAdmissionDoesNotRunChild(t *testing.T) {
	store := testStore(t)
	now := subagentbatch.Now()
	_, err := store.CreateBatch(context.Background(), &subagentbatch.SubagentBatch{
		BatchID: "pre-admission", Status: subagentbatch.BatchQueued, TaskCount: 1,
		CreatedAt: now, UpdatedAt: now, Version: 1,
	}, []subagentbatch.SubagentTaskRecord{{TaskID: "a", Status: subagentbatch.TaskReady, Version: 1, UpdatedAt: now}})
	require.NoError(t, err)
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, c.CancelTask(context.Background(), "pre-admission", "a", "do not admit"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	relay, stop, err := c.cancellationRelay(ctx, "pre-admission", cancel)
	require.NoError(t, err)
	defer stop()
	s := NewSubagentScheduler(nil, SubagentSchedulerConfig{})
	ran := false
	report, err := s.runTask(ctx, SubagentRunOptions{TaskContext: relay.taskContext}, SubagentTask{ID: "a"},
		func(context.Context, SubagentRunOptions, SubagentTask) (SubagentResult, error) {
			ran = true
			return SubagentResult{Success: true}, nil
		})
	require.NoError(t, err)
	require.False(t, ran)
	require.Equal(t, "a", report.ID)
	require.Equal(t, "task_canceled", report.ErrorCode)
	require.Equal(t, agentresult.StatusCanceled, report.Contract.Status)
	require.Equal(t, []agentresult.Error{{Code: "task_canceled", Message: report.Error}}, report.Contract.Errors)
	require.Contains(t, report.Error, "do not admit")
	require.NoError(t, ctx.Err(), "the parent and siblings remain runnable")
}

func TestCancelParkedTaskDoesNotTakeFenceFromUntouchedSibling(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	now := subagentbatch.Now()
	_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "parked-task-cancel", ParentSessionID: "parent", Status: subagentbatch.BatchParked,
		ExecutionMode: subagentbatch.ExecutionModeBackground, TaskCount: 2,
		CreatedAt: now, UpdatedAt: now, Version: 1,
	}, []subagentbatch.SubagentTaskRecord{
		{TaskID: "cancel-me", Status: subagentbatch.TaskParked, Version: 1, UpdatedAt: now},
		{TaskID: "leave-running", Status: subagentbatch.TaskParked, Version: 1, UpdatedAt: now},
	})
	require.NoError(t, err)

	coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, coordinator.CancelTask(ctx, "parked-task-cancel", "cancel-me", "stop requested task"))

	batch, err := store.GetBatch(ctx, "parked-task-cancel")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchParked, batch.Status)
	require.Empty(t, batch.OwnerID)
	require.Empty(t, batch.FencingToken)
	canceled, err := store.GetTask(ctx, "parked-task-cancel", "cancel-me")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskParked, canceled.Status, "the requester records intent but does not settle owner work")

	requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, "parked-task-cancel")
	require.NoError(t, err)
	require.Len(t, requests, 1)
	require.Equal(t, "cancel-me", requests[0].TaskID)
	untouched, err := store.GetTask(ctx, "parked-task-cancel", "leave-running")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskParked, untouched.Status)
}

func TestReconcileIdleCancellationsSettlesOnlyWholeIdleCohort(t *testing.T) {
	for _, tc := range []struct {
		name       string
		batchState subagentbatch.BatchStatus
		taskState  subagentbatch.TaskStatus
		requests   []string
		whole      bool
		settled    bool
	}{
		{name: "queued whole-batch cancel", batchState: subagentbatch.BatchQueued, taskState: subagentbatch.TaskReady, whole: true, settled: true},
		{name: "queued all task-only requests", batchState: subagentbatch.BatchQueued, taskState: subagentbatch.TaskPending, requests: []string{"a", "b"}, settled: true},
		{name: "queued request preserves sibling", batchState: subagentbatch.BatchQueued, taskState: subagentbatch.TaskReady, requests: []string{"a"}},
		{name: "queued running row is not idle", batchState: subagentbatch.BatchQueued, taskState: subagentbatch.TaskRunning, whole: true},
		{name: "parked all task-only requests", batchState: subagentbatch.BatchParked, taskState: subagentbatch.TaskParked, requests: []string{"a", "b"}, settled: true},
		{name: "parked request preserves sibling", batchState: subagentbatch.BatchParked, taskState: subagentbatch.TaskParked, requests: []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := testStore(t)
			now := subagentbatch.Now()
			batch := &subagentbatch.SubagentBatch{
				BatchID: "idle-cancel", ParentSessionID: "parent-idle", Status: tc.batchState,
				ExecutionMode: subagentbatch.ExecutionModeBackground, TaskCount: 2,
				CreatedAt: now, UpdatedAt: now, HeartbeatAt: now, Version: 1,
			}
			_, err := store.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{
				{TaskID: "a", BatchID: batch.BatchID, Status: tc.taskState, Version: 1, UpdatedAt: now},
				{TaskID: "b", BatchID: batch.BatchID, Status: tc.taskState, Version: 1, UpdatedAt: now},
			})
			require.NoError(t, err)
			coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
			if tc.whole {
				require.NoError(t, coordinator.RequestCancel(ctx, batch.BatchID, "cancel whole idle cohort"))
			} else {
				for _, taskID := range tc.requests {
					require.NoError(t, coordinator.RequestTaskCancel(ctx, batch.BatchID, taskID, "cancel selected task"))
				}
			}
			settled, err := coordinator.ReconcileIdleCancellations(ctx, batch.ParentSessionID, 10)
			require.NoError(t, err)
			if tc.settled {
				require.Equal(t, 1, settled)
				got, getErr := store.GetBatch(ctx, batch.BatchID)
				require.NoError(t, getErr)
				require.Equal(t, subagentbatch.BatchCanceled, got.Status)
				for _, taskID := range []string{"a", "b"} {
					task, getErr := store.GetTask(ctx, batch.BatchID, taskID)
					require.NoError(t, getErr)
					require.Equal(t, subagentbatch.TaskCanceled, task.Status)
				}
				return
			}
			require.Zero(t, settled)
			got, getErr := store.GetBatch(ctx, batch.BatchID)
			require.NoError(t, getErr)
			require.Equal(t, tc.batchState, got.Status)
			require.Empty(t, got.OwnerID)
			require.Empty(t, got.FencingToken)
			for _, taskID := range []string{"a", "b"} {
				task, getErr := store.GetTask(ctx, batch.BatchID, taskID)
				require.NoError(t, getErr)
				require.Equal(t, tc.taskState, task.Status)
			}
		})
	}
}

func TestRelayRunnerPassConsumesIdleBatchCancellationIntent(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	now := subagentbatch.Now()
	batch := &subagentbatch.SubagentBatch{
		BatchID: "relay-idle-cancel", ParentSessionID: "relay-parent",
		ExecutionMode: subagentbatch.ExecutionModeBackground, Status: subagentbatch.BatchQueued,
		TaskCount: 1, QueuedCount: 1, CreatedAt: now, UpdatedAt: now, HeartbeatAt: now, Version: 1,
	}
	_, err := store.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{{
		TaskID: "a", BatchID: batch.BatchID, Status: subagentbatch.TaskReady, Version: 1, UpdatedAt: now,
	}})
	require.NoError(t, err)
	requester := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, requester.RequestCancel(ctx, batch.BatchID, "relay-driven idle cancel"))
	recovery := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	runner := agentmailbox.NewRelayRunner(&agentmailbox.Relay{
		Outbox: agentmailbox.NewMemoryOutbox(), Mailbox: agentmailbox.NewMemoryStore(),
	})
	runner.Interval = time.Millisecond
	runner.MaintenanceInterval = -1
	runner.OnPass = func(passCtx context.Context) {
		_, _ = recovery.ReconcileIdleCancellations(passCtx, "", 16)
	}
	require.NoError(t, runner.Start(ctx))
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = runner.Stop(stopCtx)
	})
	require.Eventually(t, func() bool {
		latest, getErr := store.GetBatch(ctx, batch.BatchID)
		return getErr == nil && latest != nil && latest.Status == subagentbatch.BatchCanceled
	}, time.Second, time.Millisecond, "existing relay pass should consume durable idle cancellation intent")
}

func TestRecoverStaleQueuedTaskCancellationKeepsUntouchedSiblingAdmissible(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	now := subagentbatch.Now().Add(-time.Hour)
	batch := &subagentbatch.SubagentBatch{
		BatchID: "queued-task-cancel", ParentSessionID: "parent-queued-cancel",
		ExecutionMode: subagentbatch.ExecutionModeBackground, Status: subagentbatch.BatchQueued,
		TaskCount: 2, QueuedCount: 2, CreatedAt: now, UpdatedAt: now, HeartbeatAt: now, Version: 1,
	}
	_, err := store.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{
		{TaskID: "cancel-me", BatchID: batch.BatchID, Status: subagentbatch.TaskReady, Version: 1, UpdatedAt: now},
		{TaskID: "keep-me", BatchID: batch.BatchID, Status: subagentbatch.TaskReady, Version: 1, UpdatedAt: now},
	})
	require.NoError(t, err)
	coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, coordinator.RequestTaskCancel(ctx, batch.BatchID, "cancel-me", "selective close"))
	changed, err := coordinator.RecoverStaleBatches(ctx, 0, batch.ParentSessionID, 10)
	require.NoError(t, err)
	require.Zero(t, changed)
	got, err := store.GetBatch(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchQueued, got.Status)
	canceled, err := store.GetTask(ctx, batch.BatchID, "cancel-me")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskReady, canceled.Status)
	sibling, err := store.GetTask(ctx, batch.BatchID, "keep-me")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskReady, sibling.Status)
}

func TestReaderWavePreservesSiblingAfterTaskContextFailure(t *testing.T) {
	release := make(chan struct{})
	close(release)
	provider := &BlockingLLMProvider{name: "reader-context-failure", release: release, entered: make(chan struct{}, 2)}
	s := NewSubagentScheduler(blockingChildParent(t, provider), SubagentSchedulerConfig{MaxConcurrent: 2, MaxDepth: 1})
	failure := errors.New("cancellation store unavailable")
	options := SubagentRunOptions{TaskContext: func(ctx context.Context, id string) (context.Context, context.CancelFunc) {
		if id != "reader-0" {
			return context.WithCancel(ctx)
		}
		child, cancel := context.WithCancelCause(ctx)
		cancel(failure)
		return child, func() { cancel(nil) }
	}}
	tasks := readerTasks("reader", 2)
	readers := []indexedSubagentTask{{index: 0, task: tasks[0]}, {index: 1, task: tasks[1]}}
	results, done := make([]SubagentResult, 2), make([]bool, 2)
	completed := make(map[string]SubagentResult)
	err := s.runReaderWave(context.Background(), options, readers, results, done, completed)
	require.ErrorIs(t, err, failure)
	require.Equal(t, "reader-0", results[0].ID)
	require.Contains(t, results[0].Error, failure.Error())
	require.True(t, results[0].Retryable)
	require.NotNil(t, results[0].Contract)
	require.Equal(t, agentresult.StatusFailed, results[0].Contract.Status)
	require.Equal(t, "reader-1", results[1].ID)
	require.True(t, results[1].Success)
	require.Contains(t, results[1].Summary, "Expert child summary")
	require.Equal(t, []bool{true, true}, done)
	require.Len(t, completed, 2)
}

type cancellationExecutorFunc func(context.Context, SubagentRunOptions, []SubagentTask) ([]SubagentResult, error)

func (f cancellationExecutorFunc) RunChildren(ctx context.Context, opts SubagentRunOptions, tasks []SubagentTask) ([]SubagentResult, error) {
	return f(ctx, opts, tasks)
}

func TestCancelAcrossCoordinatorsWaitsForWorkerUnwind(t *testing.T) {
	store := testStore(t)
	started, cancelSeen, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	owner := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	owner.executor = cancellationExecutorFunc(func(ctx context.Context, opts SubagentRunOptions, tasks []SubagentTask) ([]SubagentResult, error) {
		opts.notifyTaskEvent(tasks[0].ID, "started")
		close(started)
		<-ctx.Done()
		close(cancelSeen)
		<-release // simulate real child cleanup after observing cancellation
		return nil, ctx.Err()
	})
	batch, err := owner.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "parent", ExecutionMode: subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "a", Goal: "work"}})
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	remote := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, remote.RequestCancel(context.Background(), batch.BatchID, "remote close"))
	select {
	case <-cancelSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("durable relay did not cancel the owner")
	}
	pending, err := store.GetBatch(context.Background(), batch.BatchID)
	require.NoError(t, err)
	require.NotNil(t, pending.CancelRequestedAt)
	require.Equal(t, subagentbatch.BatchRunning, pending.Status)
	require.Nil(t, pending.FinishedAt)
	task, err := store.GetTask(context.Background(), batch.BatchID, "a")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskRunning, task.Status)
	once.Do(func() { close(release) })
	term := waitTerminal(t, store, batch.BatchID)
	require.Equal(t, subagentbatch.BatchCanceled, term.Status)
	require.Equal(t, 1, term.CanceledCount)
}

type beforeTerminalCASStore struct {
	subagentbatch.BatchStore
	remaining int
	attempts  int
	before    subagentbatch.BatchUpdate
}

func (s *beforeTerminalCASStore) UpdateBatch(ctx context.Context, id string, version int64, update subagentbatch.BatchUpdate) (*subagentbatch.SubagentBatch, error) {
	current, err := s.BatchStore.GetBatch(ctx, id)
	if err != nil || current == nil {
		return current, err
	}
	candidate := *current
	update(&candidate)
	if !current.Status.Terminal() && candidate.Status.Terminal() {
		s.attempts++
		if s.remaining > 0 {
			s.remaining--
			// This write is by another actor, not by the worker whose CAS
			// we're intercepting. A terminal winner first takes ownership
			// and then settles using its own execution claim.
			other := context.Background()
			winner := *current
			s.before(&winner)
			if winner.Status.Terminal() {
				current, err = s.BatchStore.UpdateBatch(other, id, current.Version, func(b *subagentbatch.SubagentBatch) {
					b.OwnerID, b.FencingToken = winner.OwnerID, winner.FencingToken
				})
				if err != nil {
					return nil, err
				}
				claim := subagentbatch.ExecutionClaim{BatchID: id, OwnerID: winner.OwnerID, FencingToken: winner.FencingToken}
				other = claim.WriteContext(other)
			}
			_, err = s.BatchStore.UpdateBatch(other, id, current.Version, s.before)
		}
		if err != nil {
			return nil, err
		}
	}
	return s.BatchStore.UpdateBatch(ctx, id, version, update)
}

func TestCancelDuringTerminalCASConvergesWithoutCrossingOwnerFence(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		name := "cancel-intent"
		if takeover {
			name = "replaced-fence"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &beforeTerminalCASStore{BatchStore: testStore(t), remaining: 1, before: func(batch *subagentbatch.SubagentBatch) {
				now := subagentbatch.Now()
				batch.CancelRequestedAt = &now
				batch.CancelReason = "close during terminal CAS"
				if takeover {
					batch.FencingToken = "next-execution"
				}
			}}
			var terminalEvents, taskEvents []string
			coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
				Store: store, Emitter: func(kind string, _ map[string]interface{}) {
					if kind == "subagent.task.completed" {
						taskEvents = append(taskEvents, kind)
					}
					if kind == "subagent.batch.canceled" || kind == "subagent.batch.completed" {
						terminalEvents = append(terminalEvents, kind)
					}
				},
			})
			_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
				BatchID: "cancel-terminal", Status: subagentbatch.BatchRunning,
				ParentSessionID: "parent", TaskCount: 1, RunningCount: 1,
				OwnerID: coordinator.coordinatorOwnerID(), FencingToken: "original-execution",
			}, []subagentbatch.SubagentTaskRecord{{TaskID: "a", Status: subagentbatch.TaskRunning}})
			require.NoError(t, err)
			coordinator.finalizeBatch(ctx, subagentbatch.ExecutionClaim{BatchID: "cancel-terminal", OwnerID: coordinator.coordinatorOwnerID(), FencingToken: "original-execution"}, BatchStartOptions{ParentSessionID: "parent"},
				[]SubagentTask{{ID: "a"}}, []SubagentResult{{ID: "a", Success: true, Summary: "completed evidence"}}, nil)
			batch, err := store.GetBatch(ctx, "cancel-terminal")
			require.NoError(t, err)
			require.NotNil(t, batch.CancelRequestedAt)
			if takeover {
				require.Equal(t, subagentbatch.BatchRunning, batch.Status)
				require.Equal(t, "next-execution", batch.FencingToken)
				require.Nil(t, batch.FinishedAt)
				require.Empty(t, terminalEvents, "the stale worker cannot settle a replacement execution")
				require.Empty(t, taskEvents, "a stale worker must not announce a completed task")
			} else {
				require.Equal(t, subagentbatch.BatchCanceled, batch.Status)
				require.NotNil(t, batch.FinishedAt)
				require.Equal(t, []string{"subagent.batch.canceled"}, terminalEvents)
				require.Equal(t, []string{"subagent.task.completed"}, taskEvents)
			}
			task, err := store.GetTask(ctx, "cancel-terminal", "a")
			require.NoError(t, err)
			require.Equal(t, subagentbatch.TaskSucceeded, task.Status)
			require.Contains(t, string(task.ResultSummary), "completed evidence")
		})
	}
}

func TestTerminalCASRetriesAreBoundedAndPreserveDurableWinner(t *testing.T) {
	for _, tc := range []struct {
		name      string
		conflicts int
		attempts  int
		status    subagentbatch.BatchStatus
	}{
		{name: "heartbeat-only", conflicts: 1, attempts: 2, status: subagentbatch.BatchCompleted},
		{name: "retry-limit", conflicts: 3, attempts: 3, status: subagentbatch.BatchRunning},
		{name: "durable-winner", conflicts: 1, attempts: 1, status: subagentbatch.BatchCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			winnerSummary, err := json.Marshal(subagentbatch.BatchSummary{
				BatchID: "terminal-cas", Status: subagentbatch.BatchCanceled,
				TaskCount: 1, CompletedCount: 1, ElapsedMillis: 991, ErrorClass: "canceled",
			})
			require.NoError(t, err)
			store := &beforeTerminalCASStore{
				BatchStore: testStore(t), remaining: tc.conflicts,
				before: func(batch *subagentbatch.SubagentBatch) {
					now := subagentbatch.Now()
					batch.HeartbeatAt = now
					if tc.name == "heartbeat-only" {
						return
					}
					batch.CancelRequestedAt = &now
					batch.CancelReason = "durable cancellation reason"
					if tc.name == "durable-winner" {
						batch.Status = subagentbatch.BatchCanceled
						batch.OwnerID, batch.FencingToken = "winner-owner", "winner-execution"
						batch.RunningCount, batch.CompletedCount = 0, 1
						batch.ResultSummary = winnerSummary
						batch.ErrorClass, batch.ErrorDetail = "canceled", "durable winner detail"
						batch.FinishedAt = &now
					}
				},
			}
			var terminalEvents []string
			var terminalPayload map[string]interface{}
			coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
				Store: store, Emitter: func(kind string, payload map[string]interface{}) {
					if kind == "subagent.batch.completed" || kind == "subagent.batch.canceled" || kind == "subagent.batch.failed" {
						terminalEvents = append(terminalEvents, kind)
						terminalPayload = payload
					}
				},
			})
			_, err = store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
				BatchID: "terminal-cas", Status: subagentbatch.BatchRunning,
				ParentSessionID: "parent", TaskCount: 1, RunningCount: 1,
				OwnerID: coordinator.coordinatorOwnerID(), FencingToken: "original-execution",
			}, []subagentbatch.SubagentTaskRecord{{TaskID: "a", Status: subagentbatch.TaskRunning}})
			require.NoError(t, err)
			var runErr error
			if tc.name == "durable-winner" {
				runErr = errors.New("stale worker error must not reach the winner event")
			}
			coordinator.finalizeBatch(ctx, subagentbatch.ExecutionClaim{BatchID: "terminal-cas", OwnerID: coordinator.coordinatorOwnerID(), FencingToken: "original-execution"}, BatchStartOptions{ParentSessionID: "parent"},
				[]SubagentTask{{ID: "a"}}, []SubagentResult{{ID: "a", Success: true, Summary: "completed evidence"}}, runErr)
			batch, err := store.GetBatch(ctx, "terminal-cas")
			require.NoError(t, err)
			require.Equal(t, tc.attempts, store.attempts)
			require.Equal(t, tc.status, batch.Status)
			if !tc.status.Terminal() {
				require.Nil(t, batch.FinishedAt)
				require.Empty(t, terminalEvents, "retry exhaustion cannot authorize a terminal notification")
			} else {
				require.Equal(t, []string{"subagent.batch." + string(tc.status)}, terminalEvents)
				require.NotNil(t, batch.FinishedAt)
			}
			if tc.name == "durable-winner" {
				require.Equal(t, "winner-owner", batch.OwnerID)
				require.Equal(t, "winner-execution", batch.FencingToken)
				require.Equal(t, winnerSummary, []byte(batch.ResultSummary))
				require.Equal(t, "durable winner detail", batch.ErrorDetail)
				require.Equal(t, int64(991), terminalPayload["elapsed_ms"])
				require.Equal(t, batch.CancelReason, terminalPayload["cancel_reason"])
				require.Equal(t, batch.CancelRequestedAt, terminalPayload["cancel_requested_at"])
				require.NotContains(t, terminalPayload, "error")
			}
			task, err := store.GetTask(ctx, "terminal-cas", "a")
			require.NoError(t, err)
			require.Equal(t, subagentbatch.TaskSucceeded, task.Status)
			require.Contains(t, string(task.ResultSummary), "completed evidence")
		})
	}
}
