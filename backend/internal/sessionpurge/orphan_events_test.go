package sessionpurge

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPruneOrphanEventsRevalidatesWholeJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "background.sqlite")
	createSQL(t, path, []string{
		`CREATE TABLE background_jobs(id TEXT PRIMARY KEY)`,
		`CREATE TABLE background_job_events(job_id TEXT,created_at TEXT)`,
		`INSERT INTO background_jobs VALUES('owned')`,
		`INSERT INTO background_job_events VALUES
		('owned','2026-01-01T00:00:00Z'),('restored','2026-01-01T00:00:00Z'),
		('old','2026-01-01T00:00:00Z'),('old','2026-12-22T23:59:59.999999999Z'),
		('appended','2026-01-01T00:00:00Z'),('mixed','2026-01-01T00:00:00Z'),
		('mixed','2026-12-29T00:00:00Z'),('bad','2026-01-01T00:00:00Z'),
		('bad','2026-02-30T00:00:00Z'),('null',NULL),(' ','2026-01-01T00:00:00Z'),
		('edge','2026-12-22T19:00:00-05:00')`,
	})
	ctx := context.Background()
	opts := Options{Now: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), OlderThan: 168 * time.Hour, DryRun: true}
	report, err := PruneOrphanEvents(ctx, path, opts)
	require.NoError(t, err)
	require.Equal(t, 3, report.CandidateJobs)
	require.Equal(t, int64(4), report.CandidateEvents)
	require.Equal(t, int64(12), queryInt(t, path, `SELECT count(*) FROM background_job_events`))
	opts.DryRun = false
	opts.BeforeWrite = func() error {
		execSQL(t, path, `INSERT INTO background_jobs VALUES('restored')`)
		execSQL(t, path, `INSERT INTO background_job_events VALUES('appended','2026-12-29T00:00:00Z')`)
		return nil
	}
	report, err = PruneOrphanEvents(ctx, path, opts)
	require.NoError(t, err)
	require.Equal(t, 1, report.DeletedJobs)
	require.Equal(t, int64(2), report.DeletedEvents)
	require.Zero(t, queryInt(t, path, `SELECT count(*) FROM background_job_events WHERE job_id='old'`))
	require.Equal(t, int64(11), queryInt(t, path, `SELECT count(*) FROM background_job_events`))
	opts.BeforeWrite = func() error { return nil }
	report, err = PruneOrphanEvents(ctx, path, opts)
	require.NoError(t, err)
	require.Zero(t, report.CandidateJobs)
	require.Equal(t, int64(1), queryInt(t, path, `SELECT count(*) FROM pragma_quick_check WHERE quick_check='ok'`))
}

func TestOrphanEventRollbackAndResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "background.sqlite")
	createSQL(t, path, []string{
		`CREATE TABLE background_jobs(id TEXT PRIMARY KEY)`,
		`CREATE TABLE background_job_events(job_id TEXT,created_at TEXT)`,
		`WITH RECURSIVE jobs(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM jobs WHERE n<502)
		 INSERT INTO background_job_events SELECT printf('%03d',n),'2020-01-01T00:00:00Z' FROM jobs`,
		`CREATE TRIGGER reject BEFORE DELETE ON background_job_events WHEN old.job_id='502'
		 BEGIN SELECT RAISE(ABORT,'rollback'); END`,
	})
	opts := Options{BeforeWrite: func() error { return nil }}
	report, err := PruneOrphanEvents(context.Background(), path, opts)
	require.ErrorContains(t, err, "rollback")
	require.Equal(t, 1, report.Batches)
	require.Equal(t, int64(2), queryInt(t, path, `SELECT count(*) FROM background_job_events`))
	execSQL(t, path, `DROP TRIGGER reject`)
	report, err = PruneOrphanEvents(context.Background(), path, opts)
	require.NoError(t, err)
	require.Equal(t, int64(2), report.DeletedEvents)
}
