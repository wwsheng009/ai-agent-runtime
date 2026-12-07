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
	store := openParkedTurnStateStore(t, "suspension-state-fields.db")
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
	require.Equal(t, ParkedTurnStateParked, loaded.State)
	require.Zero(t, loaded.Attempt)
	require.Empty(t, loaded.ClaimedBy)

	armed, err := store.MarkParkedTurnWakeReady(ctx, "sess-fields", "turn-fields")
	require.NoError(t, err)
	require.True(t, armed)

	claimedAt := now.Add(time.Second)
	won, err := store.ClaimParkedTurnResume(ctx, "sess-fields", "turn-fields", "claim-a", claimedAt)
	require.NoError(t, err)
	require.True(t, won)

	loaded, found, err = store.GetTurnSuspension(ctx, "sess-fields", "turn-fields")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ParkedTurnStateClaimed, loaded.State)
	require.Equal(t, "claim-a", loaded.ClaimedBy)
	require.False(t, loaded.ClaimedAt.IsZero(), "claimed_at must round-trip")

	submitted, err := store.MarkParkedTurnSubmitted(ctx, "sess-fields", "turn-fields", "claim-a")
	require.NoError(t, err)
	require.True(t, submitted)

	records, err := store.ListTurnSuspensions(ctx, "sess-fields")
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, ParkedTurnStateSubmitted, records[0].State)
	require.False(t, records[0].SubmittedAt.IsZero(), "submitted_at must round-trip")
}
