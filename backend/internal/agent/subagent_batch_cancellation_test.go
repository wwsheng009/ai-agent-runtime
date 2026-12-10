package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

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
	require.NoError(t, requester.CancelTask(context.Background(), batch.BatchID, "reader-0", "close only A"))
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

func TestCancelTaskIdleParkedKeepsSiblingAndCompletedCapsule(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	now := subagentbatch.Now()
	doneCapsule := []byte(`{"task_id":"done","success":true,"summary":"already complete"}`)
	parkCapsule := []byte(`{"task_id":"b","session_id":"child-b","summary":"waiting for nested evidence"}`)
	_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "parked-cancel", Status: subagentbatch.BatchParked, TaskCount: 3,
		ParentSessionID: "parent", ExecutionMode: subagentbatch.ExecutionModeBackground,
		CreatedAt: now, UpdatedAt: now, Version: 1,
	}, []subagentbatch.SubagentTaskRecord{
		{TaskID: "a", Status: subagentbatch.TaskParked, OrderIndex: 0, UpdatedAt: now, Version: 1},
		{TaskID: "b", ChildSessionID: "child-b", Status: subagentbatch.TaskParked, OrderIndex: 1, ResultSummary: parkCapsule, UpdatedAt: now, Version: 1},
		{TaskID: "done", Status: subagentbatch.TaskSucceeded, OrderIndex: 2, ResultSummary: doneCapsule, UpdatedAt: now, Version: 1},
	})
	require.NoError(t, err)
	// CreateBatch intentionally starts without result capsules. Seed existing
	// execution evidence through the same update boundary as a parked worker.
	for id, capsule := range map[string][]byte{"b": parkCapsule, "done": doneCapsule} {
		_, err = store.UpdateTask(ctx, "parked-cancel", id, 1, func(task *subagentbatch.SubagentTaskRecord) {
			task.ResultSummary = capsule
		})
		require.NoError(t, err)
	}
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, c.CancelTask(ctx, "parked-cancel", "a", "close A"))
	batch, err := store.GetBatch(ctx, "parked-cancel")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchParked, batch.Status)
	require.Nil(t, batch.FinishedAt)
	require.Nil(t, batch.CancelRequestedAt)
	a, err := store.GetTask(ctx, batch.BatchID, "a")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskCanceled, a.Status)
	b, err := store.GetTask(ctx, batch.BatchID, "b")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskParked, b.Status)
	require.Nil(t, b.FinishedAt)
	var partial subagentbatch.TaskResult
	require.NoError(t, json.Unmarshal(b.ResultSummary, &partial))
	require.Equal(t, "waiting for nested evidence", partial.Summary)
	require.Equal(t, "child-b", partial.SessionID)
	require.Equal(t, parkCapsule, b.ResultSummary, "untouched partial evidence stays byte-for-byte intact")
	done, err := store.GetTask(ctx, batch.BatchID, "done")
	require.NoError(t, err)
	require.Equal(t, doneCapsule, done.ResultSummary)
	require.NoError(t, c.Cancel(ctx, batch.BatchID, "close remainder"))
	term := waitTerminal(t, store, batch.BatchID)
	require.Equal(t, subagentbatch.BatchCanceled, term.Status)
	require.Equal(t, 2, term.CanceledCount)
	require.Equal(t, 1, term.CompletedCount)
}

func TestCancelTaskMixedParkedCohortDoesNotFailReadySibling(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "mixed-cancel", Status: subagentbatch.BatchParked, TaskCount: 2,
	}, []subagentbatch.SubagentTaskRecord{
		{TaskID: "a", Status: subagentbatch.TaskParked},
		{TaskID: "b", Status: subagentbatch.TaskReady},
	})
	require.NoError(t, err)
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, c.CancelTask(ctx, "mixed-cancel", "a", "close A"))
	b, err := store.GetTask(ctx, "mixed-cancel", "b")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskReady, b.Status)
	require.Nil(t, b.FinishedAt)
	batch, err := store.GetBatch(ctx, "mixed-cancel")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchParked, batch.Status)
	require.Empty(t, batch.OwnerID)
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
	require.NoError(t, remote.Cancel(context.Background(), batch.BatchID, "remote close"))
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
			_, err = s.BatchStore.UpdateBatch(ctx, id, current.Version, s.before)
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
			var terminalEvents []string
			coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
				Store: store, Emitter: func(kind string, _ map[string]interface{}) {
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
			coordinator.finalizeBatch(ctx, "cancel-terminal", BatchStartOptions{ParentSessionID: "parent"},
				[]SubagentTask{{ID: "a"}}, []SubagentResult{{ID: "a", Success: true, Summary: "completed evidence"}}, nil)
			batch, err := store.GetBatch(ctx, "cancel-terminal")
			require.NoError(t, err)
			require.NotNil(t, batch.CancelRequestedAt)
			if takeover {
				require.Equal(t, subagentbatch.BatchRunning, batch.Status)
				require.Equal(t, "next-execution", batch.FencingToken)
				require.Nil(t, batch.FinishedAt)
				require.Empty(t, terminalEvents, "the stale worker cannot settle a replacement execution")
			} else {
				require.Equal(t, subagentbatch.BatchCanceled, batch.Status)
				require.NotNil(t, batch.FinishedAt)
				require.Equal(t, []string{"subagent.batch.canceled"}, terminalEvents)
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
			coordinator.finalizeBatch(ctx, "terminal-cas", BatchStartOptions{ParentSessionID: "parent"},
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
