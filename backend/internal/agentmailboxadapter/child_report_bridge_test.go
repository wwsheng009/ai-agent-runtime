package agentmailboxadapter

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type flakyAdapterMailbox struct {
	*agentmailbox.MemoryStore
	failNext bool
}

func (f *flakyAdapterMailbox) Append(ctx context.Context, msg agentmailbox.Message) (agentmailbox.Message, bool, error) {
	if f.failNext {
		f.failNext = false
		return agentmailbox.Message{}, false, errors.New("mailbox offline")
	}
	return f.MemoryStore.Append(ctx, msg)
}

func newTerminalOutboxLedger(t *testing.T, taskID string) (subagentbatch.BatchStore, subagentbatch.ChildReportOutboxStore) {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batch-outbox.sqlite"),
	})
	if err != nil {
		t.Fatalf("open batch store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch-bridge",
		RootScopeID:     "parent",
		ParentSessionID: "parent",
		ParentTurnID:    "turn-1",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	task := subagentbatch.SubagentTaskRecord{
		TaskID: taskID, BatchID: "batch-bridge", Role: "reviewer", TaskSubject: "review", Status: subagentbatch.TaskReady,
	}
	created, err := store.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{task})
	if err != nil || !created {
		t.Fatalf("create batch = (%v, %v)", created, err)
	}
	current, err := store.GetTask(ctx, "batch-bridge", taskID)
	if err != nil || current == nil {
		t.Fatalf("get task = (%+v, %v)", current, err)
	}
	running, err := store.UpdateTask(ctx, "batch-bridge", taskID, current.Version, func(record *subagentbatch.SubagentTaskRecord) {
		record.Status = subagentbatch.TaskRunning
	})
	if err != nil {
		t.Fatalf("run task: %v", err)
	}
	if err := store.RecordTaskResult(ctx, "batch-bridge", taskID, running.Version, subagentbatch.TaskSucceeded,
		&subagentbatch.TaskResult{TaskID: taskID, Success: true, Summary: "bridge result"}); err != nil {
		t.Fatalf("record result: %v", err)
	}
	outbox, ok := store.(subagentbatch.ChildReportOutboxStore)
	if !ok {
		t.Fatal("batch store does not expose child report outbox")
	}
	return store, outbox
}

func TestChildReportOutboxBridgePublishesThroughRelay(t *testing.T) {
	ctx := context.Background()
	_, outbox := newTerminalOutboxLedger(t, "task-bridge")
	mailbox := agentmailbox.NewMemoryStore()
	bridge := NewChildReportOutboxBridge(outbox)
	relay := &agentmailbox.Relay{Outbox: bridge, Mailbox: mailbox}
	result, err := relay.RunOnce(ctx)
	if err != nil || result.Published != 1 || result.Deferred != 0 {
		t.Fatalf("relay = (%+v, %v)", result, err)
	}
	page, err := mailbox.ReadAfter(ctx, "parent", agentmailbox.ConsumerParent, 0, 10)
	if err != nil || len(page) != 1 {
		t.Fatalf("mailbox page = (%+v, %v)", page, err)
	}
	if page[0].Status != agentmailbox.StatusCompleted || page[0].Summary != "bridge result" ||
		page[0].TaskID != "task-bridge" {
		t.Fatalf("message = %+v", page[0])
	}
	pending, err := outbox.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("outbox pending = (%+v, %v)", pending, err)
	}
}

func TestChildReportOutboxBridgeUsesExternalReportIDForRetry(t *testing.T) {
	ctx := context.Background()
	_, outbox := newTerminalOutboxLedger(t, "task-retry")
	mailbox := &flakyAdapterMailbox{MemoryStore: agentmailbox.NewMemoryStore(), failNext: true}
	bridge := NewChildReportOutboxBridge(outbox)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	relay := &agentmailbox.Relay{Outbox: bridge, Mailbox: mailbox, Now: func() time.Time { return now }}
	result, err := relay.RunOnce(ctx)
	if err == nil || result.Published != 0 || result.Deferred != 1 {
		t.Fatalf("first relay = (%+v, %v)", result, err)
	}
	pending, err := outbox.ListPendingChildReports(ctx, now, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending before due = (%+v, %v)", pending, err)
	}
	pending, err = outbox.ListPendingChildReports(ctx, now.Add(time.Second), 10)
	if err != nil || len(pending) != 1 || pending[0].Attempts != 1 {
		t.Fatalf("pending after due = (%+v, %v)", pending, err)
	}
	relay.Now = func() time.Time { return now.Add(time.Second) }
	result, err = relay.RunOnce(ctx)
	if err != nil || result.Published != 1 || result.Deferred != 0 {
		t.Fatalf("second relay = (%+v, %v)", result, err)
	}
	high, err := mailbox.HighWater(ctx, "parent")
	if err != nil || high != 1 {
		t.Fatalf("high water = (%d, %v), want 1", high, err)
	}
}
