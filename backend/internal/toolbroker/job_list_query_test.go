package toolbroker

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
)

func TestJobListModelHandlesRoundTrip(t *testing.T) {
	ctx := t.Context()
	b := newBackgroundTestBroker(t)
	b.SessionContextStore = &depthContextStore{}
	const marker = "job-discovery-marker"
	start, meta, err := b.Execute(ctx, "s", ToolJobStart, map[string]any{"command": "echo " + marker})
	require.NoError(t, err)
	handle := start.(BackgroundTaskResult).JobID
	actual := meta["job_id"].(string)
	require.NotEmpty(t, actual)
	require.Contains(t, handle, backgroundJobAliasPrefix)
	require.NotEqual(t, actual, handle)
	requireFinishedTestJob(t, b, actual)

	stale := &depthContextStore{}
	require.NoError(t, stale.SaveContextValue(ctx, "s", SessionHandleAliasesContextKey, &handleAliasRegistry{
		Jobs: handleAliasSet{ActualToAlias: map[string]string{actual: handle}},
	}))
	for _, tc := range []struct {
		label string
		store SessionContextStore
		query string
		want  string
	}{
		{"persisted", b.SessionContextStore, marker, handle},
		{"by_handle", b.SessionContextStore, handle, handle},
		{"by_internal_id", b.SessionContextStore, actual, handle},
		{"stale_reverse_mapping", stale, marker, actual},
		{"empty_registry", &depthContextStore{}, marker, actual},
		{"no_store", nil, marker, actual},
	} {
		resumed := &Broker{Background: b.Background, SessionContextStore: tc.store}
		for _, name := range []string{ToolJobList, ToolJobSearch} {
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				raw, metadata, err := resumed.Execute(ctx, "s", name, map[string]any{"query": tc.query})
				require.NoError(t, err)
				env, err := output.NewGateway(nil).Process(ctx, output.RawToolResult{
					ToolName: name, ToolCallID: "list", Content: raw, Metadata: metadata,
				})
				require.NoError(t, err)
				body := output.RenderToolResultContentForModel(raw, "", env)
				require.NotContains(t, body, marker)
				if tc.want == handle {
					require.NotContains(t, body, actual)
				}
				var visible struct {
					Count int `json:"count"`
					Jobs  []struct {
						ID       string `json:"id"`
						Status   string `json:"status"`
						ExitCode *int   `json:"exit_code"`
					} `json:"jobs"`
				}
				require.NoError(t, json.Unmarshal([]byte(body), &visible), body)
				require.Equal(t, 1, visible.Count)
				require.Len(t, visible.Jobs, 1)
				row := visible.Jobs[0]
				require.Equal(t, tc.want, row.ID)
				require.Equal(t, "completed", row.Status)
				require.NotNil(t, row.ExitCode)
				require.Zero(t, *row.ExitCode)

				raw, metadata, err = resumed.Execute(ctx, "s", ToolJobOutput, map[string]any{"job_id": row.ID})
				require.NoError(t, err)
				require.Equal(t, actual, metadata["job_id"])
				require.Equal(t, row.ID, metadata["job_alias"])
				env, err = output.NewGateway(nil).Process(ctx, output.RawToolResult{
					ToolName: ToolJobOutput, ToolCallID: "read", Content: raw, Metadata: metadata,
				})
				require.NoError(t, err)
				var page TaskOutputResult
				require.NoError(t, json.Unmarshal([]byte(output.RenderToolResultContentForModel(raw, "", env)), &page))
				require.Equal(t, row.ID, page.JobID)
				require.Contains(t, page.Output, marker)
				require.EqualValues(t, len(page.Output), page.NextOffset)
				require.Equal(t, row.ExitCode, page.ExitCode)
			})
		}
	}

	// None of these operations on a finished one-shot job should start a
	// new process. Their content results must use the same reusable handle.
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{ToolJobInput, map[string]any{"job_id": handle}},
		{ToolJobMonitor, map[string]any{"job_id": handle}},
		{ToolJobMonitor, map[string]any{"job_id": handle, "cancel": true}},
		{ToolJobCancel, map[string]any{"job_id": handle}},
		{ToolJobControl, map[string]any{"job_id": handle, "action": "pause"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			raw, metadata, err := b.Execute(ctx, "s", tc.tool, tc.args)
			require.NoError(t, err)
			require.Equal(t, handle, raw.(map[string]any)["job_id"])
			require.Equal(t, handle, metadata["job_alias"])
			require.Equal(t, actual, metadata["job_id"])
		})
	}
}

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
