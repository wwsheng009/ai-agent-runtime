package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// fakeExecutor is a minimal subagentExecutor seam for coordinator tests. It
// fires the scheduler's task lifecycle events and returns canned results,
// letting us assert on durable batch lifecycle without spawning real children.
type fakeExecutor struct {
	results []SubagentResult
	runErr  error

	// started is closed once RunChildren reaches the point where cancel can
	// take effect; used by the cancel test to sequence the worker.
	started chan struct{}

	// release, when non-nil, makes RunChildren block until ctx is done or the
	// channel is closed. Used to simulate a long-running worker.
	release chan struct{}

	// done, when non-nil, is closed once RunChildren returns so tests can wait
	// for the worker (and thus finalizeBatch) to finish before asserting the
	// durable task/batch states.
	done chan struct{}

	mu      sync.Mutex
	seenOpt SubagentRunOptions
}

type stubbornExecutor struct {
	started chan struct{}
	release chan struct{}
}

func (f *stubbornExecutor) RunChildren(_ context.Context, _ SubagentRunOptions, _ []SubagentTask) ([]SubagentResult, error) {
	close(f.started)
	<-f.release
	return nil, nil
}

func (f *fakeExecutor) RunChildren(ctx context.Context, options SubagentRunOptions, tasks []SubagentTask) ([]SubagentResult, error) {
	f.mu.Lock()
	f.seenOpt = options
	f.mu.Unlock()
	if f.done != nil {
		defer close(f.done)
	}
	for _, task := range tasks {
		options.notifyTaskEvent(task.ID, "started")
		for _, result := range f.results {
			if result.ID == task.ID && strings.TrimSpace(result.SessionID) != "" {
				options.notifyTaskBound(task.ID, result.SessionID)
			}
		}
	}
	if f.started != nil {
		close(f.started)
	}
	if f.release != nil {
		select {
		case <-ctx.Done():
		case <-f.release:
		}
	}
	for _, task := range tasks {
		options.notifyTaskEvent(task.ID, "completed")
	}
	return f.results, f.runErr
}

