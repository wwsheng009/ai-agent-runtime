package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestTurnResumeTimedOutOutcomeReleasesParent completes the terminal-outcome
// matrix for U4: a timed-out child must also release the parked parent with a
// consumable timed_out view, not keep it waiting.
func TestTurnResumeTimedOutOutcomeReleasesParent(t *testing.T) {
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "turn-resume-timeout.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	seedAgentSettleBatch(t, store, "batch-timeout", subagentbatch.BatchTimedOut)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-timeout", EpisodeID: "ep-timeout", SessionID: "sess-timeout",
		RootScopeID: "sess-timeout", ObligationIDs: []string{"batch-timeout"},
	}))

	var delivered []supervision.ResumeDelivery
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, d supervision.ResumeDelivery) error {
			delivered = append(delivered, d)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, "sess-timeout", "turn-timeout")
	require.NoError(t, err)
	require.True(t, result.Injected, "a timed-out child must release the parent")

	require.Len(t, delivered, 1)
	var seen bool
	for _, view := range delivered[0].Views {
		if view.ID == "batch-timeout" {
			seen = true
			require.Equal(t, subagentbatch.ObligationTimedOut, view.State)
			require.True(t, view.Terminal)
			require.Equal(t, subagentbatch.ResultDispositionUnavailable,
				mustRecordDisposition(t, store, "batch-timeout"))
		}
	}
	require.True(t, seen)
}

func mustRecordDisposition(t *testing.T, store subagentbatch.BatchStore, batchID string) subagentbatch.ResultDisposition {
	t.Helper()
	batch, err := store.GetBatch(context.Background(), batchID)
	require.NoError(t, err)
	record, ok := subagentbatch.ExecutionRecordFromBatch(batch)
	require.True(t, ok)
	return record.Disposition
}
