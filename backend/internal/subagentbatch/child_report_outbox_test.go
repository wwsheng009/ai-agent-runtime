package subagentbatch

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newChildReportOutboxStore(t *testing.T, enabled bool) *sqliteBatchStore {
	t.Helper()
	store, err := NewSQLiteBatchStore(&StoreConfig{
		Path: filepath.Join(t.TempDir(), "batch-outbox.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store.(*sqliteBatchStore)
}

func createChildReportBatch(t *testing.T, store *sqliteBatchStore, taskIDs ...string) *SubagentBatch {
	t.Helper()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	tasks := make([]SubagentTaskRecord, 0, len(taskIDs))
	for _, id := range taskIDs {
		tasks = append(tasks, SubagentTaskRecord{
			TaskID: id, BatchID: "batch-outbox", Status: TaskReady, Role: "reviewer", TaskSubject: "review",
		})
	}
	batch := &SubagentBatch{
		BatchID:         "batch-outbox",
		RootScopeID:     "parent",
		ParentSessionID: "parent",
		ParentTurnID:    "turn-1",
		ExecutionMode:   ExecutionModeBackground,
		Status:          BatchRunning,
		TaskCount:       len(tasks),
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	created, err := store.CreateBatch(context.Background(), batch, tasks)
	if err != nil || !created {
		t.Fatalf("create batch = (%v, %v)", created, err)
	}
	return batch
}

func runTask(t *testing.T, store *sqliteBatchStore, taskID string) *SubagentTaskRecord {
	t.Helper()
	ctx := context.Background()
	task, err := store.GetTask(ctx, "batch-outbox", taskID)
	if err != nil || task == nil {
		t.Fatalf("get task %s = (%+v, %v)", taskID, task, err)
	}
	running, err := store.UpdateTask(ctx, "batch-outbox", taskID, task.Version, func(record *SubagentTaskRecord) {
		record.Status = TaskRunning
	})
	if err != nil {
		t.Fatalf("run task %s: %v", taskID, err)
	}
	return running
}

func TestChildReportOutboxOnUpdateTaskTerminal(t *testing.T) {
	store := newChildReportOutboxStore(t, true)
	createChildReportBatch(t, store, "task-a")
	running := runTask(t, store, "task-a")
	ctx := context.Background()
	canceled, err := store.UpdateTask(ctx, "batch-outbox", "task-a", running.Version, func(record *SubagentTaskRecord) {
		record.Status = TaskCanceled
	})
	if err != nil {
		t.Fatalf("cancel task: %v", err)
	}
	pending, err := store.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("pending = %+v, want 1", pending)
	}
	report := pending[0]
	if report.ParentSessionID != "parent" || report.ParentTurnID != "turn-1" ||
		report.TaskID != "task-a" || report.Status != TaskCanceled || report.TaskVersion != canceled.Version {
		t.Fatalf("report = %+v", report)
	}
	if err := store.MarkChildReportPublished(ctx, report.ReportID, time.Now().UTC()); err != nil {
		t.Fatalf("mark published: %v", err)
	}
	pending, err = store.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after publish = (%+v, %v)", pending, err)
	}
}

func TestChildReportOutboxOnRecordTaskResult(t *testing.T) {
	store := newChildReportOutboxStore(t, true)
	createChildReportBatch(t, store, "task-result")
	running := runTask(t, store, "task-result")
	ctx := context.Background()
	result := &TaskResult{TaskID: "task-result", Success: true, Summary: "done", Findings: []string{"finding"}}
	if err := store.RecordTaskResult(ctx, "batch-outbox", "task-result", running.Version, TaskSucceeded, result); err != nil {
		t.Fatalf("record result: %v", err)
	}
	pending, err := store.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = (%+v, %v)", pending, err)
	}
	if pending[0].Status != TaskSucceeded || len(pending[0].ResultJSON) == 0 {
		t.Fatalf("report = %+v", pending[0])
	}
	var decoded TaskResult
	if err := json.Unmarshal(pending[0].ResultJSON, &decoded); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if decoded.Summary != "done" || len(decoded.Findings) != 1 {
		t.Fatalf("decoded result = %+v", decoded)
	}
}

func TestChildReportOutboxOnUpdateTasksTerminal(t *testing.T) {
	store := newChildReportOutboxStore(t, true)
	createChildReportBatch(t, store, "task-a", "task-b")
	a := runTask(t, store, "task-a")
	b := runTask(t, store, "task-b")
	ctx := context.Background()
	if err := store.UpdateTasks(ctx, "batch-outbox", map[string]TaskUpdate{
		"task-a": func(record *SubagentTaskRecord) { record.Status = TaskCanceled },
		"task-b": func(record *SubagentTaskRecord) { record.Status = TaskTimedOut },
	}); err != nil {
		t.Fatalf("update tasks: %v", err)
	}
	pending, err := store.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = (%+v, %v), want 2", pending, err)
	}
	versions := map[string]int64{"task-a": a.Version + 1, "task-b": b.Version + 1}
	for _, report := range pending {
		if report.TaskVersion != versions[report.TaskID] {
			t.Fatalf("report %+v version mismatch", report)
		}
	}
}

