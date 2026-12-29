package memorystore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newDueCaptureJobForTest(
	t *testing.T, store *Store, key string, status JobStatus, created time.Time,
) MemoryJob {
	t.Helper()
	job, err := store.EnsureJob(context.Background(), MemoryJob{
		Kind: "phase1_extract/v2", JobKey: key, Status: status,
		SessionID: "due-session", SessionGeneration: 1,
		CaptureReceiptID: "receipt-" + key, SourceStartSeq: 1, SourceEndSeq: 2,
		SourceRevision: 1, SourceHash: "range-hash", CreatedAt: created,
	})
	require.NoError(t, err)
	return job
}

func TestListDueCaptureExtractionJobsFiltersTerminalBackoffAndMalformedRows(t *testing.T) {
	ctx := context.Background()
	store, err := New(Config{Root: t.TempDir(), ProjectKey: "due-job-filter", Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()

	due := newDueCaptureJobForTest(t, store, "due", JobStatusPending, now.Add(-time.Minute))
	duePriority := newDueCaptureJobForTest(t, store, "due-priority", JobStatusRunning, now.Add(-2*time.Minute))
	_, err = store.db.ExecContext(ctx, `UPDATE memory_jobs SET priority = 10, lease_until = ? WHERE id = ?`,
		now.Add(-time.Second).Format(time.RFC3339Nano), duePriority.ID)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `UPDATE memory_jobs SET priority = 1 WHERE id = ?`, due.ID)
	require.NoError(t, err)

	retry := newDueCaptureJobForTest(t, store, "retry", JobStatusPending, now)
	retry.RetryAt = now.Add(time.Hour)
	_, err = store.db.ExecContext(ctx, `UPDATE memory_jobs SET retry_at = ? WHERE id = ?`,
		retry.RetryAt.Format(time.RFC3339Nano), retry.ID)
	require.NoError(t, err)

	available := newDueCaptureJobForTest(t, store, "available", JobStatusPending, now)
	_, err = store.db.ExecContext(ctx, `UPDATE memory_jobs SET available_at = ? WHERE id = ?`,
		now.Add(time.Hour).Format(time.RFC3339Nano), available.ID)
	require.NoError(t, err)

	deferred := newDueCaptureJobForTest(t, store, "deferred", JobStatusPending, now)
	_, err = store.db.ExecContext(ctx, `UPDATE memory_jobs SET deferred_until = ? WHERE id = ?`,
		now.Add(time.Hour).Format(time.RFC3339Nano), deferred.ID)
	require.NoError(t, err)

	running := newDueCaptureJobForTest(t, store, "running", JobStatusRunning, now)
	_, err = store.db.ExecContext(ctx, `UPDATE memory_jobs SET lease_until = ? WHERE id = ?`,
		now.Add(time.Hour).Format(time.RFC3339Nano), running.ID)
	require.NoError(t, err)

	repair := newDueCaptureJobForTest(t, store, "repair", JobStatusPending, now)
	_, err = store.db.ExecContext(ctx, `UPDATE memory_jobs SET repair_only = 1 WHERE id = ?`, repair.ID)
	require.NoError(t, err)

	for index, status := range []JobStatus{
		JobStatusSucceeded, JobStatusFailed, JobStatusCancelled, JobStatusDeadLetter,
	} {
		newDueCaptureJobForTest(t, store, "terminal-"+string(status), status, now.Add(time.Duration(index)*time.Second))
	}
	_, err = store.EnsureJob(ctx, MemoryJob{
		Kind: "phase1_extract/v2", JobKey: "missing-identity", Status: JobStatusPending,
		CreatedAt: now,
	})
	require.NoError(t, err)

	jobs, err := store.ListDueCaptureExtractionJobs(ctx, now, 20)
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	require.Equal(t, duePriority.ID, jobs[0].ID, "priority and expired lease must be claimable")
	require.Equal(t, due.ID, jobs[1].ID)
	jobs, err = store.ListDueCaptureExtractionJobsExcluding(ctx, now, 1, &RecoveryFilter{LocalIDs: []string{duePriority.ID}})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, due.ID, jobs[0].ID, "filter source misses before LIMIT, not after the page is full")
	require.NoError(t, store.RecordRecoveryMisses(ctx, "local", "capture_jobs", map[string]string{
		duePriority.ID: "receipt_not_in_local_scope",
	}, now))
	for _, tc := range []struct {
		source, queue string
		at            time.Time
		want          string
	}{
		{"local", "capture_jobs", now, due.ID},
		{"owner", "capture_jobs", now, duePriority.ID},
		{"local", "legacy_jobs", now, duePriority.ID},
		{"local", "capture_jobs", now.Add(15 * time.Minute), duePriority.ID},
	} {
		filter := &RecoveryFilter{Source: tc.source, Queue: tc.queue, Now: tc.at}
		jobs, err = store.ListDueCaptureExtractionJobsExcluding(ctx, tc.at, 1, filter)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.Equal(t, tc.want, jobs[0].ID)
	}
}