func testStore(t *testing.T) subagentbatch.BatchStore {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(nil)
	if err != nil {
		t.Fatalf("NewSQLiteBatchStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func waitTerminal(t *testing.T, store subagentbatch.BatchStore, batchID string) *subagentbatch.SubagentBatch {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, err := store.GetBatch(context.Background(), batchID)
		if err != nil {
			t.Fatalf("GetBatch(%s): %v", batchID, err)
		}
		if b != nil && b.Status.Terminal() {
			return b
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("batch %s did not reach terminal state in time", batchID)
	return nil
}

func TestBatchMailboxPublishesBeforeSiblingFinishes(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	release := make(chan struct{}, 1)
	provider := &BlockingLLMProvider{name: "mailbox-order", release: release}
	scheduler := NewSubagentScheduler(blockingChildParent(t, provider), SubagentSchedulerConfig{MaxConcurrent: 2, MaxDepth: 1})
	coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store, Scheduler: scheduler})
	defer coordinator.Shutdown(context.Background(), "test cleanup")
	defer close(release)
	batch, err := coordinator.StartBackground(ctx, BatchStartOptions{
		ParentSessionID: "parent", ParentTurnID: "turn", ExecutionMode: subagentbatch.ExecutionModeBackground,
	}, readerTasks("reader", 2))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return provider.RequestCount() == 2 }, 5*time.Second, 10*time.Millisecond)
	mailbox := agentmailbox.NewMemoryStore()
	relay := agentmailbox.Relay{Mailbox: mailbox, Outbox: agentmailboxadapter.NewChildReportOutboxBridge(store.(subagentbatch.ChildReportOutboxStore))}
	release <- struct{}{}
	require.Eventually(t, func() bool {
		pass, err := relay.RunOnce(ctx)
		return err == nil && pass.Published == 1
	}, 3*time.Second, 10*time.Millisecond)
	first, err := mailbox.ReadAfter(ctx, "parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, first, 1)
	require.Equal(t, agentmailbox.StatusCompleted, first[0].Status)
	require.Contains(t, first[0].Summary, "Expert child summary")
	live, err := store.GetBatch(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchRunning, live.Status)
	parent := agentcoord.NewParentCoordinator(mailbox)
	parent.Required = func(ctx context.Context, sessionID, turnID string) ([]string, error) {
		return subagentbatch.ListRequiredTaskIDsForTurn(ctx, store, sessionID, turnID)
	}
	decision, err := parent.TurnDecision(ctx, "parent", "turn")
	require.NoError(t, err)
	require.False(t, decision.Finalize)
	require.Len(t, decision.Pending, 1)
	require.Equal(t, []string{first[0].TaskID}, decision.MissingResults)
	require.NoError(t, parent.Ack(ctx, "parent", first[0].Seq))
	decision, err = parent.TurnDecision(ctx, "parent", "turn")
	require.NoError(t, err)
	require.False(t, decision.Finalize)
	require.Zero(t, decision.WakeSeq)
	release <- struct{}{}
	term := waitTerminal(t, store, batch.BatchID)
	require.Equal(t, 2, term.CompletedCount)
	pass, err := relay.RunOnce(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, pass.Published)
	all, err := mailbox.ReadAfter(ctx, "parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.ElementsMatch(t, []string{"reader-0", "reader-1"}, []string{all[0].TaskID, all[1].TaskID})
	decision, err = parent.TurnDecision(ctx, "parent", "turn")
	require.NoError(t, err)
	require.False(t, decision.Finalize)
	require.Equal(t, []string{all[1].TaskID}, decision.MissingResults)
	require.NoError(t, parent.Ack(ctx, "parent", all[1].Seq))
	decision, err = parent.TurnDecision(ctx, "parent", "turn")
	require.NoError(t, err)
	require.True(t, decision.Finalize)
}

type failFirstBatchResultStore struct {
	subagentbatch.BatchStore
	writes atomic.Int32
}

func (store *failFirstBatchResultStore) RecordTaskResult(ctx context.Context, batchID, taskID string, version int64, status subagentbatch.TaskStatus, result *subagentbatch.TaskResult) error {
	if store.writes.Add(1) == 1 {
		return fmt.Errorf("result store temporarily unavailable")
	}
	return store.BatchStore.RecordTaskResult(ctx, batchID, taskID, version, status, result)
}

func TestBatchMailboxRetriesEarlyWriteAtSettlement(t *testing.T) {
	ctx := t.Context()
	store := &failFirstBatchResultStore{BatchStore: testStore(t)}
	coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	defer coordinator.Shutdown(context.Background(), "cleanup")
	coordinator.executor = cancellationExecutorFunc(func(_ context.Context, options SubagentRunOptions, tasks []SubagentTask) ([]SubagentResult, error) {
		report := SubagentResult{ID: tasks[0].ID, Success: true, Summary: "stable"}
		options.notifyTaskEvent(tasks[0].ID, "started")
		options.notifyStableTaskResult(tasks[0], report)
		return []SubagentResult{report}, nil
	})
	batch, err := coordinator.StartBackground(ctx, BatchStartOptions{
		ParentSessionID: "parent", ParentTurnID: "turn", ExecutionMode: subagentbatch.ExecutionModeBackground,
	}, readerTasks("reader", 1))
	require.NoError(t, err)
	term := waitTerminal(t, store, batch.BatchID)
	require.Equal(t, subagentbatch.BatchCompleted, term.Status)
	require.EqualValues(t, 2, store.writes.Load())
	pending, err := store.BatchStore.(subagentbatch.ChildReportOutboxStore).ListPendingChildReports(ctx, time.Now().UTC(), 10)
	require.NoError(t, err)
	require.Len(t, pending, 1)
}

func TestBatchMailboxDefersUnverifiedWriterPatches(t *testing.T) {
	var published []string
	options := SubagentRunOptions{onTaskResult: func(task SubagentTask, result SubagentResult) {
		published = append(published, task.ID)
	}}
	options.notifyStableTaskResult(SubagentTask{ID: "writer"}, SubagentResult{Patches: []FilePatch{{}}})
	options.notifyStableTaskResult(SubagentTask{ID: "plain"}, SubagentResult{Success: true, Summary: "done"})
	require.Equal(t, []string{"plain"}, published)
}

func TestStartBackgroundRunsToTerminal(t *testing.T) {
	store := testStore(t)
	exec := &fakeExecutor{
		results: []SubagentResult{
			{ID: "t1", Role: "researcher", SessionID: "child-1", Success: true, Summary: "investigated"},
		},
	}
	var mu sync.Mutex
	var events []string
	emitter := func(evt string, _ map[string]interface{}) {
		mu.Lock()
		events = append(events, evt)
		mu.Unlock()
	}

	c := &SubagentBatchCoordinator{
		store:    store,
		executor: exec,
		emitter:  emitter,
		deadline: time.Minute,
		cancels:  make(map[string]context.CancelFunc),
	}

	batch, err := c.StartBackground(context.Background(), BatchStartOptions{
		TraceID:         "trace-1",
		ParentSessionID: "session-1",
		ParentTurnID:    "turn-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "t1", Role: "researcher", Goal: "investigate"}})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	if batch.BatchID == "" {
		t.Fatalf("StartBackground returned empty batch id")
	}
	if batch.ExecutionMode != subagentbatch.ExecutionModeBackground {
		t.Errorf("execution mode = %s, want background", batch.ExecutionMode)
	}

	term := waitTerminal(t, store, batch.BatchID)
	if term.Status != subagentbatch.BatchCompleted {
		t.Errorf("terminal status = %s, want completed", term.Status)
	}
	if term.CompletedCount != 1 {
		t.Errorf("completed_count = %d, want 1", term.CompletedCount)
	}

	// The worker must have mirrored status into the store and persisted results.
	recs, err := store.ListTasks(context.Background(), batch.BatchID)
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(recs) != 1 || recs[0].Status != subagentbatch.TaskSucceeded {
		t.Errorf("task records = %+v, want one succeeded task", recs)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{"subagent.batch.started", "subagent.task.started", "subagent.task.completed", "subagent.batch.completed"} {
		if !containsEvent(events, want) {
			t.Errorf("events %v missing %s", events, want)
		}
	}
}

func TestTerminalPayloadCarriesSynthesisPacket(t *testing.T) {
	store := testStore(t)
	exec := &fakeExecutor{
		results: []SubagentResult{
			{
				ID:        "t1",
				SessionID: "child-1",
				Success:   true,
				Summary:   "first result",
				Route: subagentRouteReceipt{
					Provider:        "magpie",
					Model:           "workbuddy-ai/deepseek-v4.1-flash",
					ReasoningEffort: "max",
					Warnings:        []string{"reasoning_effort_unsupported_ignored"},
				},
			},
			{
				ID:        "t2",
				SessionID: "child-2",
				Success:   false,
				Error:     "boom",
				Summary:   "partial result",
			},
		},
	}
	payloadCh := make(chan map[string]interface{}, 1)
	c := &SubagentBatchCoordinator{
		store:    store,
		executor: exec,
		emitter: func(eventType string, payload map[string]interface{}) {
			if eventType == "subagent.batch.completed" || eventType == "subagent.batch.failed" {
				payloadCh <- payload
			}
		},
		deadline: time.Minute,
		cancels:  make(map[string]context.CancelFunc),
	}
	batch, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "session-1",
		ParentTurnID:    "turn-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{
		{ID: "t1", Goal: "first"},
		{ID: "t2", Goal: "second"},
	})
	require.NoError(t, err)
	waitTerminal(t, store, batch.BatchID)
	directPacket := c.buildSynthesisPacket(context.Background(), batch)
	require.NotNil(t, directPacket, "coordinator must build a synthesis packet from the terminal task ledger")

	var payload map[string]interface{}
	select {
	case payload = <-payloadCh:
	case <-time.After(5 * time.Second):
		t.Fatal("terminal payload was not emitted")
	}
	packet, ok := payload["synthesis_packet"].(*toolbroker.SynthesisPacket)
	require.True(t, ok, "terminal payload must carry a synthesis packet: %#v", payload["synthesis_packet"])
	require.Equal(t, batch.BatchID, packet.BatchID)
	require.Equal(t, 2, packet.TaskCount)
	require.Equal(t, 1, packet.CompletedCount)
	require.Equal(t, 1, packet.FailedCount)
	require.Equal(t, toolbroker.ContinueParentWorkNextAction, packet.NextAction)
	require.Equal(t, toolbroker.ContinueParentWorkNextAction, payload["next_action"])
	require.ElementsMatch(t, []string{"t1", "t2"}, packet.CompletionOrder)
	require.Len(t, packet.Children, 2)
	children := make(map[string]toolbroker.SynthesisChildResult, len(packet.Children))
	for _, child := range packet.Children {
		children[child.TaskID] = child
	}
	require.Equal(t, "first result", children["t1"].Summary)
	require.Equal(t, []string{"reasoning_effort_unsupported_ignored"}, children["t1"].RouteWarnings)
	require.Equal(t, "boom", children["t2"].Error)
}

func TestStartBackgroundCancel(t *testing.T) {
	store := testStore(t)
	exec := &fakeExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
		done:    make(chan struct{}),
	}
	var mu sync.Mutex
	var events []string
	terminalCanceled := make(chan struct{})
	emitter := func(evt string, payload map[string]interface{}) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, evt)
		// The terminal canceled event emitted by finalizeBatch is the dedup
		// target: it must appear exactly once and carry the cancel metadata.
		if evt == "subagent.batch.canceled" && payload["status"] == "canceled" && payload["cancel_reason"] == "user abort" {
			select {
			case <-terminalCanceled:
			default:
				close(terminalCanceled)
			}
		}
	}
	c := &SubagentBatchCoordinator{
		store:    store,
		executor: exec,
		emitter:  emitter,
		deadline: time.Minute,
		cancels:  make(map[string]context.CancelFunc),
	}

	batch, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "session-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "t1", Role: "researcher", Goal: "g"}})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}

	select {
	case <-exec.started:
	case <-time.After(5 * time.Second):
		t.Fatalf("worker never started")
	}

	if err := c.Cancel(context.Background(), batch.BatchID, "user abort"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	// Wait until the worker has returned and finalizeBatch has persisted before
	// asserting on the durable task state.
	select {
	case <-exec.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("worker did not finish after cancel")
	}
	// M4: the single terminal canceled event must be emitted by finalizeBatch.
	select {
	case <-terminalCanceled:
	case <-time.After(5 * time.Second):
		t.Fatalf("terminal canceled event never emitted")
	}

	term := waitTerminal(t, store, batch.BatchID)
	if term.Status != subagentbatch.BatchCanceled {
		t.Errorf("terminal status = %s, want canceled", term.Status)
	}
	if term.CancelRequestedAt == nil || term.CancelReason != "user abort" {
		t.Errorf("cancel metadata not persisted: reason=%q requested=%v", term.CancelReason, term.CancelRequestedAt)
	}

	// Tasks that never produced a report must be durably classified as canceled,
	// not failed, so the task records agree with the terminal batch status and
	// CanceledCount is reflected in the summary.
	recs, err := store.ListTasks(context.Background(), batch.BatchID)
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(recs) != 1 || recs[0].Status != subagentbatch.TaskCanceled {
		t.Errorf("task records = %+v, want one canceled task", recs)
	}

	// L3: cancellation intent becomes terminal only after worker settlement,
	// including the final ResultSummary and durable task counts.
	if len(term.ResultSummary) == 0 {
		t.Errorf("canceled batch did not persist a result summary")
	} else {
		var sum subagentbatch.BatchSummary
		if err := json.Unmarshal(term.ResultSummary, &sum); err != nil {
			t.Errorf("unmarshal result summary: %v", err)
		} else if sum.Status != subagentbatch.BatchCanceled || sum.CanceledCount != 1 {
			t.Errorf("result summary = %+v, want canceled with CanceledCount=1", sum)
		}
	}

	// Cancel is idempotent for terminal batches (no error).
	if err := c.Cancel(context.Background(), batch.BatchID, "again"); err != nil {
		t.Errorf("second Cancel: %v", err)
	}

	// M4: subagent.batch.canceled must be emitted exactly once (before the fix,
	// both Cancel() and finalizeBatch emitted it, yielding two same-name events).
	mu.Lock()
	canceledEvents := 0
	for _, evt := range events {
		if evt == "subagent.batch.canceled" {
			canceledEvents++
		}
	}
	mu.Unlock()
	if canceledEvents != 1 {
		t.Errorf("subagent.batch.canceled emitted %d times, want exactly one", canceledEvents)
	}
}

