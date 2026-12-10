package commands

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestLocalResultsReceiptRefusesNewSegmentInSameEpisode(t *testing.T) {
	ctx := context.Background()
	store := newDurableTestSubagentBatchStore(t)
	host := &localChatRuntimeHost{SubagentBatches: store}
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: "receipt-parent", TurnID: "receipt-turn", EpisodeID: "receipt-episode",
		RootScopeID: "receipt-parent", ObligationIDs: []string{"batch-a"}, ParkedAt: time.Now().UTC(),
	}))
	old, found, err := store.GetTurnSuspension(ctx, "receipt-parent", "receipt-turn")
	require.NoError(t, err)
	require.True(t, found)

	// Appending work preserves the episode, but the old delivered result packet
	// must not acknowledge the expanded cohort.
	expanded := *old
	require.True(t, expanded.AppendObligation("batch-b"))
	require.NoError(t, store.ParkTurnSuspension(ctx, &expanded))
	current, found, err := store.GetTurnSuspension(ctx, old.SessionID, old.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, old.EpisodeID, current.EpisodeID)
	require.NotEqual(t, old.SettlementIdentity(), current.SettlementIdentity())
	matched, err := host.markLocalTurnResultsConsumed(ctx, old.SessionID, old.TurnID, old.EpisodeID, old.SettlementIdentity())
	require.NoError(t, err)
	require.False(t, matched)
	after, found, err := store.GetTurnSuspension(ctx, old.SessionID, old.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, after.ResultsConsumed)

	matched, err = host.markLocalTurnResultsConsumed(ctx, current.SessionID, current.TurnID, current.EpisodeID, current.SettlementIdentity())
	require.NoError(t, err)
	require.True(t, matched)
	matched, err = host.markLocalTurnResultsConsumed(ctx, current.SessionID, current.TurnID, current.EpisodeID, current.SettlementIdentity())
	require.NoError(t, err)
	require.True(t, matched, "an exact receipt replay is idempotent")
}