func TestChildReportOutboxDefer(t *testing.T) {
	store := newChildReportOutboxStore(t, true)
	createChildReportBatch(t, store, "task-a")
	running := runTask(t, store, "task-a")
	ctx := context.Background()
	if _, err := store.UpdateTask(ctx, "batch-outbox", "task-a", running.Version, func(record *SubagentTaskRecord) {
		record.Status = TaskFailed
	}); err != nil {
		t.Fatalf("fail task: %v", err)
	}
	now := time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)
	pending, err := store.ListPendingChildReports(ctx, now, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = (%+v, %v)", pending, err)
	}
	reportID := pending[0].ReportID
	if err := store.DeferChildReport(ctx, reportID, now.Add(time.Minute), "mailbox unavailable"); err != nil {
		t.Fatalf("defer: %v", err)
	}
	pending, err = store.ListPendingChildReports(ctx, now, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending before due = (%+v, %v)", pending, err)
	}
	pending, err = store.ListPendingChildReports(ctx, now.Add(2*time.Minute), 10)
	if err != nil || len(pending) != 1 || pending[0].Attempts != 1 || pending[0].LastError != "mailbox unavailable" {
		t.Fatalf("pending after due = (%+v, %v)", pending, err)
	}
}

func TestChildReportOutboxRecoveryTimeout(t *testing.T) {
	store := newChildReportOutboxStore(t, true)
	createChildReportBatch(t, store, "task-timeout")
	running := runTask(t, store, "task-timeout")
	ctx := context.Background()
	batch, err := store.GetBatch(ctx, "batch-outbox")
	if err != nil {
		t.Fatalf("get batch: %v", err)
	}
	updated, err := store.UpdateBatch(ctx, batch.BatchID, batch.Version, func(current *SubagentBatch) {
		current.BatchDeadline = time.Now().UTC().Add(-time.Minute)
	})
	if err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	tasks, err := store.ListTasks(ctx, updated.BatchID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("list tasks = (%+v, %v)", tasks, err)
	}
	snapshot := NewRecoverySnapshot(updated, tasks)
	writeCtx := snapshot.WriteContext(ctx)
	timedOut, err := store.UpdateBatch(writeCtx, updated.BatchID, updated.Version, func(current *SubagentBatch) {
		current.Status = BatchTimedOut
		current.ErrorClass = "timeout"
		current.ErrorDetail = "batch deadline elapsed"
	})
	if err != nil {
		t.Fatalf("timeout batch: %v", err)
	}
	if timedOut.Status != BatchTimedOut {
		t.Fatalf("batch status = %s", timedOut.Status)
	}
	timeoutTask, err := store.GetTask(ctx, "batch-outbox", "task-timeout")
	if err != nil || timeoutTask == nil || timeoutTask.Status != TaskTimedOut || timeoutTask.Version != running.Version+1 {
		t.Fatalf("timeout task = (%+v, %v)", timeoutTask, err)
	}
	pending, err := store.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = (%+v, %v)", pending, err)
	}
	if pending[0].Status != TaskTimedOut || pending[0].TaskVersion != timeoutTask.Version {
		t.Fatalf("timeout report = %+v", pending[0])
	}
}

