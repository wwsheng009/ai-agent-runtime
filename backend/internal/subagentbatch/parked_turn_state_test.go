package subagentbatch

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type turnStateTestStore interface {
	BatchStore
	TurnStateStore
	MarkTurnResultsConsumedIfMatch(ctx context.Context, sessionID, turnID, episodeID string, parkedAt time.Time, Epoch int) (bool, error)
	BumpUnconsumedSettlementRetry(ctx context.Context, sessionID, turnID, episodeID string, parkedAt time.Time, expectedVersion int64, maxRetries int) (bool, error)
}

func openTurnStateStore(t *testing.T, name string) turnStateTestStore {
	t.Helper()
	raw, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), name)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	store, ok := raw.(turnStateTestStore)
	require.True(t, ok, "the SQLite store must expose the parked-turn projection")
	return store
}

func TestTurnStateProjectionTracksParkAndClear(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "parked-state.db")
	now := time.Now().UTC().Truncate(time.Millisecond)

	record := &TurnSuspension{
		SessionID:     "sess-1",
		TurnID:        "turn-1",
		EpisodeID:     "ep-1",
		RootScopeID:   "root-1",
		ObligationIDs: []string{"batch-1"},
		ParkedAt:      now,
		Epoch:         2,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))

	state, found, err := store.GetTurn(ctx, "sess-1", "turn-1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, state.Status)
	require.Equal(t, "ep-1", state.EpisodeID)
	require.Equal(t, "root-1", state.RootScopeID)
	require.Equal(t, 2, state.Epoch)

	parked, err := store.ListParkedTurns(ctx, 10)
	require.NoError(t, err)
	require.Len(t, parked, 1)
	require.Equal(t, "turn-1", parked[0].TurnID)

	consumed, err := store.MarkResultsConsumed(ctx, "sess-1", "turn-1", 2, now)
	require.NoError(t, err)
	require.True(t, consumed)
	state, found, err = store.GetTurn(ctx, "sess-1", "turn-1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, state.Status, "consuming results does not complete the turn")
	require.True(t, state.ResultsConsumed)
	require.True(t, state.CompletedAt.IsZero())

	require.NoError(t, store.ClearTurnSuspension(ctx, "sess-1", "turn-1"))
	_, found, err = store.GetTurn(ctx, "sess-1", "turn-1")
	require.NoError(t, err)
	require.False(t, found, "clearing the suspension must clear the projection")
}

func TestTurnStateLeaseLifecycle(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "parked-state-lease.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-lease", TurnID: "turn-lease", EpisodeID: "ep-lease",
		RootScopeID: "sess-lease", ObligationIDs: []string{"batch-lease"}, ParkedAt: now,
	}))
	record, found, err := store.GetTurn(ctx, "sess-lease", "turn-lease")
	require.NoError(t, err)
	require.True(t, found)

	leased, won, err := store.TryLeaseTurn(ctx, "sess-lease", "turn-lease",
		"owner-1", record.Version, now, now.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	require.Equal(t, TurnStatusDelivering, leased.Status)
	require.Equal(t, "owner-1", leased.LeaseOwner)

	// A second lease on the delivering row loses the CAS.
	_, won, err = store.TryLeaseTurn(ctx, "sess-lease", "turn-lease",
		"owner-2", leased.Version, now, now.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.False(t, won)

	running, err := store.MarkTurnRunning(ctx, "sess-lease", "turn-lease", "owner-1", now)
	require.NoError(t, err)
	require.True(t, running)
	state, found, err := store.GetTurn(ctx, "sess-lease", "turn-lease")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusRunning, state.Status)
	require.Empty(t, state.LeaseOwner)
	require.False(t, state.ResumedAt.IsZero())

	// A released delivering row returns to parked.
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-lease-2", TurnID: "turn-lease-2", EpisodeID: "ep-lease-2",
		RootScopeID: "sess-lease-2", ObligationIDs: []string{"batch-lease-2"}, ParkedAt: now,
	}))
	record, _, err = store.GetTurn(ctx, "sess-lease-2", "turn-lease-2")
	require.NoError(t, err)
	_, won, err = store.TryLeaseTurn(ctx, "sess-lease-2", "turn-lease-2",
		"owner-2", record.Version, now, now.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	released, err := store.ReleaseTurnLease(ctx, "sess-lease-2", "turn-lease-2", "owner-2", now)
	require.NoError(t, err)
	require.True(t, released)
	state, _, err = store.GetTurn(ctx, "sess-lease-2", "turn-lease-2")
	require.NoError(t, err)
	require.Equal(t, TurnStatusParked, state.Status)
	require.Empty(t, state.LeaseOwner)
}

func TestTurnStateProjectionResetsOnRepark(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "parked-state-repark.db")
	now := time.Now().UTC().Truncate(time.Millisecond)

	record := &TurnSuspension{
		SessionID: "sess-2", TurnID: "turn-2", EpisodeID: "ep-old",
		RootScopeID: "root-2", ObligationIDs: []string{"batch-2"}, ParkedAt: now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	_, err := store.MarkResultsConsumed(ctx, "sess-2", "turn-2", 0, now)
	require.NoError(t, err)

	next := &TurnSuspension{
		SessionID: "sess-2", TurnID: "turn-2", EpisodeID: "ep-new",
		RootScopeID: "root-2", ObligationIDs: []string{"batch-3"}, ParkedAt: now.Add(time.Minute),
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, next))

	state, found, err := store.GetTurn(ctx, "sess-2", "turn-2")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, state.Status)
	require.Equal(t, "ep-new", state.EpisodeID)
	require.Equal(t, 0, state.Attempt)
	require.False(t, state.ResultsConsumed, "a new park episode starts unconsumed")
	require.True(t, state.CompletedAt.IsZero(), "a new park episode starts unconsumed")
	require.True(t, state.NextAttemptAt.IsZero())
}

func TestTurnStateProjectionAdvancesOnSettlementRetry(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "parked-state-retry.db")
	now := time.Now().UTC().Truncate(time.Millisecond)

	record := &TurnSuspension{
		SessionID: "sess-3", TurnID: "turn-3", EpisodeID: "ep-3",
		RootScopeID: "root-3", ObligationIDs: []string{"batch-4"}, ParkedAt: now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	stored, found, err := store.GetTurn(ctx, "sess-3", "turn-3")
	require.NoError(t, err)
	require.True(t, found)

	applied, err := store.BumpUnconsumedSettlementRetry(
		ctx, "sess-3", "turn-3", "ep-3", now, stored.Version, MaxUnconsumedSettlementRetries,
	)
	require.NoError(t, err)
	require.True(t, applied)

	state, found, err := store.GetTurn(ctx, "sess-3", "turn-3")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, state.Status)
	require.Zero(t, state.Epoch, "an unconsumed retry spends attempt, not epoch")
	require.Equal(t, 1, state.Attempt)
}
