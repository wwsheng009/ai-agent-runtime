package subagentbatch

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type parkedTurnStateTestStore interface {
	BatchStore
	ParkedTurnStateStore
	MarkParkedTurnClaimed(ctx context.Context, sessionID, turnID, claimedBy string) (bool, error)
	MarkTurnResultsConsumedIfMatch(ctx context.Context, sessionID, turnID, episodeID string, parkedAt time.Time, settlementEpoch int) (bool, error)
	BumpUnconsumedSettlementRetry(ctx context.Context, sessionID, turnID, episodeID string, parkedAt time.Time, expectedVersion int64, maxRetries int) (bool, error)
}

func openParkedTurnStateStore(t *testing.T, name string) parkedTurnStateTestStore {
	t.Helper()
	raw, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), name)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	store, ok := raw.(parkedTurnStateTestStore)
	require.True(t, ok, "the SQLite store must expose the parked-turn projection")
	return store
}

func TestParkedTurnStateProjectionTracksParkAndClear(t *testing.T) {
	ctx := context.Background()
	store := openParkedTurnStateStore(t, "parked-state.db")
	now := time.Now().UTC().Truncate(time.Millisecond)

	record := &TurnSuspension{
		SessionID:       "sess-1",
		TurnID:          "turn-1",
		EpisodeID:       "ep-1",
		RootScopeID:     "root-1",
		ObligationIDs:   []string{"batch-1"},
		ParkedAt:        now,
		SettlementEpoch: 2,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))

	state, found, err := store.GetParkedTurnState(ctx, "sess-1", "turn-1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ParkedTurnStateParked, state.State)
	require.Equal(t, "ep-1", state.EpisodeID)
	require.Equal(t, "root-1", state.RootScopeID)
	require.Equal(t, 2, state.SettlementEpoch)
	require.True(t, state.NextAttemptAt.IsZero())

	applied, err := store.UpdateParkedTurnState(ctx, "sess-1", "turn-1", ParkedTurnStateWakeReady, now.Add(-time.Second))
	require.NoError(t, err)
	require.True(t, applied)
	due, err := store.ListDueParkedTurns(ctx, now, 10)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, "turn-1", due[0].TurnID)

	applied, err = store.UpdateParkedTurnState(ctx, "sess-1", "turn-1", ParkedTurnStateWakeReady, now.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, applied)
	due, err = store.ListDueParkedTurns(ctx, now, 10)
	require.NoError(t, err)
	require.Empty(t, due, "a future attempt is not due")

	_, err = store.MarkTurnResultsConsumedIfMatch(ctx, "sess-1", "turn-1", "ep-1", now, 2)
	require.NoError(t, err)
	state, found, err = store.GetParkedTurnState(ctx, "sess-1", "turn-1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ParkedTurnStateConsumed, state.State)
	require.False(t, state.ConsumedAt.IsZero())

	require.NoError(t, store.ClearTurnSuspension(ctx, "sess-1", "turn-1"))
	_, found, err = store.GetParkedTurnState(ctx, "sess-1", "turn-1")
	require.NoError(t, err)
	require.False(t, found, "clearing the suspension must clear the projection")
}

func TestMarkParkedTurnWakeReadyIsCAS(t *testing.T) {
	ctx := context.Background()
	store := openParkedTurnStateStore(t, "parked-state-ready.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	record := &TurnSuspension{
		SessionID: "sess-ready", TurnID: "turn-ready", EpisodeID: "ep-ready",
		RootScopeID: "root-ready", ObligationIDs: []string{"batch-ready"}, ParkedAt: now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))

	applied, err := store.MarkParkedTurnWakeReady(ctx, "sess-ready", "turn-ready")
	require.NoError(t, err)
	require.True(t, applied)
	state, found, err := store.GetParkedTurnState(ctx, "sess-ready", "turn-ready")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ParkedTurnStateWakeReady, state.State)
	due, err := store.ListDueParkedTurns(ctx, now, 10)
	require.NoError(t, err)
	require.Len(t, due, 1)

	applied, err = store.MarkParkedTurnWakeReady(ctx, "sess-ready", "turn-ready")
	require.NoError(t, err)
	require.False(t, applied, "a turn already armed is not a second transition")

	_, err = store.MarkTurnResultsConsumedIfMatch(ctx, "sess-ready", "turn-ready", "ep-ready", now, 0)
	require.NoError(t, err)
	applied, err = store.MarkParkedTurnWakeReady(ctx, "sess-ready", "turn-ready")
	require.NoError(t, err)
	require.False(t, applied, "a consumed turn must not be re-armed")
}

