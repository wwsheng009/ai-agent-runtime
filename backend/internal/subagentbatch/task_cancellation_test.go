package subagentbatch

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTaskCancellationIntentIsIdempotentAndNotTerminal(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	batch, tasks := sampleBatch(t, "", "parent")
	_, err := store.CreateBatch(ctx, batch, tasks)
	require.NoError(t, err)
	requests := store.(TaskCancellationStore)
	require.NoError(t, requests.RequestTaskCancellation(ctx, batch.BatchID, "task-a", " first reason "))
	first, err := requests.ListTaskCancellationRequests(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Len(t, first, 1)
	require.Equal(t, "first reason", first[0].Reason)
	require.False(t, first[0].RequestedAt.IsZero())
	require.NoError(t, requests.RequestTaskCancellation(ctx, batch.BatchID, "task-a", "replacement"))
	again, err := requests.ListTaskCancellationRequests(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Equal(t, first, again)
	live, err := store.GetTask(ctx, batch.BatchID, "task-a")
	require.NoError(t, err)
	require.Equal(t, TaskReady, live.Status)
	require.Equal(t, int64(1), live.Version)
	require.Nil(t, live.FinishedAt)
	b, err := store.GetBatch(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Nil(t, b.CancelRequestedAt, "a task request is never a batch request")
}

func TestTaskCancellationRejectsMissingAndTerminalTargets(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	batch, tasks := sampleBatch(t, "", "parent")
	_, err := store.CreateBatch(ctx, batch, tasks)
	require.NoError(t, err)
	requests := store.(TaskCancellationStore)
	for _, ids := range [][2]string{{"", "task-a"}, {batch.BatchID, ""}, {"missing", "task-a"}, {batch.BatchID, "missing"}} {
		require.Error(t, requests.RequestTaskCancellation(ctx, ids[0], ids[1], "close"))
	}
	_, err = store.UpdateTask(ctx, batch.BatchID, "task-a", 1, func(task *SubagentTaskRecord) { task.Status = TaskCanceled })
	require.NoError(t, err)
	var conflict *VersionConflictError
	require.ErrorAs(t, requests.RequestTaskCancellation(ctx, batch.BatchID, "task-a", "close"), &conflict)
	_, err = store.UpdateBatch(ctx, batch.BatchID, 1, func(b *SubagentBatch) { b.Status = BatchCanceled })
	require.NoError(t, err)
	require.ErrorAs(t, requests.RequestTaskCancellation(ctx, batch.BatchID, "task-b", "close"), &conflict)
	pending, err := requests.ListTaskCancellationRequests(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Empty(t, pending)
}

func TestTaskCancellationPersistsAcrossReopenAndMigrationReplay(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "batch.db")
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	batch, tasks := sampleBatch(t, "", "parent")
	_, err = store.CreateBatch(ctx, batch, tasks)
	require.NoError(t, err)
	require.NoError(t, store.(TaskCancellationStore).RequestTaskCancellation(ctx, batch.BatchID, "task-a", "persist me"))
	require.NoError(t, store.Close())
	for i := 0; i < 2; i++ {
		reopened, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
		require.NoError(t, err)
		pending, err := reopened.(TaskCancellationStore).ListTaskCancellationRequests(ctx, batch.BatchID)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		require.Equal(t, "persist me", pending[0].Reason)
		require.NoError(t, reopened.Close())
	}
}

func TestTaskCancellationPruneRemovesOnlyEligibleRequests(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	requests := store.(TaskCancellationStore)
	old := Now().Add(-2 * time.Hour)
	ids := make(map[string]string)
	for _, kind := range []string{"old", "pinned", "live"} {
		batch, tasks := sampleBatch(t, "", kind)
		_, err := store.CreateBatch(ctx, batch, tasks)
		require.NoError(t, err)
		ids[kind] = batch.BatchID
		require.NoError(t, requests.RequestTaskCancellation(ctx, batch.BatchID, "task-a", kind))
		if kind != "live" {
			_, err = store.UpdateBatch(ctx, batch.BatchID, 1, func(b *SubagentBatch) {
				b.Status = BatchCanceled
				b.FinishedAt = &old
			})
			require.NoError(t, err)
		}
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "parent", TurnID: "turn", EpisodeID: "episode", RootScopeID: "parent",
		ObligationIDs: []string{ids["pinned"]}, ParkedAt: Now(),
	}))
	n, err := store.(TerminalBatchPruner).PruneTerminalBatches(ctx, Now().Add(-time.Hour), 100)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	for kind, id := range ids {
		pending, err := requests.ListTaskCancellationRequests(ctx, id)
		require.NoError(t, err)
		if kind == "old" {
			require.Empty(t, pending)
		} else {
			require.Len(t, pending, 1)
		}
	}
}