func TestCancelQueuedBatchBeforeWorkerAdmissionFinalizesOnce(t *testing.T) {
	store := testStore(t)
	now := subagentbatch.Now()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		ParentSessionID: "parent-queued-cancel",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchQueued,
		TaskCount:       2,
		QueuedCount:     2,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		BatchDeadline:   now.Add(time.Hour),
		Version:         1,
	}
	tasks := []subagentbatch.SubagentTaskRecord{
		{TaskID: "queued-a", BatchID: batch.BatchID, Status: subagentbatch.TaskPending, OrderIndex: 0, UpdatedAt: now, Version: 1},
		{TaskID: "queued-b", BatchID: batch.BatchID, Status: subagentbatch.TaskReady, OrderIndex: 1, UpdatedAt: now, Version: 1},
	}
	if created, err := store.CreateBatch(context.Background(), batch, tasks); err != nil || !created {
		t.Fatalf("CreateBatch: created=%v err=%v", created, err)
	}

	var mu sync.Mutex
	var events []string
	var deliveries int
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
		Store: store,
		Emitter: func(eventType string, _ map[string]interface{}) {
			mu.Lock()
			events = append(events, eventType)
			mu.Unlock()
		},
		TerminalSink: func(_ context.Context, notification BatchTerminalNotification) BatchTerminalDelivery {
			mu.Lock()
			deliveries++
			mu.Unlock()
			return BatchTerminalDelivery{
				Status:      BatchTerminalDeliveryPersisted,
				DeliveryKey: notification.DeliveryKey,
			}
		},
	})
	// Admission registers a cancel function before the worker can claim the
	// durable row. Exercise that narrow state explicitly: Cancel must still
	// finalize the unowned queued batch rather than assuming a worker will do
	// it later.
	c.mu.Lock()
	c.cancels[batch.BatchID] = func() {}
	c.mu.Unlock()

	if err := c.Cancel(context.Background(), batch.BatchID, "queued abort"); err != nil {
		t.Fatalf("Cancel queued batch: %v", err)
	}
	got, err := store.GetBatch(context.Background(), batch.BatchID)
	if err != nil || got == nil || got.Status != subagentbatch.BatchCanceled {
		t.Fatalf("batch after cancel: got=%+v err=%v", got, err)
	}
	records, err := store.ListTasks(context.Background(), batch.BatchID)
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("task count = %d, want 2", len(records))
	}
	for _, record := range records {
		if record.Status != subagentbatch.TaskCanceled {
			t.Errorf("task %s status = %s, want canceled", record.TaskID, record.Status)
		}
	}
	if got.CanceledCount != 2 || got.QueuedCount != 0 || got.RunningCount != 0 {
		t.Errorf("batch counts = queued=%d running=%d canceled=%d, want 0/0/2", got.QueuedCount, got.RunningCount, got.CanceledCount)
	}

	if err := c.Cancel(context.Background(), batch.BatchID, "duplicate abort"); err != nil {
		t.Fatalf("duplicate Cancel: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	canceledEvents := 0
	for _, eventType := range events {
		if eventType == "subagent.batch.canceled" {
			canceledEvents++
		}
	}
	if canceledEvents != 1 || deliveries != 1 {
		t.Errorf("terminal events=%d deliveries=%d, want exactly one each; events=%v", canceledEvents, deliveries, events)
	}
}

func TestStartBackgroundDeadlineMarksTaskTimedOut(t *testing.T) {
	store := testStore(t)
	exec := &fakeExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
		done:    make(chan struct{}),
	}
	c := &SubagentBatchCoordinator{
		store:    store,
		executor: exec,
		deadline: time.Minute,
		cancels:  make(map[string]context.CancelFunc),
	}

	batch, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "session-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		BatchDeadline:   time.Now().Add(150 * time.Millisecond),
	}, []SubagentTask{{ID: "t1", Role: "researcher", Goal: "g"}})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}

	// Wait for the worker to observe the deadline before asserting, so the
	// task is not still mid-transition.
	select {
	case <-exec.started:
	case <-time.After(5 * time.Second):
		t.Fatalf("worker never started")
	}

	// Wait for the worker to observe the deadline and finalize before asserting.
	select {
	case <-exec.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("worker did not finish after deadline")
	}

	term := waitTerminal(t, store, batch.BatchID)
	if term.Status != subagentbatch.BatchTimedOut {
		t.Errorf("terminal status = %s, want timed_out", term.Status)
	}
	recs, err := store.ListTasks(context.Background(), batch.BatchID)
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(recs) != 1 || recs[0].Status != subagentbatch.TaskTimedOut {
		t.Errorf("task records = %+v, want one timed_out task", recs)
	}
}

