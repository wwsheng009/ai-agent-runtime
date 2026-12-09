package subagentbatch

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestBatchPersistsParentEpisode pins U2: one batch execution must carry the
// parent episode so a resumed parent can reject stale-episode obligations.
func TestBatchPersistsParentEpisode(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "episode.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	created, err := store.CreateBatch(ctx, &SubagentBatch{
		BatchID:         "batch-episode",
		RootScopeID:     "sess-episode",
		ParentSessionID: "sess-episode",
		ParentTurnID:    "turn-episode",
		ParentEpisodeID: "ep-42",
		ExecutionMode:   ExecutionModeBackground,
		Status:          BatchQueued,
		TaskCount:       1,
		CreatedAt:       time.Now().UTC(),
		UpdatedAt:       time.Now().UTC(),
	}, nil)
	require.NoError(t, err)
	require.True(t, created)

	loaded, err := store.GetBatch(ctx, "batch-episode")
	require.NoError(t, err)
	require.NotNil(t, loaded)
	require.Equal(t, "ep-42", loaded.ParentEpisodeID)

	updated, err := store.UpdateBatch(ctx, "batch-episode", -1, func(b *SubagentBatch) {
		b.Status = BatchRunning
	})
	require.NoError(t, err)
	require.Equal(t, "ep-42", updated.ParentEpisodeID)

	batches, err := store.ListBatches(ctx, BatchFilter{ParentSessionID: "sess-episode"})
	require.NoError(t, err)
	require.Len(t, batches, 1)
	require.Equal(t, "ep-42", batches[0].ParentEpisodeID)
}
