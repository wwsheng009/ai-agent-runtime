package subagentbatch

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestTurnSuspensionCarriesStateMachineFields pins that the aggregate record
// read path exposes the same state the state-machine methods wrote; callers no
// longer need a second projection lookup to know parked/claimed/submitted.
func TestTurnSuspensionCarriesStateMachineFields(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "suspension-state-fields.db")
	now := time.Now().UTC()

	record := &TurnSuspension{
		SessionID:     "sess-fields",
		TurnID:        "turn-fields",
		EpisodeID:     "ep-fields",
		RootScopeID:   "root-fields",
		ObligationIDs: []string{"batch-fields"},
		ParkedAt:      now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))

	loaded, found, err := store.GetTurnSuspension(ctx, "sess-fields", "turn-fields")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusParked, loaded.Status)
	require.Zero(t, loaded.Attempt)
	require.Empty(t, loaded.LeaseOwner)

	armed, err := store.MarkTurnWakeReady(ctx, "sess-fields", "turn-fields")
	require.NoError(t, err)
	require.True(t, armed)

	claimedAt := now.Add(time.Second)
	won, err := store.ClaimTurnResume(ctx, "sess-fields", "turn-fields", "claim-a", claimedAt)
	require.NoError(t, err)
	require.True(t, won)

	loaded, found, err = store.GetTurnSuspension(ctx, "sess-fields", "turn-fields")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, TurnStatusDelivering, loaded.Status)
	require.Equal(t, "claim-a", loaded.LeaseOwner)
	require.False(t, loaded.LeaseUntil.IsZero(), "claimed_at must round-trip")

	submitted, err := store.MarkTurnSubmitted(ctx, "sess-fields", "turn-fields", "claim-a")
	require.NoError(t, err)
	require.True(t, submitted)

	records, err := store.ListTurnSuspensions(ctx, "sess-fields")
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, TurnStatusRunning, records[0].Status)
	require.False(t, records[0].ResumedAt.IsZero(), "submitted_at must round-trip")
}