func TestStartBackgroundRejectsMissingSchedulerBeforePersist(t *testing.T) {
	store := testStore(t)
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	_, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "session-no-scheduler",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "t1", Role: "researcher", Goal: "should not queue"}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "scheduler is not configured")
	batches, listErr := store.ListBatches(context.Background(), subagentbatch.BatchFilter{ParentSessionID: "session-no-scheduler"})
	require.NoError(t, listErr)
	require.Empty(t, batches)
}

func TestStartBackgroundAfterError(t *testing.T) {
	store := testStore(t)
	exec := &fakeExecutor{runErr: context.DeadlineExceeded}
	c := &SubagentBatchCoordinator{
		store:    store,
		executor: exec,
		deadline: time.Minute,
		cancels:  make(map[string]context.CancelFunc),
	}
	batch, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "session-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "t1", Role: "researcher", Goal: "g"}})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	term := waitTerminal(t, store, batch.BatchID)
	if term.Status != subagentbatch.BatchFailed {
		t.Errorf("terminal status = %s, want failed", term.Status)
	}
}

// TestStartBackgroundWithoutDeadlineLeavesBatchUnbounded pins the 2026-10-29
// behavior: a background batch without an explicit batch deadline has no
// wall-clock deadline. The parent owns convergence (subagent_close/cancel);
// the old implicit 30m default killed long audits mid-flight.
func TestStartBackgroundWithoutDeadlineLeavesBatchUnbounded(t *testing.T) {
	store := testStore(t)
	exec := &fakeExecutor{results: []SubagentResult{{ID: "t1", Success: true, Summary: "ok"}}}
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	c.executor = exec

	batch, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "session-unbounded",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "t1", Role: "researcher", Goal: "long audit"}})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	if !batch.BatchDeadline.IsZero() {
		t.Fatalf("batch deadline = %v, want no wall-clock deadline", batch.BatchDeadline)
	}
	_ = c.Shutdown(context.Background(), "test complete")
}

