package supervision

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestSettlementWakeRetryEpochBypassesDeliveredLedger(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, "settlement-retry-epoch")
	scheduler := NewWakeScheduler(store, WakeSchedulerConfig{})
	batches, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batches.Close() })

	teams := stubTeamObligationResolver{"team-retry": true}
	parkedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	const (
		sessionID = "parent-retry"
		turnID    = "turn-retry"
		episodeID = "ep-retry"
	)
	record := &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     episodeID,
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-retry")},
		ParkedAt:      parkedAt,
	}
	require.NoError(t, batches.ParkTurnSuspension(ctx, record))

	scheduled, err := ScheduleSettledTurnWakeWithTeams(ctx, batches, nil, teams, scheduler, sessionID, sessionID)
	require.NoError(t, err)
	require.True(t, scheduled)
	first := pendingSettlementWakes(t, store, sessionID)
	require.Len(t, first, 1)
	firstKey := first[0].NotifyKey
	require.NotEmpty(t, firstKey)
	require.NoError(t, store.MarkWakeDelivered(ctx, WakeDelivered{
		NotifyKey:             firstKey,
		RootScopeID:           sessionID,
		TargetParentSessionID: sessionID,
		WakeID:                first[0].WakeID,
		TurnID:                turnID,
		EventKind:             WakeEventLifecycle,
	}))
	require.NoError(t, store.ResolveWakePending(ctx, first[0].WakeID))
	require.Empty(t, pendingSettlementWakes(t, store, sessionID))

	// The bounded unconsumed-result retry advances the settlement epoch while
	// keeping the same turn/episode/parked-at pair.
	record.SettlementEpoch = 1
	require.NoError(t, batches.ParkTurnSuspension(ctx, record))
	scheduled, err = ScheduleSettledTurnWakeWithTeams(ctx, batches, nil, teams, scheduler, sessionID, sessionID)
	require.NoError(t, err)
	require.True(t, scheduled)
	second := pendingSettlementWakes(t, store, sessionID)
	require.Len(t, second, 1)
	require.NotEqual(t, firstKey, second[0].NotifyKey,
		"a retry epoch must not be suppressed by the first settlement's delivered key")
}

// TestSettlementWakeScannerDoesNotStarveValidRecord covers the legacy-row
// ordering hazard: an empty-episode record (notification-only in admission)
// must not consume the single scan result before a valid parked record.
func TestSettlementWakeScannerDoesNotStarveValidRecord(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, "settlement-legacy-starve")
	scheduler := NewWakeScheduler(store, WakeSchedulerConfig{})
	batches, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batches.Close() })
	teams := stubTeamObligationResolver{"team-legacy": true, "team-valid": true}
	const sessionID = "parent-legacy"
	now := time.Now().UTC().Truncate(time.Millisecond)
	// Legacy row is newer, so it is visited first.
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

	scheduled, err := ScheduleSettledTurnWakeWithTeams(ctx, batches, nil, teams, scheduler, sessionID, sessionID)
	require.NoError(t, err)
	require.True(t, scheduled)
	wakes := pendingSettlementWakes(t, store, sessionID)
	require.Len(t, wakes, 2, "legacy notification and valid resumable wake must both remain")
	seenValid := false
	for _, wake := range wakes {
		if wake.ParentEpisodeID == "ep-valid" && wake.ParentTurnID == "turn-valid" {
			seenValid = true
		}
	}
	require.True(t, seenValid, "a valid parked record must not be starved by a legacy row")
}

func pendingSettlementWakes(t *testing.T, store Store, sessionID string) []WakePending {
	t.Helper()
	wakes, err := store.ListWakePending(context.Background(), WakeFilter{
		RootScopeID:           sessionID,
		TargetParentSessionID: sessionID,
		UnclaimedOnly:         true,
		Limit:                 16,
	})
	require.NoError(t, err)
	out := make([]WakePending, 0, len(wakes))
	for _, wake := range wakes {
		if wake.WakeReason == WakeReasonObligationSettled {
			out = append(out, wake)
		}
	}
	return out
}
