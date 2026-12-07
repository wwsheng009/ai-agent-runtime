package subagentbatch

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestTurnSuspensionCarriesStatusLeaseFields pins the documented status/lease
// round-trip: parked -> delivering (lease owner + deadline) -> running
// (resumed_at recorded and lease cleared).
func TestTurnSuspensionCarriesStatusLeaseFields(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "status-lease-fields.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-status", TurnID: "turn-status", EpisodeID: "ep-status",
		RootScopeID: "sess-status", ObligationIDs: []string{"batch-status"}, ParkedAt: now,
	}))

	loaded, found, err := store.GetTurnSuspension(ctx, "sess-status", "turn-status")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, loaded.Status)
	require.Empty(t, loaded.LeaseOwner)
	require.True(t, loaded.LeaseUntil.IsZero())

	claimed, err := store.MarkTurnClaimed(ctx, "sess-status", "turn-status", "owner-lease")
	require.NoError(t, err)
	require.True(t, claimed)
	loaded, found, err = store.GetTurnSuspension(ctx, "sess-status", "turn-status")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusDelivering, loaded.Status)
	require.Equal(t, "owner-lease", loaded.LeaseOwner)
	require.False(t, loaded.LeaseUntil.IsZero())
	require.WithinDuration(t, time.Now().UTC().Add(TurnResumeLeaseWindow), loaded.LeaseUntil, 2*time.Second)
	require.Equal(t, 1, loaded.Attempt)
	require.True(t, loaded.ResumedAt.IsZero())

	submitted, err := store.MarkTurnSubmitted(ctx, "sess-status", "turn-status", "owner-lease")
	require.NoError(t, err)
	require.True(t, submitted)
	loaded, found, err = store.GetTurnSuspension(ctx, "sess-status", "turn-status")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusRunning, loaded.Status)
	require.False(t, loaded.ResumedAt.IsZero())
	require.Empty(t, loaded.LeaseOwner)
	require.True(t, loaded.LeaseUntil.IsZero())
}

// TestTurnStateLeaseExpiryRecovers pins the lease-expiry recovery path: a
// delivering row with an expired lease is listed as stale, and releasing it
// returns the turn to parked with the lease cleared.
func TestTurnStateLeaseExpiryRecovers(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "status-lease-expiry.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-lease", TurnID: "turn-lease", EpisodeID: "ep-lease",
		RootScopeID: "sess-lease", ObligationIDs: []string{"batch-lease"}, ParkedAt: now,
	}))

	// Claim in the past so the 30s lease is already expired.
	claimedAt := now.Add(-time.Minute)
	won, err := store.ClaimTurnResume(ctx, "sess-lease", "turn-lease", "owner-expired", claimedAt)
	require.NoError(t, err)
	require.True(t, won)

	stale, err := store.ListStaleTurnClaims(ctx, now, 10)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	require.Equal(t, "turn-lease", stale[0].TurnID)
	require.Equal(t, TurnStatusDelivering, stale[0].Status)
	require.Equal(t, "owner-expired", stale[0].LeaseOwner)
	require.True(t, stale[0].LeaseUntil.Before(now))

	released, err := store.ReleaseTurnClaim(ctx, "sess-lease", "turn-lease", "owner-expired")
	require.NoError(t, err)
	require.True(t, released)

	recovered, found, err := store.GetTurnSuspension(ctx, "sess-lease", "turn-lease")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, recovered.Status)
	require.Empty(t, recovered.LeaseOwner)
	require.True(t, recovered.LeaseUntil.IsZero())

	stale, err = store.ListStaleTurnClaims(ctx, now, 10)
	require.NoError(t, err)
	require.Empty(t, stale)
}