func TestStartBackgroundIdempotency(t *testing.T) {
	store := testStore(t)
	exec := &fakeExecutor{
		results: []SubagentResult{{ID: "t1", Success: true}},
	}
	c := &SubagentBatchCoordinator{
		store:    store,
		executor: exec,
		deadline: time.Minute,
		cancels:  make(map[string]context.CancelFunc),
	}
	opts := BatchStartOptions{
		ParentSessionID: "session-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		IdempotencyKey:  "idem-42",
	}
	tasks := []SubagentTask{{ID: "t1", Role: "researcher", Goal: "g"}}

	first, err := c.StartBackground(context.Background(), opts, tasks)
	if err != nil {
		t.Fatalf("first StartBackground: %v", err)
	}
	replay, err := c.StartBackground(context.Background(), opts, tasks)
	if err != nil {
		t.Fatalf("replay StartBackground: %v", err)
	}
	if replay.BatchID != first.BatchID {
		t.Errorf("replay batch id %q != first %q", replay.BatchID, first.BatchID)
	}
	// Only one durable batch exists for the key.
	batches, err := store.ListBatches(context.Background(), subagentbatch.BatchFilter{
		ParentSessionID: "session-1",
		Limit:           10,
	})
	if err != nil {
		t.Fatalf("ListBatches: %v", err)
	}
	if len(batches) != 1 {
		t.Errorf("ListBatches len = %d, want 1 (idempotent replay)", len(batches))
	}
}

func TestStartBackgroundWithoutExecutor(t *testing.T) {
	store := testStore(t)
	c := &SubagentBatchCoordinator{
		store:    store,
		executor: nil,
		deadline: time.Minute,
		cancels:  make(map[string]context.CancelFunc),
	}
	_, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "session-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "t1", Role: "researcher", Goal: "g"}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "scheduler is not configured")
	batches, listErr := store.ListBatches(context.Background(), subagentbatch.BatchFilter{ParentSessionID: "session-1"})
	require.NoError(t, listErr)
	require.Empty(t, batches)
}

func TestRecoverStaleBatchMarksOrphanedAndDeliversTerminal(t *testing.T) {
	store := testStore(t)
	now := subagentbatch.Now().Add(-time.Hour)
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		ParentSessionID: "parent-recovery",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		QueuedCount:     1,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		BatchDeadline:   subagentbatch.Now().Add(time.Hour),
		Version:         1,
	}
	tasks := []subagentbatch.SubagentTaskRecord{{
		TaskID: "task-recovery", BatchID: batch.BatchID, Status: subagentbatch.TaskRunning,
		Role: "reviewer", OrderIndex: 0, UpdatedAt: now, Version: 1,
	}}
	created, err := store.CreateBatch(context.Background(), batch, tasks)
	if err != nil || !created {
		t.Fatalf("CreateBatch: created=%v err=%v", created, err)
	}
	var delivered []agentTerminalTestDelivery
	var projected []BatchTerminalLifecycle
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
		Store: store,
		LifecycleProjector: func(_ context.Context, event BatchTerminalLifecycle) error {
			projected = append(projected, event)
			return nil
		},
		TerminalSink: func(_ context.Context, notification BatchTerminalNotification) BatchTerminalDelivery {
			delivered = append(delivered, agentTerminalTestDelivery{EventType: notification.EventType, Key: notification.DeliveryKey})
			return BatchTerminalDelivery{Status: BatchTerminalDeliveryPersisted, DeliveryKey: notification.DeliveryKey}
		},
	})
	changed, err := c.RecoverStaleBatches(context.Background(), 0, "parent-recovery", 10)
	if err != nil || changed != 1 {
		t.Fatalf("RecoverStaleBatches: changed=%d err=%v", changed, err)
	}
	got, err := store.GetBatch(context.Background(), batch.BatchID)
	if err != nil || got.Status != subagentbatch.BatchOrphaned {
		t.Fatalf("recovered batch: got=%+v err=%v", got, err)
	}
	if len(delivered) != 1 || delivered[0].EventType != "subagent.batch.orphaned" {
		t.Fatalf("terminal delivery = %#v", delivered)
	}
	if len(projected) != 1 || projected[0].Status != subagentbatch.BatchOrphaned {
		t.Fatalf("terminal projection = %#v", projected)
	}
}

func TestRecoverStaleBatchesSettlesParkedWholeBatchCancellation(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	now := subagentbatch.Now()
	batch := &subagentbatch.SubagentBatch{
		BatchID: "parked-whole-cancel", ParentSessionID: "parent-parked-cancel",
		ExecutionMode: subagentbatch.ExecutionModeBackground, Status: subagentbatch.BatchParked,
		TaskCount: 2, CreatedAt: now, UpdatedAt: now, HeartbeatAt: now, Version: 1,
	}
	created, err := store.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{
		{TaskID: "a", BatchID: batch.BatchID, Status: subagentbatch.TaskParked, Version: 1, UpdatedAt: now},
		{TaskID: "b", BatchID: batch.BatchID, Status: subagentbatch.TaskParked, Version: 1, UpdatedAt: now},
	})
	require.NoError(t, err)
	require.True(t, created)

	coordinator := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	require.NoError(t, coordinator.RequestCancel(ctx, batch.BatchID, "cancel parked batch"))
	changed, err := coordinator.RecoverStaleBatches(ctx, 0, batch.ParentSessionID, 10)
	require.NoError(t, err)
	require.Equal(t, 1, changed)

	got, err := store.GetBatch(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchCanceled, got.Status)
	require.NotNil(t, got.FinishedAt)
	for _, taskID := range []string{"a", "b"} {
		task, getErr := store.GetTask(ctx, batch.BatchID, taskID)
		require.NoError(t, getErr)
		require.Equal(t, subagentbatch.TaskCanceled, task.Status)
	}
}

