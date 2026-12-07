package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestSweepParkedTurnRecordsUsesProjection(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "sweep-projection")
	now := time.Now().UTC().Truncate(time.Millisecond)
	park := func(sessionID, turnID, episodeID string) {
		require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			SessionID: sessionID, TurnID: turnID, EpisodeID: episodeID,
			RootScopeID: sessionID, ObligationIDs: []string{"batch-" + turnID},
			ParkedAt: now,
		}))
	}
	park("sess-proj-sweep-a", "turn-proj-sweep-a", "ep-a")
	park("sess-proj-sweep-b", "turn-proj-sweep-b", "ep-b")

	store, ok := batches.(interface {
		subagentbatch.TurnStateStore
		MarkTurnResultsConsumedIfMatch(ctx context.Context, sessionID, turnID, episodeID string, parkedAt time.Time, Epoch int) (bool, error)
	})
	require.True(t, ok)
	consumed, err := store.MarkTurnResultsConsumedIfMatch(ctx, "sess-proj-sweep-a", "turn-proj-sweep-a", "ep-a", now, 0)
	require.NoError(t, err)
	require.True(t, consumed)

	records, err := sweepParkedTurnRecords(ctx, batches)
	require.NoError(t, err)
	require.Len(t, records, 2, "the projection preserves the legacy sweep work set")

	all, err := batches.ListAllTurnSuspensions(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2, "the legacy scan still sees both suspensions")

	state, found, err := batches.GetTurnSuspension(ctx, "sess-proj-sweep-a", "turn-proj-sweep-a")
	require.NoError(t, err)
	require.True(t, found)
	_, leased, err := store.TryLeaseTurn(ctx, "sess-proj-sweep-a", "turn-proj-sweep-a", "sweep-owner",
		state.Version, now, now.Add(subagentbatch.TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.False(t, leased, "a consumed turn must not be re-leased by the sweep path")
	state, found, err = batches.GetTurnSuspension(ctx, "sess-proj-sweep-a", "turn-proj-sweep-a")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, state.Status)
	require.True(t, state.ResultsConsumed, "consuming results must leave a durable watermark")
}
