package memoryruntime

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCompactRefreshCommitBeforeEnqueue(t *testing.T) {
	ctx := t.Context()
	cfg := chat.DefaultPersistentSessionStorageConfig(t.TempDir())
	cfg.ImportLegacyJSON = false
	db, err := chat.NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	root := t.TempDir()
	key := memorystore.ResolveProjectKey(root)
	s := chat.NewSession("owner")
	s.SetContext(sessionmeta.WorkspacePath, root)
	s.AddMessage(*types.NewUserMessage("task"))
	s.AddMessage(*types.NewAssistantMessage("prior answer"))
	require.NoError(t, db.Save(ctx, s))
	summary := types.NewUserMessage("summary")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	req := contextmgr.MemoryRefreshRequest{
		OperationID: "compact_restart", ProjectKey: key, SessionID: s.ID,
		Reason: "compact_pre_turn", Phase: "pre_turn",
	}
	s.ApplyCompactHistoryWithRefresh([]types.Message{*summary}, &req)
	require.NoError(t, db.Update(ctx, s))
	require.Positive(t, req.SessionGeneration)
	// A failed outbox insert must roll back the projection, too.
	undo := s.ApplyCompactHistoryWithRefresh([]types.Message{*types.NewUserMessage("must roll back")}, &req)
	require.Error(t, db.Update(ctx, s))
	undo()
	require.NoError(t, db.CloseStorage()) // no PublishCommitted

	db, err = chat.NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	manager := chat.NewSessionManager(db, nil)
	t.Cleanup(manager.Stop)
	restored, err := db.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, 1, restored.RequestProgress().WindowID)
	require.Equal(t, "summary", restored.LastMessage().Content)
	list := func(user, project string) []contextmgr.MemoryRefreshRequest {
		items, err := db.ListCompactRefreshIntents(ctx, user, project, 1)
		require.NoError(t, err)
		return items
	}
	require.Empty(t, list("other", key))
	require.Empty(t, list("owner", "other"))
	require.Equal(t, []contextmgr.MemoryRefreshRequest{req}, list("owner", key))
	store, err := memorystore.New(memorystore.Config{ProjectRoot: root, Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	rt := New(store, &ChatSessionSource{Manager: manager, UserID: "owner"}, &fakeExtractor{}, store,
		Config{Workspace: root, Mode: "on", ProjectKey: key, GenerationDisabled: true, ConsolidationDisabled: true})
	run, err := rt.RunPendingCompactionRefreshJobs(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, run.Errors)
	require.Equal(t, 1, run.Processed)
	require.Empty(t, list("owner", key))
	job, err := rt.EnqueueCompactionRefresh(ctx, req)
	require.NoError(t, err)
	require.Equal(t, memorystore.JobStatusSucceeded, job.Status)
	require.Equal(t, 1, job.Attempt)
}

func TestCompactRefreshRecoversProcessExit(t *testing.T) {
	ctx := t.Context()
	const rootEnv = "AICLI_TEST_COMPACT_CLAIM_ROOT"
	if root := os.Getenv(rootEnv); root != "" {
		store, err := memorystore.New(memorystore.Config{Root: root, Mode: "on"})
		require.NoError(t, err)
		jobs, err := store.ClaimJobs(ctx, memorystore.ClaimJobOptions{
			Kind: CompactRefreshJobKind, WorkerID: "interrupted", Limit: 1, Lease: compactRefreshLease,
			Now: time.Now().Add(-time.Hour),
		})
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		// Exit without completing the job or closing the SQLite handle.
		return
	}
	rt, store, _, extractor, capture := newMaterializedCaptureRuntime(t, 0, true)
	rt.Config.ConsolidationDisabled = true
	req := contextmgr.MemoryRefreshRequest{OperationID: "compact_first", SessionID: capture.SessionID, Reason: "compact_pre_turn"}
	job, err := rt.EnqueueCompactionRefresh(ctx, req)
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCompactRefreshRecoversProcessExit$")
	cmd.Env = append(os.Environ(), rootEnv+"="+store.Root())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)

	// Simulate downtime for the refresh job only. The independent turn
	// capture must still be inside its own extraction deadline.
	rt.Clock = func() time.Time { return time.Now().Add(-time.Hour + time.Minute) }
	run, err := rt.RunPendingCompactionRefreshJobs(ctx, 2)
	require.NoError(t, err)
	require.Zero(t, run.Processed, "the other process still owns its lease")
	rt.Clock = time.Now
	run, err = rt.RunPendingCompactionRefreshJobs(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, 1, run.Processed)
	require.Empty(t, run.Errors)
	require.Equal(t, 1, extractor.calls)
	again, err := rt.EnqueueCompactionRefresh(ctx, req)
	require.NoError(t, err)
	require.Equal(t, job.ID, again.ID)
	require.Equal(t, 2, again.Attempt)
	require.Equal(t, memorystore.JobStatusSucceeded, again.Status)
	run, err = rt.RunPendingCompactionRefreshJobs(ctx, 2)
	require.NoError(t, err)
	require.Zero(t, run.Processed)
	require.Equal(t, 1, extractor.calls)
}

func TestCompactRefreshRetriesFailedExtraction(t *testing.T) {
	ctx := t.Context()
	rt, _, _, extractor, capture := newMaterializedCaptureRuntime(t, 0, true)
	rt.Config.ConsolidationDisabled = true
	req := contextmgr.MemoryRefreshRequest{OperationID: "compact_retry", SessionID: capture.SessionID}
	job, err := rt.EnqueueCompactionRefresh(ctx, req)
	require.NoError(t, err)
	extractor.err = errors.New("temporary provider failure")
	run, err := rt.RunPendingCompactionRefreshJobs(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, run.Failed, "%+v", run)
	retry, err := rt.EnqueueCompactionRefresh(ctx, req)
	require.NoError(t, err)
	require.Equal(t, job.ID, retry.ID)
	require.Equal(t, memorystore.JobStatusPending, retry.Status)
	require.True(t, retry.RetryAt.After(time.Now()))
	run, err = rt.RunPendingCompactionRefreshJobs(ctx, 1)
	require.NoError(t, err)
	require.Zero(t, run.Processed)
	extractor.err = nil
	rt.Clock = func() time.Time { return retry.RetryAt.Add(10 * time.Minute) }
	run, err = rt.RunPendingCompactionRefreshJobs(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, run.Processed)
	require.Empty(t, run.Errors)
	require.Equal(t, 2, extractor.calls)
}
