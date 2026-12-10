package subagentbatch

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTurnStateTryLeaseSingleWinner(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "try-lease-single-winner.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-race", TurnID: "turn-race", EpisodeID: "ep-race",
		RootScopeID: "sess-race", ObligationIDs: []string{"batch-race"}, ParkedAt: now,
	}))
	record, found, err := store.GetTurn(ctx, "sess-race", "turn-race")
	require.NoError(t, err)
	require.True(t, found)

	var wg sync.WaitGroup
	start := make(chan struct{})
	var mu sync.Mutex
	winners := 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, won, leaseErr := store.TryLeaseTurn(ctx, "sess-race", "turn-race",
				"owner-"+string(rune('a'+idx)), record.Version, now, now.Add(TurnResumeLeaseWindow))
			if leaseErr != nil {
				t.Errorf("TryLeaseTurn: %v", leaseErr)
				return
			}
			if won {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}(i)
	}
	close(start)
	wg.Wait()
	require.Equal(t, 1, winners, "exactly one lease CAS may win")

	loaded, found, err := store.GetTurn(ctx, "sess-race", "turn-race")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusDelivering, loaded.Status)
	require.NotEmpty(t, loaded.LeaseOwner)
	// Leasing is not delivering: the budget is spent by
	// RecordTurnResumeDelivery once the parent accepted the resume.
	require.Zero(t, loaded.Attempt)
}

func TestTurnStateReparkEpoch(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "repark-epoch.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-epoch", TurnID: "turn-epoch", EpisodeID: "ep-epoch",
		RootScopeID: "sess-epoch", ObligationIDs: []string{"batch-epoch"}, ParkedAt: now,
	}))
	record, found, err := store.GetTurn(ctx, "sess-epoch", "turn-epoch")
	require.NoError(t, err)
	require.True(t, found)
	_, won, err := store.TryLeaseTurn(ctx, "sess-epoch", "turn-epoch", "owner-old",
		record.Version, now, now.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	_, err = store.MarkTurnRunning(ctx, "sess-epoch", "turn-epoch", "owner-old", now)
	require.NoError(t, err)

	reparked, err := store.CompleteTurn(ctx, "sess-epoch", "turn-epoch", 0, false, now)
	require.NoError(t, err)
	require.Equal(t, TurnStatusParked, reparked.Status)
	require.Equal(t, 1, reparked.Epoch)

	old, err := store.CompleteTurn(ctx, "sess-epoch", "turn-epoch", 0, false, now)
	require.NoError(t, err)
	require.Empty(t, old.Status, "an old epoch must not complete the new epoch")

	record, found, err = store.GetTurn(ctx, "sess-epoch", "turn-epoch")
	require.NoError(t, err)
	require.True(t, found)
	_, won, err = store.TryLeaseTurn(ctx, "sess-epoch", "turn-epoch", "owner-new",
		record.Version, now, now.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	_, err = store.MarkTurnRunning(ctx, "sess-epoch", "turn-epoch", "owner-new", now)
	require.NoError(t, err)
	consumed, err := store.MarkResultsConsumed(ctx, "sess-epoch", "turn-epoch", 1, now)
	require.NoError(t, err)
	require.True(t, consumed)

	fresh, err := store.CompleteTurn(ctx, "sess-epoch", "turn-epoch", 1, true, now)
	require.NoError(t, err)
	require.Equal(t, TurnStatusDone, fresh.Status)
	require.True(t, fresh.ResultsConsumed)
	require.False(t, fresh.CompletedAt.IsZero())
}
func TestTurnStateResultsNotConsumed(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "results-not-consumed.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-results", TurnID: "turn-results", EpisodeID: "ep-results",
		RootScopeID: "sess-results", ObligationIDs: []string{"batch-results"}, ParkedAt: now,
	}))
	record, found, err := store.GetTurn(ctx, "sess-results", "turn-results")
	require.NoError(t, err)
	require.True(t, found)
	_, won, err := store.TryLeaseTurn(ctx, "sess-results", "turn-results", "owner-results",
		record.Version, now, now.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	_, err = store.MarkTurnRunning(ctx, "sess-results", "turn-results", "owner-results", now)
	require.NoError(t, err)

	completion, err := store.CompleteTurn(ctx, "sess-results", "turn-results", 0, false, now)
	require.NoError(t, err)
	require.Equal(t, TurnStatusParked, completion.Status)
	require.False(t, completion.ResultsConsumed)
	require.Equal(t, 1, completion.Epoch, "unconsumed results advance the epoch")
	require.True(t, completion.CompletedAt.IsZero())
}