func TestChildReportOutboxPurgeBlocksUnpublishedAndRemovesPublished(t *testing.T) {
	store := newChildReportOutboxStore(t, true)
	createChildReportBatch(t, store, "task-purge")
	running := runTask(t, store, "task-purge")
	ctx := context.Background()
	if _, err := store.UpdateTask(ctx, "batch-outbox", "task-purge", running.Version, func(record *SubagentTaskRecord) {
		record.Status = TaskSucceeded
	}); err != nil {
		t.Fatalf("complete task: %v", err)
	}
	if err := store.ValidateChildReportPurge(ctx, "parent"); !errors.Is(err, ErrChildReportPurgeBlocked) {
		t.Fatalf("validate pending purge = %v, want %v", err, ErrChildReportPurgeBlocked)
	}
	if err := store.PurgeChildReportsForParent(ctx, "parent"); !errors.Is(err, ErrChildReportPurgeBlocked) {
		t.Fatalf("purge pending = %v, want %v", err, ErrChildReportPurgeBlocked)
	}
	pending, err := store.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending after blocked purge = (%+v, %v)", pending, err)
	}
	if err := store.MarkChildReportPublished(ctx, pending[0].ReportID, time.Now().UTC()); err != nil {
		t.Fatalf("mark published: %v", err)
	}
	if err := store.PurgeChildReportsForParent(ctx, "parent"); err != nil {
		t.Fatalf("purge published report: %v", err)
	}
	pending, err = store.ListPendingChildReports(ctx, time.Now().UTC(), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after published purge = (%+v, %v)", pending, err)
	}
}

func TestChildReportPurgeFenceRejectsLateTerminalReport(t *testing.T) {
	store := newChildReportOutboxStore(t, true)
	createChildReportBatch(t, store, "task-fence")
	running := runTask(t, store, "task-fence")
	ctx := context.Background()

	lease, err := store.BeginChildReportPurge(ctx, "parent")
	if err != nil {
		t.Fatalf("begin purge fence: %v", err)
	}
	if lease.Token == "" || lease.AlreadyPurged {
		t.Fatalf("unexpected purge lease: %+v", lease)
	}
	resumed, err := store.BeginChildReportPurge(ctx, "parent")
	if err != nil {
		t.Fatalf("resume purge fence: %v", err)
	}
	if resumed.Token != lease.Token || resumed.Created {
		t.Fatalf("resumed purge lease = %+v, want same non-owning lease", resumed)
	}
	// A resumed caller must not be able to release another process's active
	// fence while it is still validating the destructive operation.
	if err := store.ReleaseChildReportPurge(ctx, resumed); err != nil {
		t.Fatalf("release resumed purge fence: %v", err)
	}
	if _, err := store.UpdateTask(ctx, "batch-outbox", "task-fence", running.Version, func(record *SubagentTaskRecord) {
		record.Status = TaskSucceeded
	}); !errors.Is(err, ErrChildReportPurgeBlocked) {
		t.Fatalf("terminal update while fenced = %v, want %v", err, ErrChildReportPurgeBlocked)
	}
	if err := store.ReleaseChildReportPurge(ctx, lease); err != nil {
		t.Fatalf("release purge fence: %v", err)
	}
	if _, err := store.UpdateTask(ctx, "batch-outbox", "task-fence", running.Version, func(record *SubagentTaskRecord) {
		record.Status = TaskSucceeded
	}); err != nil {
		t.Fatalf("terminal update after release: %v", err)
	}
	lease, err = store.BeginChildReportPurge(ctx, "parent")
	if err != nil {
		t.Fatalf("begin second purge fence: %v", err)
	}
	if err := store.ValidateChildReportPurge(ctx, "parent"); !errors.Is(err, ErrChildReportPurgeBlocked) {
		t.Fatalf("validate unpublished report = %v, want %v", err, ErrChildReportPurgeBlocked)
	}
}
