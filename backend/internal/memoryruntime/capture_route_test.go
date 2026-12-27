package memoryruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func captureRouteFixture(t *testing.T) (*chat.SQLiteSessionStorage, *Runtime, *Runtime) {
	t.Helper()
	cfg := chat.DefaultPersistentSessionStorageConfig(t.TempDir())
	cfg.ImportLegacyJSON = false
	storage, err := chat.NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	manager := chat.NewSessionManager(storage, nil)
	t.Cleanup(manager.Stop)
	newRuntime := func() *Runtime {
		root := t.TempDir()
		store, err := memorystore.New(memorystore.Config{ProjectRoot: root, Mode: "on"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close() })
		return New(store, &ChatSessionSource{Manager: manager, UserID: "owner"}, &fakeExtractor{}, store,
			Config{Workspace: root, Mode: "on", ProjectKey: store.ProjectKey(), TurnDigestEnabled: true})
	}
	return storage, newRuntime(), newRuntime()
}

func seedRoute(t *testing.T, storage *chat.SQLiteSessionStorage, workspace, user, id string, child bool) chat.TurnCaptureReceipt {
	t.Helper()
	session := chat.NewSession(user)
	session.SetContext(sessionmeta.WorkspacePath, workspace)
	if child {
		session.SetContext("agent_parent_session_id", "parent")
	}
	msg := types.NewUserMessage("not for diagnostics")
	msg.Metadata.Set(types.MetadataKeyTurnID, "shared-turn")
	session.AddMessage(*msg)
	receipt, err := storage.SaveWithTurnCapture(context.Background(), session, chat.TurnCaptureReceipt{
		ID: id, SessionID: session.ID, TurnID: "shared-turn", CreatedAt: time.Now().UTC().Truncate(time.Hour),
	})
	require.NoError(t, err)
	return receipt
}