func TestReplayTerminalDeliveryRetriesAfterSinkFailure(t *testing.T) {
	store := testStore(t)
	now := subagentbatch.Now()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		ParentSessionID: "parent-replay",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       1,
		CompletedCount:  1,
		CreatedAt:       now,
		UpdatedAt:       now,
		FinishedAt:      &now,
		HeartbeatAt:     now,
		BatchDeadline:   now.Add(time.Hour),
		Version:         1,
	}
	if created, err := store.CreateBatch(context.Background(), batch, []subagentbatch.SubagentTaskRecord{{
		TaskID: "task-replay", BatchID: batch.BatchID, Status: subagentbatch.TaskSucceeded,
		Role: "researcher", OrderIndex: 0, UpdatedAt: now, Version: 1,
	}}); err != nil || !created {
		t.Fatalf("CreateBatch: created=%v err=%v", created, err)
	}
	var attempts int
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
		Store: store,
		// 本用例固定的是 durable replay 契约：投递失败必须留在账本里、由下一次
		// replay 重试。进程内重试由 subagent_batch_terminal_delivery_test.go
		// 覆盖，这里显式只允许一次尝试，让 replay 边界保持可观测。
		TerminalDeliveryAttempts: 1,
		TerminalSink: func(_ context.Context, _ BatchTerminalNotification) BatchTerminalDelivery {
			attempts++
			if attempts == 1 {
				return BatchTerminalDelivery{Status: BatchTerminalDeliveryFailed, Err: fmt.Errorf("temporary mailbox outage")}
			}
			return BatchTerminalDelivery{Status: BatchTerminalDeliveryPersisted}
		},
	})
	first, err := c.ReplayTerminalDeliveries(context.Background(), "parent-replay", 10)
	if err == nil || first.Failed != 1 || attempts != 1 {
		t.Fatalf("first replay = %+v attempts=%d err=%v", first, attempts, err)
	}
	second, err := c.ReplayTerminalDeliveries(context.Background(), "parent-replay", 10)
	if err != nil || second.Delivered != 1 || attempts != 2 {
		t.Fatalf("second replay = %+v attempts=%d err=%v", second, attempts, err)
	}
}

func TestRecoverStaleBatchesLeavesFreshBatchWithoutDeadlineAlone(t *testing.T) {
	store := testStore(t)
	now := subagentbatch.Now()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		ParentSessionID: "parent-fresh",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		Version:         1,
	}
	if created, err := store.CreateBatch(context.Background(), batch, []subagentbatch.SubagentTaskRecord{{
		TaskID: "task-fresh", BatchID: batch.BatchID, Status: subagentbatch.TaskRunning,
		Role: "researcher", OrderIndex: 0, UpdatedAt: now, Version: 1,
	}}); err != nil || !created {
		t.Fatalf("CreateBatch: created=%v err=%v", created, err)
	}
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	changed, err := c.RecoverStaleBatches(context.Background(), time.Minute, "parent-fresh", 10)
	if err != nil || changed != 0 {
		t.Fatalf("RecoverStaleBatches: changed=%d err=%v", changed, err)
	}
	got, err := store.GetBatch(context.Background(), batch.BatchID)
	if err != nil || got == nil || got.Status != subagentbatch.BatchRunning {
		t.Fatalf("fresh batch changed: got=%+v err=%v", got, err)
	}
}

func TestReplayTerminalDeliveriesRequiresParentSession(t *testing.T) {
	store := testStore(t)
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	if _, err := c.ReplayTerminalDeliveries(context.Background(), "", 10); err == nil {
		t.Fatal("empty parent session must fail closed instead of replaying every session")
	}
	if _, err := c.RecoverStaleBatches(context.Background(), 0, "", 10); err == nil {
		t.Fatal("empty parent session recovery must fail closed")
	}
}

func TestReplayTerminalDeliveriesScopesEventsToParentSession(t *testing.T) {
	store := testStore(t)
	now := subagentbatch.Now()
	seed := func(parent, batchID string) {
		finished := now
		batch := &subagentbatch.SubagentBatch{
			BatchID:         batchID,
			ParentSessionID: parent,
			ExecutionMode:   subagentbatch.ExecutionModeBackground,
			Status:          subagentbatch.BatchCompleted,
			TaskCount:       1,
			CompletedCount:  1,
			CreatedAt:       now,
			UpdatedAt:       now,
			FinishedAt:      &finished,
			HeartbeatAt:     now,
			Version:         1,
		}
		created, err := store.CreateBatch(context.Background(), batch, []subagentbatch.SubagentTaskRecord{{
			TaskID: "task-" + batchID, BatchID: batchID, Status: subagentbatch.TaskSucceeded,
			OrderIndex: 0, UpdatedAt: now, Version: 1,
		}})
		if err != nil || !created {
			t.Fatalf("CreateBatch(%s): created=%v err=%v", batchID, created, err)
		}
	}
	seed("parent-a", "batch-a")
	seed("parent-b", "batch-b")

	var emitted []string
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
		Store: store,
		Emitter: func(_ string, payload map[string]interface{}) {
			emitted = append(emitted, payloadString(payload, "batch_id"))
		},
	})
	result, err := c.ReplayTerminalDeliveries(context.Background(), "parent-a", 10)
	if err != nil || result.Delivered != 1 {
		t.Fatalf("replay result=%+v err=%v", result, err)
	}
	if len(emitted) != 1 || emitted[0] != "batch-a" {
		t.Fatalf("replay emitted events outside parent scope: %#v", emitted)
	}
}

func payloadString(payload map[string]interface{}, key string) string {
	if payload == nil {
		return ""
	}
	if value, ok := payload[key].(string); ok {
		return value
	}
	return ""
}

