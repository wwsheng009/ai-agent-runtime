package memorystore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInvalidatedCaptureClosesOnlyMatchingJobs(t *testing.T) {
	ctx := context.Background()
	s, err := New(Config{Root: t.TempDir(), Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	makeJob := func(id string, gen int64) string {
		t.Helper()
		m, err := s.MaterializeTurnCapture(ctx, TurnCapture{ID: id, ProjectKey: s.ProjectKey(),
			SessionID: "session", SessionGeneration: gen, TurnID: "turn-" + id,
			MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "range-" + id,
			Outcome: "success", CreatedAt: time.Now().UTC()})
		require.NoError(t, err)
		return m.JobID
	}
	check := func(id string, status JobStatus) {
		t.Helper()
		job, err := s.GetJob(ctx, id)
		require.NoError(t, err)
		require.Equal(t, status, job.Status)
		if status == JobStatusCancelled {
			require.Equal(t, "capture_digest_invalidated", job.LastError)
			require.False(t, job.FinishedAt.IsZero())
			require.True(t, job.RetryAt.IsZero())
		}
	}
	generation := int64(1)
	first, second, other := makeJob("a", 1), makeJob("b", 1), makeJob("c", 2)
	done, live, wrong := makeJob("done", 1), makeJob("live", 1), makeJob("wrong", 1)
	repair, expired := makeJob("repair", 1), makeJob("expired", 1)
	_, err = s.db.Exec("UPDATE memory_jobs SET repair_only=1 WHERE id=?", repair)
	require.NoError(t, err)
	_, err = s.db.Exec("UPDATE memory_jobs SET status='running',lease_until=? WHERE id=?", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), expired)
	require.NoError(t, err)
	_, err = s.db.Exec("UPDATE memory_jobs SET status='succeeded' WHERE id=?", done)
	require.NoError(t, err)
	_, err = s.db.Exec("UPDATE memory_jobs SET status='running',lease_until=? WHERE id=?", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano), live)
	require.NoError(t, err)
	_, err = s.db.Exec("UPDATE memory_jobs SET source_hash='changed' WHERE id=?", wrong)
	require.NoError(t, err)
	lease, acquired, err := s.AcquireMaintenanceLease(ctx, "rewind", "test", time.Minute)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NoError(t, s.ReleaseMaintenanceLease(ctx, lease))
	stale := WithMaintenanceLease(ctx, lease)
	_, err = s.InvalidateSessionRange(stale, "session", SessionRangeInvalidation{SessionGeneration: &generation, TurnIDs: []string{"turn-a"}}, "rewind")
	require.ErrorIs(t, err, ErrMaintenanceLeaseLost)
	check(first, JobStatusPending)
	_, err = s.InvalidateSessionRange(ctx, "session", SessionRangeInvalidation{SessionGeneration: &generation, TurnIDs: []string{"turn-a"}}, "rewind")
	require.NoError(t, err)
	check(first, JobStatusCancelled)
	check(second, JobStatusPending)
	_, err = s.InvalidateTurnDigestsForSessionGeneration(ctx, "session", generation)
	require.NoError(t, err)
	check(second, JobStatusCancelled)
	check(other, JobStatusPending)
	check(done, JobStatusSucceeded)
	check(live, JobStatusRunning)
	check(wrong, JobStatusPending)
	check(repair, JobStatusPending)
	check(expired, JobStatusCancelled)
	_, err = s.db.Exec("UPDATE memory_jobs SET lease_until=NULL WHERE id=?", live)
	require.NoError(t, err)
	_, err = s.CancelInvalidatedCaptureJob(stale, live)
	require.ErrorIs(t, err, ErrMaintenanceLeaseLost)
	check(live, JobStatusRunning)
	_, err = s.db.Exec(`INSERT INTO memory_session_purges(project_key,session_id,generation,fenced_session_generation,state,created_at,updated_at)
		VALUES(?, 'session', 1, 1, 'fenced', '', '')`, s.ProjectKey())
	require.NoError(t, err)
	cancelled, err := s.CancelInvalidatedCaptureJob(ctx, live)
	require.NoError(t, err)
	require.False(t, cancelled)
	check(live, JobStatusRunning)
	_, err = s.db.Exec("DELETE FROM memory_session_purges WHERE session_id='session'")
	require.NoError(t, err)
	changed, err := s.CancelInvalidatedCaptureJob(ctx, live)
	require.NoError(t, err)
	require.True(t, changed)
	check(live, JobStatusCancelled)
	for _, id := range []string{other, wrong, live, done, repair, expired} {
		changed, err = s.CancelInvalidatedCaptureJob(ctx, id)
		require.NoError(t, err)
		require.False(t, changed)
	}
	_, err = s.db.Exec("CREATE TRIGGER fail_close BEFORE UPDATE OF status ON memory_jobs BEGIN SELECT RAISE(ABORT, 'forced'); END")
	require.NoError(t, err)
	_, err = s.InvalidateTurnDigestsForSession(ctx, "session")
	require.ErrorContains(t, err, "forced")
	d, err := s.GetTurnDigestByCaptureReceipt(ctx, "c")
	require.NoError(t, err)
	require.Equal(t, TurnDigestPending, d.Status)
	check(other, JobStatusPending)
}
