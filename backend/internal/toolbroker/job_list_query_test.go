package toolbroker

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
)

func TestJobListQueryAndSearchCompatibility(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	store, err := background.NewSQLiteStore(&background.StoreConfig{Path: path})
	require.NoError(t, err)
	for i, job := range []background.Job{
		{ID: "one", SessionID: "s", Command: "Compile library", Status: background.StatusCompleted},
		{ID: "two", SessionID: "s", Cwd: "dir/compile", Status: background.StatusFailed},
		{ID: "compile-3", SessionID: "other", Status: background.StatusCompleted},
		{ID: "four", SessionID: "s", Command: "listing", Status: background.StatusCompleted},
	} {
		job.CreatedAt = time.Now().Add(time.Duration(i) * time.Second)
		require.NoError(t, store.SaveJob(ctx, job))
	}
	require.NoError(t, store.Close())
	mgr := background.NewManager(background.Config{StorePath: path})
	defer mgr.Close()
	b := &Broker{Background: mgr}
	run := func(name string, args map[string]any) []map[string]any {
		v, meta, err := b.Execute(ctx, "s", name, args)
		require.NoError(t, err)
		require.Empty(t, meta["ignored_args"])
		return v.(map[string]any)["jobs"].([]map[string]any)
	}
	args := map[string]any{"query": "CoMpIlE", "session_id": "s"}
	list := run(ToolJobList, args)
	require.Len(t, list, 2)
	require.Equal(t, "two", list[0]["id"])
	require.Equal(t, list, run(ToolJobSearch, args))
	require.Len(t, run(ToolJobList, map[string]any{"query": "compile"}), 3)
	args["limit"] = 1
	args["status"] = []any{"completed"}
	filtered := run(ToolJobList, args)
	require.Len(t, filtered, 1)
	require.Equal(t, "one", filtered[0]["id"])
	_, _, err = b.Execute(ctx, "s", ToolJobSearch, nil)
	require.Error(t, err)
	_, _, err = b.Execute(ctx, "s", ToolJobList, map[string]any{"query": 42})
	require.Error(t, err)
}

func TestJobListSearchWindowAndLegacyLimit(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "window.db")
	store, err := background.NewSQLiteStore(&background.StoreConfig{Path: path})
	require.NoError(t, err)
	defer store.Close()
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 203; i++ {
		job := background.Job{
			ID: fmt.Sprintf("job-%03d", i), SessionID: "s", Status: background.StatusCompleted,
			CreatedAt: base.Add(time.Duration(i) * time.Second), Command: "compile",
		}
		switch i {
		case 0, 1:
			job.Command = "boundary"
		case 201:
			job.SessionID = "other"
		case 202:
			job.Status = background.StatusFailed
		}
		require.NoError(t, store.SaveJob(ctx, job))
	}
	require.NoError(t, store.Close())
	// Keep the fixed timestamps independent of startup retention cleanup.
	mgr := background.NewManager(background.Config{StorePath: path, Retention: -1})
	defer mgr.Close()
	b := &Broker{Background: mgr}
	result, _, err := b.Execute(ctx, "s", ToolJobList, map[string]any{
		"query": "boundary", "session_id": "s", "status": "completed", "limit": 1,
	})
	require.NoError(t, err)
	jobs := result.(map[string]any)["jobs"].([]map[string]any)
	require.Len(t, jobs, 1)
	require.Equal(t, "job-001", jobs[0]["id"])
	result, _, err = b.Execute(ctx, "s", ToolJobList, map[string]any{
		"query": "job-000", "session_id": "s", "status": "completed",
	})
	require.NoError(t, err)
	require.Equal(t, 0, result.(map[string]any)["count"])
	result, _, err = b.Execute(ctx, "s", ToolJobSearch, map[string]any{"query": "compile", "session_id": "s"})
	require.NoError(t, err)
	require.Equal(t, 50, result.(map[string]any)["count"])
}