func TestShutdownTimeoutOrphansOnlyOwnedBatches(t *testing.T) {
	store := testStore(t)
	otherNow := subagentbatch.Now()
	other := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		ParentSessionID: "other-parent",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		CreatedAt:       otherNow,
		UpdatedAt:       otherNow,
		HeartbeatAt:     otherNow,
		BatchDeadline:   otherNow.Add(time.Hour),
		Version:         1,
	}
	if created, err := store.CreateBatch(context.Background(), other, []subagentbatch.SubagentTaskRecord{{
		TaskID: "other-task", BatchID: other.BatchID, Status: subagentbatch.TaskRunning,
		Role: "reader", UpdatedAt: otherNow, Version: 1,
	}}); err != nil || !created {
		t.Fatalf("CreateBatch(other): created=%v err=%v", created, err)
	}
	exec := &stubbornExecutor{started: make(chan struct{}), release: make(chan struct{})}
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store})
	c.executor = exec
	owned, err := c.StartBackground(context.Background(), BatchStartOptions{
		ParentSessionID: "owned-parent", ExecutionMode: subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "owned-task", Role: "reader", Goal: "block"}})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	select {
	case <-exec.started:
	case <-time.After(time.Second):
		t.Fatal("owned worker did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := c.Shutdown(ctx, "test shutdown"); err == nil {
		t.Fatal("Shutdown timeout = nil, want context error")
	}
	ownedAfter, err := store.GetBatch(context.Background(), owned.BatchID)
	if err != nil || ownedAfter == nil || ownedAfter.Status != subagentbatch.BatchOrphaned {
		t.Fatalf("owned batch after shutdown: got=%+v err=%v", ownedAfter, err)
	}
	otherAfter, err := store.GetBatch(context.Background(), other.BatchID)
	if err != nil || otherAfter == nil || otherAfter.Status != subagentbatch.BatchRunning {
		t.Fatalf("unowned batch changed: got=%+v err=%v", otherAfter, err)
	}
	taskBefore, err := store.GetTask(context.Background(), owned.BatchID, "owned-task")
	if err != nil || taskBefore == nil {
		t.Fatalf("owned task before late worker release: task=%+v err=%v", taskBefore, err)
	}
	close(exec.release)
	c.workers.Wait()
	taskAfter, err := store.GetTask(context.Background(), owned.BatchID, "owned-task")
	if err != nil || taskAfter == nil {
		t.Fatalf("owned task after late worker release: task=%+v err=%v", taskAfter, err)
	}
	if taskAfter.Status != taskBefore.Status || taskAfter.Version != taskBefore.Version {
		t.Fatalf("late worker mutated orphaned task: before=%+v after=%+v", taskBefore, taskAfter)
	}
}

func TestLateFinalizeAfterRecoveryDoesNotEmitTaskLifecycleEvents(t *testing.T) {
	store := testStore(t)
	now := subagentbatch.Now()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		ParentSessionID: "parent-late-finalize",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		BatchDeadline:   now.Add(time.Hour),
		OwnerID:         "old-coordinator",
		FencingToken:    "old-coordinator/1",
		Version:         1,
	}
	tasks := []subagentbatch.SubagentTaskRecord{{
		TaskID: "late-task", BatchID: batch.BatchID, Status: subagentbatch.TaskRunning,
		OrderIndex: 0, UpdatedAt: now, Version: 1,
	}}
	if created, err := store.CreateBatch(context.Background(), batch, tasks); err != nil || !created {
		t.Fatalf("CreateBatch: created=%v err=%v", created, err)
	}
	current, err := store.GetBatch(context.Background(), batch.BatchID)
	if err != nil {
		t.Fatalf("GetBatch: %v", err)
	}
	if _, err := store.UpdateBatch(context.Background(), batch.BatchID, current.Version, func(b *subagentbatch.SubagentBatch) {
		b.Status = subagentbatch.BatchOrphaned
	}); err != nil {
		t.Fatalf("UpdateBatch(orphaned): %v", err)
	}

	var mu sync.Mutex
	var events []string
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
		Store: store,
		Emitter: func(eventType string, _ map[string]interface{}) {
			mu.Lock()
			events = append(events, eventType)
			mu.Unlock()
		},
	})
	c.finalizeBatch(context.Background(), subagentbatch.ExecutionClaim{BatchID: batch.BatchID, OwnerID: batch.OwnerID, FencingToken: batch.FencingToken}, BatchStartOptions{
		ParentSessionID: "parent-late-finalize",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
	}, []SubagentTask{{ID: "late-task", Role: "reader"}}, []SubagentResult{{
		SessionID: "late-child", Success: true, Summary: "late",
	}}, nil)

	mu.Lock()
	defer mu.Unlock()
	for _, eventType := range events {
		if eventType == "subagent.task.completed" || eventType == "subagent.batch.progress" {
			t.Fatalf("late finalize emitted %q: events=%v", eventType, events)
		}
	}
	got, err := store.GetBatch(context.Background(), batch.BatchID)
	if err != nil || got == nil || got.Status != subagentbatch.BatchOrphaned {
		t.Fatalf("batch after late finalize: got=%+v err=%v", got, err)
	}
}

type agentTerminalTestDelivery struct {
	EventType string
	Key       string
}