func TestCaptureReceiptWorkspaceRoutingBeforeLimit(t *testing.T) {
	ctx := context.Background()
	storage, a, b := captureRouteFixture(t)
	first := seedRoute(t, storage, a.Config.Workspace, "owner", "a1", false)
	for i := 0; i < 33; i++ {
		seedRoute(t, storage, a.Config.Workspace, "owner", fmt.Sprintf("a2-%02d", i), false)
	}
	child := seedRoute(t, storage, b.Config.Workspace, "owner", "b0", true)
	for i := 0; i < 32; i++ {
		seedRoute(t, storage, b.Config.Workspace, "owner", fmt.Sprintf("b0-%02d", i), true)
	}
	seedRoute(t, storage, b.Config.Workspace, "other", "b1", false)
	last := seedRoute(t, storage, filepath.ToSlash(b.Config.Workspace)+"/./", "owner", "b2", false)
	n, err := b.MaterializeTurnCaptureReceipts(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, err = b.Store.GetTurnDigestByCaptureReceipt(ctx, last.ID)
	require.NoError(t, err)
	n, err = b.MaterializeTurnCaptureReceiptsForSession(ctx, first.SessionID, 1)
	require.NoError(t, err)
	require.Zero(t, n)
	require.ErrorIs(t, b.MaterializeTurnCaptureReceipt(ctx, first.ID), errCaptureReceiptIneligible)
	for _, before := range []chat.TurnCaptureReceipt{first, child} {
		after, err := storage.GetTurnCaptureReceipt(ctx, before.ID)
		require.NoError(t, err)
		require.Equal(t, before, after)
	}
	n, err = a.MaterializeTurnCaptureReceipts(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, err = a.Store.GetTurnDigestByCaptureReceipt(ctx, first.ID)
	require.NoError(t, err)
	b.Config.IncludeSubagents = true
	n, err = b.MaterializeTurnCaptureReceipts(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestCaptureReceiptConcurrentWorkspaceSweeps(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	storage, a, b := captureRouteFixture(t)
	// Separate SQLite connections and session managers, as on two CLI starts.
	cfg := chat.DefaultPersistentSessionStorageConfig(filepath.Dir(storage.Path()))
	cfg.Path, cfg.ImportLegacyJSON = storage.Path(), false
	other, err := chat.NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	manager := chat.NewSessionManager(other, nil)
	t.Cleanup(manager.Stop)
	b.Source = &ChatSessionSource{Manager: manager, UserID: "owner"}

	const perWorkspace = 4
	owners := []*Runtime{a, b}
	for i := 0; i < perWorkspace; i++ {
		for k, owner := range owners {
			seedRoute(t, storage, owner.Config.Workspace, "owner", fmt.Sprintf("receipt-%d-%d", i, k), false)
		}
	}
	type result struct {
		count int
		err   error
	}
	start := make(chan struct{})
	done := make(chan result, len(owners))
	for _, owner := range owners {
		go func() {
			<-start
			n, err := owner.MaterializeTurnCaptureReceipts(ctx, 2*perWorkspace)
			done <- result{n, err}
		}()
	}
	close(start)
	for range owners {
		got := <-done
		require.NoError(t, got.err)
		require.Equal(t, perWorkspace, got.count)
	}
	for k, owner := range owners {
		jobs, err := owner.Store.ListJobs(ctx, 20)
		require.NoError(t, err)
		require.Len(t, jobs, perWorkspace)
		for i := 0; i < perWorkspace; i++ {
			id := fmt.Sprintf("receipt-%d-%d", i, k)
			receipt, err := storage.GetTurnCaptureReceipt(ctx, id)
			require.NoError(t, err)
			require.Equal(t, "materialized", receipt.State)
			require.Zero(t, receipt.AttemptCount)
			_, err = owner.Store.GetTurnDigestByCaptureReceipt(ctx, id)
			require.NoError(t, err)
		}
	}
}

func TestCaptureReceiptIdentityAndReview(t *testing.T) {
	ctx := context.Background()
	storage, a, b := captureRouteFixture(t)
	receipt := seedRoute(t, storage, a.Config.Workspace, "owner", "owned", false)
	// Even if both runtime configuration fields drift, the store is bound to B.
	b.Config.Workspace = a.Config.Workspace
	require.ErrorIs(t, b.MaterializeTurnCaptureReceipt(ctx, receipt.ID), errCaptureReceiptIneligible)
	_, err := b.MaterializeTurnCaptureReceipts(ctx, 1)
	require.ErrorIs(t, err, errCaptureReceiptIneligible)
	source := a.Source.(*ChatSessionSource)
	source.UserID = ""
	_, err = a.MaterializeTurnCaptureReceipts(ctx, 1)
	require.ErrorContains(t, err, "requires user")
	require.ErrorIs(t, a.MaterializeTurnCaptureReceipt(ctx, receipt.ID), errCaptureReceiptIneligible)
	source.UserID = "owner"
	unchanged, err := storage.GetTurnCaptureReceipt(ctx, receipt.ID)
	require.NoError(t, err)
	require.Equal(t, receipt, unchanged)

	session := chat.NewSession("owner")
	session.SetContext(sessionmeta.WorkspacePath, a.Config.Workspace)
	msg := types.NewUserMessage("canonical")
	msg.Metadata.Set(types.MetadataKeyTurnID, "turn")
	session.AddMessage(*msg)
	bad, err := storage.SaveWithTurnCapture(ctx, session, chat.TurnCaptureReceipt{
		ID: "invalid", SessionID: session.ID, TurnID: "turn", RangeHash: "wrong",
	})
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		require.ErrorIs(t, a.MaterializeTurnCaptureReceipt(ctx, bad.ID), errCaptureReceiptIneligible)
	}
	current, err := storage.GetTurnCaptureReceipt(ctx, bad.ID)
	require.NoError(t, err)
	require.Equal(t, "canonical_review", current.LastError)
	require.EqualValues(t, 1, current.AttemptCount)
	_, err = a.Store.GetTurnDigestByCaptureReceipt(ctx, bad.ID)
	require.Error(t, err)
	_, err = storage.BeginSessionPurge(ctx, receipt.SessionID, "test")
	require.NoError(t, err)
	require.ErrorIs(t, storage.ValidateTurnCaptureReceipt(ctx, receipt), chat.ErrCaptureIdentity)
	require.Error(t, storage.MarkTurnCaptureReceiptMaterialized(ctx, receipt.ID))
	require.Error(t, storage.DeferTurnCaptureReceipt(ctx, receipt.ID, "late", time.Now()))
	report, err := a.PreviewJobBacklog(ctx, 10)
	require.NoError(t, err)
	require.NotNil(t, report.Receipts)
	require.Equal(t, 1, report.Receipts.Scanned)
	require.Equal(t, 1, report.Receipts.Review)
	require.Zero(t, report.Receipts.Due)
}

func TestCaptureReceiptBacklogReadOnlyAndScoped(t *testing.T) {
	ctx := context.Background()
	storage, a, b := captureRouteFixture(t)
	seed := func(id string) chat.TurnCaptureReceipt {
		return seedRoute(t, storage, a.Config.Workspace, "owner", id, false)
	}
	seedRoute(t, storage, b.Config.Workspace, "owner", "foreign", false)
	seedRoute(t, storage, a.Config.Workspace, "other", "other", false)
	seedRoute(t, storage, a.Config.Workspace, "owner", "child", true)
	zero := seed("zero")
	require.NoError(t, a.MaterializeTurnCaptureReceipt(ctx, zero.ID))
	acked, err := storage.GetTurnCaptureReceipt(ctx, zero.ID)
	require.NoError(t, err)
	require.NoError(t, storage.MarkTurnCaptureReceiptMaterialized(ctx, zero.ID))
	require.NoError(t, storage.DeferTurnCaptureReceipt(ctx, zero.ID, "late", time.Now()))
	stillAcked, err := storage.GetTurnCaptureReceipt(ctx, zero.ID)
	require.NoError(t, err)
	require.Equal(t, acked, stillAcked)
	require.NoError(t, a.MaterializeTurnCaptureReceipt(ctx, zero.ID))
	res, err := a.RunDueCaptureJobsBounded(ctx, TriggerSessionEnd, 1)
	require.NoError(t, err)
	require.Equal(t, 1, res.Processed, "%+v", res)
	failed := seed("failed")
	require.NoError(t, a.MaterializeTurnCaptureReceipt(ctx, failed.ID))
	jobs, err := a.Store.ListDueCaptureExtractionJobs(ctx, time.Now().UTC(), 10)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.NoError(t, a.Store.DeadLetterJob(ctx, jobs[0].ID, "not for diagnostics"))
	waiting := seed("waiting")
	require.NoError(t, storage.DeferTurnCaptureReceipt(ctx, waiting.ID, "capture_workspace_mismatch", time.Now().Add(time.Hour)))
	before, err := storage.GetTurnCaptureReceipt(ctx, waiting.ID)
	require.NoError(t, err)
	seed("due")
	report, err := a.PreviewJobBacklog(ctx, 10)
	require.NoError(t, err)
	require.True(t, report.JobsAvailable)
	r := report.Receipts
	require.NotNil(t, r)
	require.True(t, r.Complete)
	require.Equal(t, map[string]int{"materialized": 2, "captured": 2, "deferred": 1}, r.ByState)
	require.Equal(t, 1, r.Excluded)
	require.Equal(t, 1, r.DeferredReasons["capture_workspace_mismatch"])
	require.Equal(t, 1, r.DeferredNoJob)
	require.Equal(t, 2, r.NoJob)
	require.Equal(t, 1, r.Waiting)
	require.Equal(t, 1, r.Due)
	require.Equal(t, 1, r.Failed)
	require.Equal(t, 1, r.ZeroCandidates)
	require.NotNil(t, r.LatencyP95MS)
	data, err := json.Marshal(report)
	require.NoError(t, err)
	for _, value := range []string{waiting.SessionID, "not for diagnostics", "shared-turn", t.Name()} {
		require.NotContains(t, string(data), value)
	}
	page, err := a.PreviewJobBacklog(ctx, 2)
	require.NoError(t, err)
	require.False(t, page.Receipts.Complete)
	require.Equal(t, 2, page.Receipts.Scanned)
	after, err := storage.GetTurnCaptureReceipt(ctx, waiting.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, 1, a.Extractor.(*fakeExtractor).calls)
}
