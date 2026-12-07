package supervision

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestProjectionSettlementWakePerParkEpisode pins the 2026-10-13 field
// regression at the projection layer: a managed turn that parks twice (its
// resumed episode spawned new obligations and parked again under the same turn
// id) must produce a fresh delivery identity after the second settlement even
// though the first settlement was already delivered.
func TestProjectionSettlementWakePerParkEpisode(t *testing.T) {
	ctx := context.Background()
	batches, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batches.Close() })
	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)

	teams := stubTeamObligationResolver{"team-1": true}
	host := SettledSweepHost{
		Batches:   batches,
		Resolvers: subagentbatch.ObligationResolvers{Teams: teams},
	}
	arm := func(parkedAt time.Time) []WakePending {
		require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			TurnID:        "turn-repark",
			SessionID:     "parent-1",
			RootScopeID:   "parent-1",
			ObligationIDs: []string{subagentbatch.TeamObligationID("team-1")},
			ParkedAt:      parkedAt,
		}))
		scheduled, reconcileErr := ReconcileParkedSession(ctx, host, "parent-1", "parent-1")
		require.NoError(t, reconcileErr)
		require.True(t, scheduled)
		wakes, buildErr := BuildProjectionSettlementWakes(ctx, batches, "parent-1")
		require.NoError(t, buildErr)
		return wakes
	}

	episodeA := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	wakes := arm(episodeA)
	require.Len(t, wakes, 1, "the first settlement must arm one projection wake")
	firstKey := wakes[0].NotifyKey
	require.NotEmpty(t, firstKey)

	// Simulate the first settlement being delivered and the parent resuming.
	won, err := projection.ClaimParkedTurnResume(ctx, "parent-1", "turn-repark", "claim-a", episodeA)
	require.NoError(t, err)
	require.True(t, won)
	applied, err := projection.MarkParkedTurnSubmitted(ctx, "parent-1", "turn-repark", "claim-a")
	require.NoError(t, err)
	require.True(t, applied)
	wakes, err = BuildProjectionSettlementWakes(ctx, batches, "parent-1")
	require.NoError(t, err)
	require.Empty(t, wakes, "a submitted settlement is not re-queued")

	// Episode B: the resumed episode spawned new obligations and parked the
	// same turn again. The second settlement must derive a fresh identity.
	episodeB := episodeA.Add(10 * time.Minute)
	wakes = arm(episodeB)
	require.Len(t, wakes, 1, "the second park episode must arm its own settlement")
	secondKey := wakes[0].NotifyKey
	require.NotEqual(t, firstKey, secondKey,
		"a later park episode must not reuse the delivered identity of an earlier one")

	// Same-episode replays stay idempotent.
	scheduled, err := ReconcileParkedSession(ctx, host, "parent-1", "parent-1")
	require.NoError(t, err)
	require.True(t, scheduled)
	wakes, err = BuildProjectionSettlementWakes(ctx, batches, "parent-1")
	require.NoError(t, err)
	require.Len(t, wakes, 1, "same-episode replays stay idempotent")
	require.Equal(t, secondKey, wakes[0].NotifyKey)
}
