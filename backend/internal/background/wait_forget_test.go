package background

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWaitJobReturnsTerminalSnapshot(t *testing.T) {
	manager := NewManager(Config{})
	t.Cleanup(func() { _ = manager.Close() })

	job, err := manager.SubmitShell(context.Background(), "session-wait", BackgroundTaskArgs{
		Command: "echo wait-terminal-marker",
	})
	if err != nil {
		t.Fatalf("SubmitShell: %v", err)
	}
	view, timedOut, err := manager.WaitJob(context.Background(), job.ID, 5*time.Second)
	if err != nil {
		t.Fatalf("WaitJob: %v", err)
	}
	if timedOut {
		t.Fatalf("WaitJob timed out for short command: %+v", view)
	}
	if view == nil || view.Status != StatusCompleted {
		t.Fatalf("terminal view = %+v, want completed", view)
	}
	output, err := manager.ReadOutput(context.Background(), TaskOutputArgs{
		JobID: job.ID,
		Limit: 4096,
	})
	if err != nil {
		t.Fatalf("ReadOutput: %v", err)
	}
	if !strings.Contains(output.Output, "wait-terminal-marker") {
		t.Fatalf("job output missing marker: %q", output.Output)
	}
}

func TestWaitJobTimeoutLeavesJobRunning(t *testing.T) {
	manager := &Manager{jobs: map[string]*managedJob{}}
	managed := &managedJob{
		info: Job{
			ID:        "job_wait_timeout",
			SessionID: "session-wait",
			Status:    StatusRunning,
		},
		output: newOutputBuffer(1024),
	}
	manager.jobs[managed.info.ID] = managed

	view, timedOut, err := manager.WaitJob(context.Background(), managed.info.ID, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitJob: %v", err)
	}
	if !timedOut || view == nil || view.Status != StatusRunning {
		t.Fatalf("timeout view = %+v timedOut=%v, want running", view, timedOut)
	}
}

func TestForgetJobRemovesTerminalJobAndChecksOwner(t *testing.T) {
	manager := &Manager{jobs: map[string]*managedJob{}}
	finished := time.Now().UTC()
	managed := &managedJob{
		info: Job{
			ID:         "job_forget",
			SessionID:  "owner-a",
			Status:     StatusCompleted,
			FinishedAt: &finished,
		},
		output: newOutputBuffer(1024),
	}
	manager.jobs[managed.info.ID] = managed

	if err := manager.ForgetJob(context.Background(), managed.info.ID, "owner-b"); err == nil {
		t.Fatal("ForgetJob accepted a foreign owner")
	}
	if _, ok := manager.jobs[managed.info.ID]; !ok {
		t.Fatal("foreign-owner refusal removed the job")
	}
	if err := manager.ForgetJob(context.Background(), managed.info.ID, "owner-a"); err != nil {
		t.Fatalf("ForgetJob: %v", err)
	}
	if _, err := manager.GetJob(context.Background(), managed.info.ID); err == nil {
		t.Fatal("job still exists after ForgetJob")
	}
}

func TestForgetJobDeletesPersistedTerminalJob(t *testing.T) {
	manager := NewManager(Config{
		StorePath: filepath.Join(t.TempDir(), "jobs.db"),
	})
	t.Cleanup(func() { _ = manager.Close() })

	job, err := manager.SubmitShell(context.Background(), "session-store-forget", BackgroundTaskArgs{
		Command: "echo forget-store-marker",
	})
	if err != nil {
		t.Fatalf("SubmitShell: %v", err)
	}
	if _, _, err := manager.WaitJob(context.Background(), job.ID, 5*time.Second); err != nil {
		t.Fatalf("WaitJob: %v", err)
	}
	if err := manager.ForgetJob(context.Background(), job.ID, "session-store-forget"); err != nil {
		t.Fatalf("ForgetJob: %v", err)
	}
	if _, err := manager.GetJob(context.Background(), job.ID); err == nil {
		t.Fatal("persisted job still exists after ForgetJob")
	}
	entries, err := os.ReadDir(manager.logDir)
	require.NoError(t, err)
	require.Empty(t, entries, "a foreground command must leave no output or runner files")
	events, err := manager.ListEvents(context.Background(), job.ID, 0, 0)
	require.NoError(t, err)
	require.Empty(t, events)
}

func TestForgetJobDiscardsLateEventsAcrossInstances(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "background.sqlite")
	store, err := NewSQLiteStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	peer, err := NewSQLiteStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, peer.Close()) })
	for _, id := range []string{"job_quick", "job_keep"} {
		require.NoError(t, store.SaveJob(ctx, Job{
			ID: id, SessionID: "owner", Kind: "shell", Status: StatusCompleted, CreatedAt: time.Now().UTC(),
		}))
		require.NoError(t, peer.AppendEvent(ctx, id, "queued", nil))
	}
	require.NoError(t, store.ForgetJob(ctx, "job_quick"))
	// A waiter may forget a job before the producer publishes its last event.
	require.NoError(t, peer.AppendEvent(ctx, "job_quick", "completed", nil))
	events, err := store.ListEvents(ctx, "job_quick", 0, 0)
	require.NoError(t, err)
	require.Empty(t, events)
	events, err = store.ListEvents(ctx, "job_keep", 0, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
}
