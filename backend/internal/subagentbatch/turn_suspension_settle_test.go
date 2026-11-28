package subagentbatch

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettleTurnSuspensionBumpExhaustAndClear(t *testing.T) {
	ctx := context.Background()
	store := newTurnSuspensionConcurrencyStore(t, "settle-transition")
	settler, ok := store.(TurnSuspensionSettlementStore)
	require.True(t, ok)

	retryRecord := parkConcurrencyRecord(t, store, "turn-settle-retry", []string{"batch-result"})
	outcome, err := settler.SettleTurnSuspension(ctx, retryRecord, 2)
	require.NoError(t, err)
	require.Equal(t, TurnSettlementRetryBumped, outcome)
	current, ok, err := store.GetTurnSuspension(ctx, "sess-turn-settle-retry", "turn-settle-retry")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 1, current.ResultsRetryCount)
	require.Equal(t, 1, current.SettlementEpoch)
	require.Equal(t, retryRecord.Version+1, current.Version)

	outcome, err = settler.SettleTurnSuspension(ctx, current, 2)
	require.NoError(t, err)
	require.Equal(t, TurnSettlementRetryBumped, outcome)
	current, ok, err = store.GetTurnSuspension(ctx, "sess-turn-settle-retry", "turn-settle-retry")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 2, current.ResultsRetryCount)

	outcome, err = settler.SettleTurnSuspension(ctx, current, 2)
	require.NoError(t, err)
	require.Equal(t, TurnSettlementRetryExhausted, outcome)
	afterExhaustion, ok, err := store.GetTurnSuspension(ctx, "sess-turn-settle-retry", "turn-settle-retry")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, current.Version, afterExhaustion.Version, "exhaustion must not mutate the record")

	clearRecord := parkConcurrencyRecord(t, store, "turn-settle-clear", []string{"job-1"})
	outcome, err = settler.SettleTurnSuspension(ctx, clearRecord, 2)
	require.NoError(t, err)
	require.Equal(t, TurnSettlementCleared, outcome)
	_, ok, err = store.GetTurnSuspension(ctx, "sess-turn-settle-clear", "turn-settle-clear")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestSettleTurnSuspensionStaleSnapshotKeepsRow(t *testing.T) {
	ctx := context.Background()
	store := newTurnSuspensionConcurrencyStore(t, "settle-stale")
	settler, ok := store.(TurnSuspensionSettlementStore)
	require.True(t, ok)

	retryStale := parkConcurrencyRecord(t, store, "turn-settle-stale-retry", []string{"batch-result"})
	appended, _, changed, err := AppendTurnSuspensionObligation(
		ctx,
		store,
		"sess-turn-settle-stale-retry",
		"turn-settle-stale-retry",
		"ep-turn-settle-stale-retry",
		"sess-turn-settle-stale-retry",
		"batch-extra",
		false,
	)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, retryStale.SettlementEpoch+1, appended.SettlementEpoch)

	outcome, err := settler.SettleTurnSuspension(ctx, retryStale, 2)
	require.NoError(t, err)
	require.Equal(t, TurnSettlementStale, outcome)
	current, ok, err := store.GetTurnSuspension(ctx, "sess-turn-settle-stale-retry", "turn-settle-stale-retry")
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, current.ObligationIDs, "batch-extra")

	clearStale := parkConcurrencyRecord(t, store, "turn-settle-stale-clear", []string{"job-1"})
	_, _, changed, err = AppendTurnSuspensionObligation(
		ctx,
		store,
		"sess-turn-settle-stale-clear",
		"turn-settle-stale-clear",
		"ep-turn-settle-stale-clear",
		"sess-turn-settle-stale-clear",
		"batch-extra",
		false,
	)
	require.NoError(t, err)
	require.True(t, changed)

	outcome, err = settler.SettleTurnSuspension(ctx, clearStale, 2)
	require.NoError(t, err)
	require.Equal(t, TurnSettlementStale, outcome)
	current, ok, err = store.GetTurnSuspension(ctx, "sess-turn-settle-stale-clear", "turn-settle-stale-clear")
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, current.ObligationIDs, "batch-extra")
}
