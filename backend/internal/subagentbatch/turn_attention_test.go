package subagentbatch

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func attentionStoreFixture(t *testing.T) (turnStateTestStore, TurnAttentionStore, *TurnSuspension) {
	t.Helper()
	store := openTurnStateStore(t, "attention.db")
	record := &TurnSuspension{
		SessionID: "parent", TurnID: "turn", EpisodeID: "episode",
		ObligationIDs: []string{AgentSessionObligationID("child")},
		ParkedAt:      Now(), Epoch: 2, Attempt: MaxUnconsumedSettlementRetries,
	}
	require.NoError(t, store.ParkTurnSuspension(context.Background(), record))
	record, found, err := store.GetTurn(context.Background(), "parent", "turn")
	require.NoError(t, err)
	require.True(t, found)
	return store, store.(TurnAttentionStore), record
}

func TestTurnAttentionClaimFencesExactSnapshot(t *testing.T) {
	ctx := context.Background()
	store, attention, record := attentionStoreFixture(t)
	for _, spec := range []struct {
		name   string
		change func(*TurnSuspension)
	}{
		{"version", func(r *TurnSuspension) { r.Version-- }},
		{"epoch", func(r *TurnSuspension) { r.Epoch++ }},
		{"episode", func(r *TurnSuspension) { r.EpisodeID = "another" }},
		{"park", func(r *TurnSuspension) { r.ParkedAt = r.ParkedAt.Add(time.Second) }},
		{"generation", func(r *TurnSuspension) { r.AttentionGeneration++ }},
	} {
		t.Run(spec.name, func(t *testing.T) {
			stale := record.Clone()
			spec.change(stale)
			_, won, err := attention.ClaimTurnAttention(ctx, stale, "fault", "owner", Now(), Now().Add(time.Minute))
			require.NoError(t, err)
			require.False(t, won)
			after, _, err := store.GetTurn(ctx, "parent", "turn")
			require.NoError(t, err)
			require.Equal(t, record, after)
		})
	}
	claim, won, err := attention.ClaimTurnAttention(ctx, record, "fault", "owner", Now(), Now().Add(time.Minute))
	require.NoError(t, err)
	require.True(t, won)
	require.Equal(t, TurnStatusDelivering, claim.Status)
	accepted, err := attention.AcceptTurnAttention(ctx, claim, "fault", Now())
	require.NoError(t, err)
	require.True(t, accepted)
	after, _, err := store.GetTurn(ctx, "parent", "turn")
	require.NoError(t, err)
	require.Equal(t, TurnStatusNeedsAttention, after.Status)
	require.Equal(t, record.Attempt, after.Attempt)
	require.False(t, after.ResultsConsumed)
	require.True(t, after.CompletedAt.IsZero())
	require.Empty(t, after.LeaseOwner)
}

func TestTurnAttentionLateAcceptanceSurvivesReparkWithoutOverwritingNewWork(t *testing.T) {
	for _, newWork := range []bool{false, true} {
		t.Run(map[bool]string{false: "repark", true: "new-generation"}[newWork], func(t *testing.T) {
			ctx := context.Background()
			store, attention, record := attentionStoreFixture(t)
			claim, won, err := attention.ClaimTurnAttention(ctx, record, "fault", "owner", Now(), Now().Add(time.Minute))
			require.NoError(t, err)
			require.True(t, won)
			repark := claim.Clone()
			if newWork {
				require.True(t, repark.MarkObligationReengaged(AgentSessionObligationID("child")))
			} else {
				repark.Epoch++
			}
			require.NoError(t, store.ParkTurnSuspension(ctx, repark))
			current, _, err := store.GetTurn(ctx, "parent", "turn")
			require.NoError(t, err)
			for i := 0; i < 2; i++ {
				accepted, err := attention.AcceptTurnAttention(ctx, claim, "fault", Now())
				require.NoError(t, err)
				require.True(t, accepted, "prompt acceptance is idempotent even after repark")
			}
			after, _, err := store.GetTurn(ctx, "parent", "turn")
			require.NoError(t, err)
			require.Equal(t, current, after, "late acceptance must not mutate a newer segment")
			seen, err := attention.HasTurnAttention(ctx, current, "fault")
			require.NoError(t, err)
			require.Equal(t, !newWork, seen)
			_, won, err = attention.ClaimTurnAttention(ctx, current, "fault", "next-owner", Now(), Now().Add(time.Minute))
			require.NoError(t, err)
			require.Equal(t, newWork, won, "the claim must enforce dedup itself, not rely on a prior read")
		})
	}
}

func TestTurnAttentionReceiptAndExpiredClaimSurviveRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restart.db")
	open := func() BatchStore {
		raw, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
		require.NoError(t, err)
		return raw
	}
	store := open()
	now := Now()
	record := &TurnSuspension{SessionID: "parent", TurnID: "turn", EpisodeID: "episode",
		ObligationIDs: []string{AgentSessionObligationID("child")}, ParkedAt: now}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	record, _, err := store.GetTurnSuspension(ctx, "parent", "turn")
	require.NoError(t, err)
	_, won, err := store.(TurnAttentionStore).ClaimTurnAttention(ctx, record, "fault", "crashed", now.Add(-time.Minute), now.Add(-time.Second))
	require.NoError(t, err)
	require.True(t, won)
	require.NoError(t, store.Close())

	store = open()
	state := store.(TurnStateStore)
	expired, err := state.ListExpiredLeases(ctx, now, 10)
	require.NoError(t, err)
	require.Len(t, expired, 1)
	released, err := state.ReleaseTurnLease(ctx, "parent", "turn", expired[0].LeaseOwner, now)
	require.NoError(t, err)
	require.True(t, released)
	record, _, err = store.GetTurnSuspension(ctx, "parent", "turn")
	require.NoError(t, err)
	claim, won, err := store.(TurnAttentionStore).ClaimTurnAttention(ctx, record, "fault", "recovered", now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, won)
	accepted, err := store.(TurnAttentionStore).AcceptTurnAttention(ctx, claim, "fault", now)
	require.NoError(t, err)
	require.True(t, accepted)
	require.NoError(t, store.Close())

	store = open()
	t.Cleanup(func() { _ = store.Close() })
	record, _, err = store.GetTurnSuspension(ctx, "parent", "turn")
	require.NoError(t, err)
	require.Equal(t, TurnStatusNeedsAttention, record.Status)
	seen, err := store.(TurnAttentionStore).HasTurnAttention(ctx, record, "fault")
	require.NoError(t, err)
	require.True(t, seen)
	rows, err := store.(TurnStateStore).ListParkedTurns(ctx, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1, "attention remains in the recovery work set")
	_, won, err = store.(TurnAttentionStore).ClaimTurnAttention(ctx, record, "fault", "duplicate", now, now.Add(time.Minute))
	require.NoError(t, err)
	require.False(t, won)
}

func TestTurnSuspensionCloneOwnsPartialReportWatermark(t *testing.T) {
	record := &TurnSuspension{ObligationIDs: []string{"child"}, ReportedObligationIDs: []string{"child"}}
	clone := record.Clone()
	clone.ObligationIDs[0] = "another"
	clone.ReportedObligationIDs[0] = "another"
	require.Equal(t, []string{"child"}, record.ObligationIDs)
	require.Equal(t, []string{"child"}, record.ReportedObligationIDs)
}
