package supervision

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestProjectionSettlementWakeRetryEpochYieldsFreshIdentity(t *testing.T) {
	ctx := context.Background()
	batches, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batches.Close() })
	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)

	teams := stubTeamObligationResolver{"team-retry": true}
	const (
		sessionID = "parent-retry"
		turnID    = "turn-retry"
		episodeID = "ep-retry"
	)
	parkedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	record := &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     episodeID,
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-retry")},
		ParkedAt:      parkedAt,
	}
	host := SettledSweepHost{Batches: batches, Resolvers: subagentbatch.ObligationResolvers{Teams: teams}}

	arm := func() []WakePending {
		require.NoError(t, batches.ParkTurnSuspension(ctx, record))
		scheduled, reconcileErr := ReconcileParkedSession(ctx, host, sessionID, sessionID)
		require.NoError(t, reconcileErr)
		require.True(t, scheduled)
		wakes, buildErr := BuildProjectionSettlementWakes(ctx, batches, sessionID)
		require.NoError(t, buildErr)
		return wakes
	}

	first := arm()
	require.Len(t, first, 1)
	firstKey := first[0].NotifyKey
	require.NotEmpty(t, firstKey)

	won, err := projection.ClaimParkedTurnResume(ctx, sessionID, turnID, "claim-retry", parkedAt)
	require.NoError(t, err)
	require.True(t, won)
	applied, err := projection.MarkParkedTurnSubmitted(ctx, sessionID, turnID, "claim-retry")
	require.NoError(t, err)
	require.True(t, applied)

	// The bounded unconsumed-result retry advances the settlement epoch while
	// keeping the same turn/episode/parked-at pair.
	record.SettlementEpoch = 1
	second := arm()
	require.Len(t, second, 1)
	require.NotEqual(t, firstKey, second[0].NotifyKey,
		"a retry epoch must derive a fresh settlement identity")
}

// TestProjectionSettlementScannerKeepsLegacyAndValidRecords covers the legacy
// empty-episode record: both rows must arm independently, so one cannot starve
// the other.
func TestProjectionSettlementScannerKeepsLegacyAndValidRecords(t *testing.T) {
	ctx := context.Background()
	batches, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batches.Close() })
	teams := stubTeamObligationResolver{"team-legacy": true, "team-valid": true}
	const sessionID = "parent-legacy"
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-legacy",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-legacy")},
		ParkedAt:      now,
	}))
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-valid",
		EpisodeID:     "ep-valid",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-valid")},
		ParkedAt:      now.Add(-time.Minute),
	}))

	scheduled, err := ReconcileParkedSession(ctx, SettledSweepHost{
		Batches:   batches,
		Resolvers: subagentbatch.ObligationResolvers{Teams: teams},
	}, sessionID, sessionID)
	require.NoError(t, err)
	require.True(t, scheduled)

	wakes, err := BuildProjectionSettlementWakes(ctx, batches, sessionID)
	require.NoError(t, err)
	require.Len(t, wakes, 2, "legacy notification and valid resumable wake must both remain")
	seenValid := false
	for _, wake := range wakes {
		if wake.ParentEpisodeID == "ep-valid" && wake.ParentTurnID == "turn-valid" {
			seenValid = true
		}
	}
	require.True(t, seenValid, "a valid parked record must not be starved by a legacy row")
}