func containsEvent(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestSessionIdentityDurableBatchLineage(t *testing.T) {
	batch := &subagentbatch.SubagentBatch{BatchID: "b", ParentSessionID: "p", ParentTurnID: "pt", RootScopeID: "not-root"}
	first := subagentbatch.SubagentTaskRecord{BatchID: "b", TaskID: "t1", Spec: []byte(`{"request_root_id":"root","request_root_turn_id":"rt"}`)}
	second := first
	second.TaskID = "t2"
	_, parent, err := decodeDurableTasks(batch, []subagentbatch.SubagentTaskRecord{first, second})
	require.NoError(t, err)
	require.Equal(t, "root", parent.RootID)
	require.Equal(t, "rt", parent.RootTurnID)
	require.Equal(t, "p", parent.ThreadID)
	require.Equal(t, "pt", parent.TurnID)

	for _, raw := range []string{`{}`, `{"request_root_id":"root","request_root_turn_id":"other"}`, `{"request_root_id":"other","request_root_turn_id":"rt"}`} {
		second.Spec = []byte(raw)
		for _, rows := range [][]subagentbatch.SubagentTaskRecord{{first, second}, {second, first}} {
			tasks, parent, err := decodeDurableTasks(batch, rows)
			require.NoError(t, err)
			require.Len(t, tasks, 2)
			require.Empty(t, parent)
		}
	}
}

// TestBatchTaskSpecRoundTripPreservesForkContext 锁定 §8.3：fork（含 last:N
// 窗口）必须穿过 durable spec 的序列化往返——幂等 admission replay 走
// taskToBatchSpec → spec JSON → subagentTaskFromBatchSpec 重建任务，字段在
// 任一侧丢失都会把 fork 静默降级为 fresh。
func TestBatchTaskSpecRoundTripPreservesForkContext(t *testing.T) {
	task := SubagentTask{ID: "t-window", Goal: "g", Context: SubagentContextFork, ForkMessages: 20}
	spec := taskToBatchSpec(task, "t-window")
	blob, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal spec: %v", err)
	}
	var decoded subagentbatch.TaskSpec
	if err := json.Unmarshal(blob, &decoded); err != nil {
		t.Fatalf("unmarshal spec: %v", err)
	}
	restored := subagentTaskFromBatchSpec(subagentbatch.SubagentTaskRecord{TaskID: "t-window"}, decoded)
	if restored.Context != SubagentContextFork || restored.ForkMessages != 20 {
		t.Fatalf("restored task = %+v, want context=fork fork_messages=20", restored)
	}
	// 未请求 fork 的任务不产生新键（旧 spec 字节级兼容）。
	plain := taskToBatchSpec(SubagentTask{ID: "t-plain", Goal: "g"}, "t-plain")
	plainBlob, err := json.Marshal(plain)
	if err != nil {
		t.Fatalf("marshal plain spec: %v", err)
	}
	if strings.Contains(string(plainBlob), "fork_messages") || strings.Contains(string(plainBlob), `"context"`) {
		t.Fatalf("fresh task spec must not grow fork keys: %s", plainBlob)
	}
}

// TestBatchTaskSpecRoundTripPreservesTaskDefinitionFields 锁定 §13.5 观察收口：
// 幂等 admission replay 重建任务所依赖的完整定义面——agentdef 引用、步数上限、
// 写者并集、只读审计（来源/被剥离工具）、结构化回执契约与 handoff 载荷——必须
// 逐项穿过 durable spec 的序列化往返，否则 replay 会把约束静默放宽或让契约缺失。
func TestBatchTaskSpecRoundTripPreservesTaskDefinitionFields(t *testing.T) {
	task := SubagentTask{
		ID:                    "t-defined",
		Role:                  "writer",
		Goal:                  "apply the verified patch",
		AgentType:             "code-writer",
		MaxTurns:              7,
		ReadOnly:              true, // 便于携带只读审计字段（真实场景多为写任务）
		WritePaths:            []string{"backend/internal/agent", "docs/analysis"},
		ReadOnlySource:        "agentdef:code-writer",
		ReadOnlyFilteredTools: []string{"edit", "write"},
		ReportSchema: map[string]interface{}{
			"type":       "object",
			"required":   []interface{}{"summary"},
			"properties": map[string]interface{}{"summary": map[string]interface{}{"type": "string"}},
		},
		ReportSchemaGranted: true,
		HandoffIn: &Handoff{
			Status:    HandoffComplete,
			Summary:   "patch verified in the previous round",
			Evidence:  []string{"go test ./internal/agent/ 通过", "diff 覆盖 3 个文件"},
			NextSteps: []string{"merge to main"},
			Blocker:   "",
		},
		RouteWarnings: []string{"agentdef_warning:legacy-binding", "fork_messages_ignored_non_positive"},
	}

	spec := taskToBatchSpec(task, task.ID)
	blob, err := json.Marshal(spec)
	require.NoError(t, err)
	for _, key := range []string{
		"agent_type", "max_turns", "write_paths", "read_only_source",
		"read_only_filtered_tools", "report_schema", "report_schema_granted", "handoff_in",
		"route_warnings",
	} {
		require.Contains(t, string(blob), `"`+key+`"`, "durable spec 必须携带定义面字段 %s", key)
	}
	var decoded subagentbatch.TaskSpec
	require.NoError(t, json.Unmarshal(blob, &decoded))

	restored := subagentTaskFromBatchSpec(subagentbatch.SubagentTaskRecord{TaskID: task.ID}, decoded)
	require.Equal(t, task.AgentType, restored.AgentType)
	require.Equal(t, task.MaxTurns, restored.MaxTurns)
	require.Equal(t, task.WritePaths, restored.WritePaths)
	require.Equal(t, task.ReadOnlySource, restored.ReadOnlySource)
	require.Equal(t, task.ReadOnlyFilteredTools, restored.ReadOnlyFilteredTools)
	require.Equal(t, task.ReportSchema, restored.ReportSchema)
	require.Equal(t, task.ReportSchemaGranted, restored.ReportSchemaGranted)
	require.NotNil(t, restored.HandoffIn)
	require.Equal(t, *task.HandoffIn, *restored.HandoffIn)
	require.Equal(t, task.RouteWarnings, restored.RouteWarnings)

	// 别名安全：还原侧拿到的是副本，改写不影响 spec 快照。
	spec.WritePaths[0] = "mutated"
	spec.RouteWarnings[0] = "mutated-warning"
	require.Equal(t, "backend/internal/agent", restored.WritePaths[0])
	require.Equal(t, "agentdef_warning:legacy-binding", restored.RouteWarnings[0])

	// 旧 spec 字节兼容：无告警任务不得增长 route_warnings 键。
	plain := taskToBatchSpec(SubagentTask{ID: "t-plain-warnings", Goal: "g"}, "t-plain-warnings")
	plainBlob, err := json.Marshal(plain)
	require.NoError(t, err)
	require.NotContains(t, string(plainBlob), "route_warnings", "无告警任务 spec 不得新增键")
}