func TestParkedTurnClaimTransitions(t *testing.T) {
	ctx := context.Background()
	store := openParkedTurnStateStore(t, "parked-state-claim.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	park := func(episode string) {
		require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
			SessionID: "sess-claim", TurnID: "turn-claim", EpisodeID: episode,
			RootScopeID: "sess-claim", ObligationIDs: []string{"batch-claim"}, ParkedAt: now,
		}))
	}
	park("ep-claim")

	applied, err := store.MarkParkedTurnWakeReady(ctx, "sess-claim", "turn-claim")
	require.NoError(t, err)
	require.True(t, applied)
	applied, err = store.MarkParkedTurnClaimed(ctx, "sess-claim", "turn-claim", "claim-key-1")
	require.NoError(t, err)
	require.True(t, applied)
	state, found, err := store.GetParkedTurnState(ctx, "sess-claim", "turn-claim")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ParkedTurnStateClaimed, state.State)
	require.Equal(t, "claim-key-1", state.ClaimedBy)

	applied, err = store.MarkParkedTurnSubmitted(ctx, "sess-claim", "turn-claim", "claim-key-1")
	require.NoError(t, err)
	require.True(t, applied)
	state, _, err = store.GetParkedTurnState(ctx, "sess-claim", "turn-claim")
	require.NoError(t, err)
	require.Equal(t, ParkedTurnStateSubmitted, state.State)
	require.False(t, state.SubmittedAt.IsZero())

	applied, err = store.ReleaseParkedTurnClaim(ctx, "sess-claim", "turn-claim", "claim-key-1")
	require.NoError(t, err)
	require.True(t, applied, "releasing an already submitted claim is an idempotent no-op")
	state, _, err = store.GetParkedTurnState(ctx, "sess-claim", "turn-claim")
	require.NoError(t, err)
	require.Equal(t, ParkedTurnStateSubmitted, state.State, "release must not reopen a submitted turn")

	park("ep-claim-2")
	applied, err = store.MarkParkedTurnClaimed(ctx, "sess-claim", "turn-claim", "claim-key-2")
	require.NoError(t, err)
	require.True(t, applied, "a fresh park is claimable directly")
	applied, err = store.ReleaseParkedTurnClaim(ctx, "sess-claim", "turn-claim", "claim-key-2")
	require.NoError(t, err)
	require.True(t, applied)
	state, _, err = store.GetParkedTurnState(ctx, "sess-claim", "turn-claim")
	require.NoError(t, err)
	require.Equal(t, ParkedTurnStateWakeReady, state.State)
	require.Empty(t, state.ClaimedBy)
}

func TestParkedTurnStateProjectionResetsOnRepark(t *testing.T) {
	ctx := context.Background()
	store := openParkedTurnStateStore(t, "parked-state-repark.db")
	now := time.Now().UTC().Truncate(time.Millisecond)

	record := &TurnSuspension{
		SessionID: "sess-2", TurnID: "turn-2", EpisodeID: "ep-old",
		RootScopeID: "root-2", ObligationIDs: []string{"batch-2"}, ParkedAt: now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	_, err := store.MarkTurnResultsConsumedIfMatch(ctx, "sess-2", "turn-2", "ep-old", now, 0)
	require.NoError(t, err)

	next := &TurnSuspension{
		SessionID: "sess-2", TurnID: "turn-2", EpisodeID: "ep-new",
		RootScopeID: "root-2", ObligationIDs: []string{"batch-3"}, ParkedAt: now.Add(time.Minute),
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, next))

	state, found, err := store.GetParkedTurnState(ctx, "sess-2", "turn-2")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ParkedTurnStateParked, state.State)
	require.Equal(t, "ep-new", state.EpisodeID)
	require.Equal(t, 0, state.Attempt)
	require.True(t, state.ConsumedAt.IsZero(), "a new park episode starts unconsumed")
	require.True(t, state.NextAttemptAt.IsZero())
}

func TestParkedTurnStateProjectionAdvancesOnSettlementRetry(t *testing.T) {
	ctx := context.Background()
	store := openParkedTurnStateStore(t, "parked-state-retry.db")
	now := time.Now().UTC().Truncate(time.Millisecond)

	record := &TurnSuspension{
		SessionID: "sess-3", TurnID: "turn-3", EpisodeID: "ep-3",
		RootScopeID: "root-3", ObligationIDs: []string{"batch-4"}, ParkedAt: now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	stored, found, err := store.GetTurnSuspension(ctx, "sess-3", "turn-3")
	require.NoError(t, err)
	require.True(t, found)

	applied, err := store.BumpUnconsumedSettlementRetry(
		ctx, "sess-3", "turn-3", "ep-3", now, stored.Version, MaxUnconsumedSettlementRetries,
	)
	require.NoError(t, err)
	require.True(t, applied)

	state, found, err := store.GetParkedTurnState(ctx, "sess-3", "turn-3")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ParkedTurnStateParked, state.State)
	require.Equal(t, 1, state.SettlementEpoch)
	require.Equal(t, 1, state.Attempt)
}
