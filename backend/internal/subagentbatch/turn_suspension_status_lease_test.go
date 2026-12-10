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

	leased, won, err := store.TryLeaseTurn(ctx, "sess-status", "turn-status", "owner-lease",
		loaded.Version, now, now.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	loaded = leased
	found = true
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusDelivering, loaded.Status)
	require.Equal(t, "owner-lease", loaded.LeaseOwner)
	require.False(t, loaded.LeaseUntil.IsZero())
	require.WithinDuration(t, time.Now().UTC().Add(TurnResumeLeaseWindow), loaded.LeaseUntil, 2*time.Second)
	// A lease starts a delivery attempt but does not spend the bounded resume
	// budget: only an accepted delivery (RecordTurnResumeDelivery) counts, so a
	// crash between lease and injection cannot burn a retry.
	require.Zero(t, loaded.Attempt)
	require.True(t, loaded.ResumedAt.IsZero())

	submitted, err := store.MarkTurnRunning(ctx, "sess-status", "turn-status", "owner-lease", time.Now().UTC())
	require.NoError(t, err)
	require.True(t, submitted)
	loaded, found, err = store.GetTurn(ctx, "sess-status", "turn-status")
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
	armed, found, err := store.GetTurn(ctx, "sess-lease", "turn-lease")
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, err)
	_, won, err := store.TryLeaseTurn(ctx, "sess-lease", "turn-lease", "owner-expired",
		armed.Version, claimedAt, claimedAt.Add(TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)

	stale, err := store.ListExpiredLeases(ctx, now, 10)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	require.Equal(t, "turn-lease", stale[0].TurnID)
	require.Equal(t, TurnStatusDelivering, stale[0].Status)
	require.Equal(t, "owner-expired", stale[0].LeaseOwner)
	require.True(t, stale[0].LeaseUntil.Before(now))

	released, err := store.ReleaseTurnLease(ctx, "sess-lease", "turn-lease", "owner-expired", now)
	require.NoError(t, err)
	require.True(t, released)

	recovered, found, err := store.GetTurn(ctx, "sess-lease", "turn-lease")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, recovered.Status)
	require.Empty(t, recovered.LeaseOwner)
	require.True(t, recovered.LeaseUntil.IsZero())

	stale, err = store.ListExpiredLeases(ctx, now, 10)
	require.NoError(t, err)
	require.Empty(t, stale)
}

// TestTurnStateLeaseExpiryWholeSecond pins lease expiry across RFC3339Nano
// precision differences: a lease stored at an exact second must still expire
// when checked with a fractional-second clock.
func TestTurnStateLeaseExpiryWholeSecond(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "status-lease-whole-second.db")
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-lease-whole", TurnID: "turn-lease-whole", EpisodeID: "ep-lease-whole",
		RootScopeID: "sess-lease-whole", ObligationIDs: []string{"batch-lease-whole"}, ParkedAt: base,
	}))
	record, found, err := store.GetTurn(ctx, "sess-lease-whole", "turn-lease-whole")
	require.NoError(t, err)
	require.True(t, found)
	until := base.Add(30 * time.Second)
	_, won, err := store.TryLeaseTurn(ctx, "sess-lease-whole", "turn-lease-whole", "owner-whole",
		record.Version, base, until)
	require.NoError(t, err)
	require.True(t, won)

	// 500ms after a whole-second expiry: lexicographic TEXT comparison would
	// order "…:30Z" after "…:30.500000000Z", so this asserts the datetime() path.
	stale, err := store.ListExpiredLeases(ctx, until.Add(500*time.Millisecond), 10)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	require.Equal(t, "turn-lease-whole", stale[0].TurnID)
}

// TestTurnStateAppendObligationRequiresVersion pins I4: an append without the
// current version must not reach the mutation path.
func TestTurnStateAppendObligationRequiresVersion(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "append-version.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-append", TurnID: "turn-append", EpisodeID: "ep-append",
		RootScopeID: "sess-append", ObligationIDs: []string{"batch-append"}, ParkedAt: now,
	}))
	record, found, err := store.GetTurn(ctx, "sess-append", "turn-append")
	require.NoError(t, err)
	require.True(t, found)

	changed, err := store.AppendObligation(ctx, "sess-append", "turn-append", "batch-new", "", 0)
	require.NoError(t, err)
	require.False(t, changed, "expectedVersion<=0 must not append")
	changed, err = store.AppendObligation(ctx, "sess-append", "turn-append", "batch-new", "", record.Version+1)
	require.NoError(t, err)
	require.False(t, changed, "a stale version must not append")
	changed, err = store.AppendObligation(ctx, "sess-append", "turn-append", "batch-new", "", record.Version)
	require.NoError(t, err)
	require.True(t, changed)
}
