package background

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestListJobsFiltersAndPaginatesNewestFirst(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "jobs.db")})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	memory := &Manager{jobs: make(map[string]*managedJob)}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, job := range []Job{
		{ID: "z", SessionID: "s", Status: StatusCompleted, CreatedAt: base},
		{ID: "ignored-session", SessionID: "other", Status: StatusCompleted, CreatedAt: base.Add(time.Hour)},
		{ID: "b", SessionID: "s", Status: StatusCompleted, CreatedAt: base.Add(time.Second)},
		{ID: "a", SessionID: "s", Status: StatusCompleted, CreatedAt: base.Add(time.Second)},
		{ID: "ignored-status", SessionID: "s", Status: StatusFailed, CreatedAt: base.Add(time.Minute)},
		{ID: "newest", SessionID: "s", Status: StatusCompleted, CreatedAt: base.Add(time.Second + time.Nanosecond)},
	} {
		memory.jobs[job.ID] = &managedJob{info: job}
		require.NoError(t, store.SaveJob(ctx, job))
	}
	for name, manager := range map[string]*Manager{"memory": memory, "sqlite": {store: store}} {
		t.Run(name, func(t *testing.T) {
			page := func(offset, limit int, expected ...string) {
				t.Helper()
				jobs, err := manager.ListJobs(ctx, JobFilter{
					SessionID: "s", Status: []JobStatus{StatusCompleted}, Offset: offset, Limit: limit,
				})
				require.NoError(t, err)
				var ids []string
				for _, job := range jobs {
					ids = append(ids, job.ID)
				}
				require.Equal(t, expected, ids, "offset=%d limit=%d", offset, limit)
			}
			page(0, 2, "newest", "a")
			page(2, 2, "b", "z")
			page(1, 0, "a", "b", "z")
			page(4, 2)
			page(5, 2)
		})
	}
}
