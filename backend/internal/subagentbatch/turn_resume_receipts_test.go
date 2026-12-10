package subagentbatch

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func resumeReceiptFixture(t *testing.T, name string, attempt int) (*sqliteBatchStore, string, *TurnSuspension) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".sqlite")
	base, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	store := base.(*sqliteBatchStore)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.ParkTurnSuspension(context.Background(), &TurnSuspension{
		SessionID: "s", TurnID: "t", EpisodeID: "e", ObligationIDs: []string{"batch"},
		ParkedAt: time.Now().UTC().Add(-time.Hour), Attempt: attempt,
	}))
	record, found, err := store.GetTurnSuspension(context.Background(), "s", "t")
	require.NoError(t, err)
	require.True(t, found)
	return store, path, record
}

func TestResumeDeliveryReceiptConcurrentAndRestartIdempotency(t *testing.T) {
	ctx := context.Background()
	store, path, row := resumeReceiptFixture(t, "delivery", 0)
	now := time.Now().UTC()
	leased, won, err := store.TryLeaseTurn(ctx, "s", "t", "owner", row.Version, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, won)
	var wg sync.WaitGroup
	var charged atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			written, err := store.RecordTurnResumeDelivery(ctx, leased, 3, now)
			require.NoError(t, err)
			if written {
				charged.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, charged.Load())
	require.NoError(t, store.Close())
	base, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	defer base.Close()
	reopened := base.(*sqliteBatchStore)
	written, err := reopened.RecordTurnResumeDelivery(ctx, leased, 3, now)
	require.NoError(t, err)
	require.False(t, written)
	row, _, err = reopened.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	require.Equal(t, 1, row.Attempt)

	// A replacement park can reuse epoch zero, never the prior delivery identity.
	require.NoError(t, reopened.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "s", TurnID: "t", EpisodeID: "next", ObligationIDs: []string{"next-batch"}, ParkedAt: now,
	}))
	written, err = reopened.RecordTurnResumeDelivery(ctx, leased, 3, now)
	require.NoError(t, err)
	require.False(t, written)
	row, _, err = reopened.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	require.Zero(t, row.Attempt)
}

func TestLegacyRepairReceiptSurvivesReexhaustionAndRestart(t *testing.T) {
	ctx := context.Background()
	store, path, row := resumeReceiptFixture(t, "repair", 3)
	stale := *row
	stale.Version++
	written, err := store.RepairLegacyTurnAttempt(ctx, &stale, 3, time.Now().UTC())
	require.NoError(t, err)
	require.False(t, written, "snapshot miss must not consume the one-shot repair")
	written, err = store.RepairLegacyTurnAttempt(ctx, row, 3, time.Now().UTC())
	require.NoError(t, err)
	require.True(t, written)
	row, _, err = store.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	require.Zero(t, row.Attempt)
	require.False(t, row.ResultsConsumed)

	// Reproduce repeated legacy exhaustion without any modern delivery receipt.
	row.Attempt = 3
	row.Epoch++
	require.NoError(t, store.ParkTurnSuspension(ctx, row))
	require.NoError(t, store.Close())
	base, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	defer base.Close()
	reopened := base.(*sqliteBatchStore)
	row, _, err = reopened.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	written, err = reopened.RepairLegacyTurnAttempt(ctx, row, 3, time.Now().UTC())
	require.NoError(t, err)
	require.False(t, written, "a restart cannot refill the same episode's budget again")
}

func TestLegacyRepairCannotRefillModernDeliveryBudget(t *testing.T) {
	ctx := context.Background()
	store, _, row := resumeReceiptFixture(t, "modern", 0)
	for i := 0; i < MaxUnconsumedSettlementRetries; i++ {
		now := time.Now().UTC()
		leased, won, err := store.TryLeaseTurn(ctx, "s", "t", "owner", row.Version, now, now.Add(time.Minute))
		require.NoError(t, err)
		require.True(t, won)
		charged, err := store.RecordTurnResumeDelivery(ctx, leased, 3, now)
		require.NoError(t, err)
		require.True(t, charged)
		_, err = store.CompleteTurn(ctx, "s", "t", int64(leased.Epoch), false, now)
		require.NoError(t, err)
		row, _, err = store.GetTurnSuspension(ctx, "s", "t")
		require.NoError(t, err)
	}
	written, err := store.RepairLegacyTurnAttempt(ctx, row, 3, time.Now().UTC())
	require.NoError(t, err)
	require.False(t, written, "a modern looping delivery is not a poisoned legacy row")
	// Explicit operator repair is intentionally still available.
	written, err = store.ResetTurnAttempt(ctx, "s", "t", int64(row.Epoch), 3, time.Now().UTC())
	require.NoError(t, err)
	require.True(t, written)
}

func TestLegacyRepairOneShotIdentityScopes(t *testing.T) {
	for _, spec := range []struct {
		name          string
		episode       string
		nextEpisode   string
		moveParkedAt  bool
		wantNewRepair bool
	}{
		{name: "same episode new park", episode: "e", nextEpisode: "e", moveParkedAt: true},
		{name: "same episode recreated row", episode: "e", nextEpisode: "e"},
		{name: "same anonymous legacy row"},
		{name: "different anonymous legacy row", moveParkedAt: true, wantNewRepair: true},
		{name: "new episode", episode: "e", nextEpisode: "next", wantNewRepair: true},
	} {
		t.Run(spec.name, func(t *testing.T) {
			ctx := context.Background()
			store, _, row := resumeReceiptFixture(t, "repair-scope", MaxUnconsumedSettlementRetries)
			row.EpisodeID = spec.episode
			require.NoError(t, store.ParkTurnSuspension(ctx, row))
			row, _, err := store.GetTurnSuspension(ctx, "s", "t")
			require.NoError(t, err)
			repaired, err := store.RepairLegacyTurnAttempt(ctx, row, 0, Now())
			require.NoError(t, err)
			require.True(t, repaired)

			// Clearing/recreating the aggregate must not delete its repair history.
			require.NoError(t, store.ClearTurnSuspension(ctx, "s", "t"))
			row.Version = 0
			row.Epoch++
			row.Attempt = MaxUnconsumedSettlementRetries
			row.EpisodeID = spec.nextEpisode
			if spec.moveParkedAt {
				row.ParkedAt = row.ParkedAt.Add(time.Minute)
			}
			require.NoError(t, store.ParkTurnSuspension(ctx, row))
			row, _, err = store.GetTurnSuspension(ctx, "s", "t")
			require.NoError(t, err)
			repaired, err = store.RepairLegacyTurnAttempt(ctx, row, 0, Now())
			require.NoError(t, err)
			require.Equal(t, spec.wantNewRepair, repaired)
		})
	}
}

func TestLegacyRepairRejectsModernEpisodeAfterNewPark(t *testing.T) {
	ctx := context.Background()
	store, _, row := resumeReceiptFixture(t, "modern-repark", 0)
	now := Now()
	leased, won, err := store.TryLeaseTurn(ctx, "s", "t", "owner", row.Version, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, won)
	charged, err := store.RecordTurnResumeDelivery(ctx, leased, 0, now)
	require.NoError(t, err)
	require.True(t, charged)

	require.NoError(t, store.ClearTurnSuspension(ctx, "s", "t"))
	row.ParkedAt = row.ParkedAt.Add(time.Minute)
	row.Attempt = MaxUnconsumedSettlementRetries
	require.NoError(t, store.ParkTurnSuspension(ctx, row))
	row, _, err = store.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	repaired, err := store.RepairLegacyTurnAttempt(ctx, row, 0, Now())
	require.NoError(t, err)
	require.False(t, repaired, "modern delivery evidence belongs to the episode, not just one park timestamp")
}

func TestResumeReceiptTransactionsRollbackTogether(t *testing.T) {
	for _, mode := range []string{"delivery", "repair"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			attempt := 0
			if mode == "repair" {
				attempt = 3
			}
			store, _, row := resumeReceiptFixture(t, mode+"-rollback", attempt)
			if mode == "delivery" {
				var err error
				row, _, err = store.TryLeaseTurn(ctx, "s", "t", "owner", row.Version, time.Now().UTC(), time.Now().UTC().Add(time.Minute))
				require.NoError(t, err)
			}
			db, err := store.dbc(ctx)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `CREATE TRIGGER fail_attempt BEFORE UPDATE OF attempt ON turn_suspensions BEGIN SELECT RAISE(ABORT, 'attempt write failed'); END`)
			require.NoError(t, err)
			apply := func() (bool, error) {
				if mode == "repair" {
					return store.RepairLegacyTurnAttempt(ctx, row, 3, time.Now().UTC())
				}
				return store.RecordTurnResumeDelivery(ctx, row, 3, time.Now().UTC())
			}
			written, err := apply()
			require.ErrorContains(t, err, "attempt write failed")
			require.False(t, written)
			_, err = db.ExecContext(ctx, `DROP TRIGGER fail_attempt`)
			require.NoError(t, err)
			written, err = apply()
			require.NoError(t, err)
			require.True(t, written, "failed counter writes must roll back their dedup receipt too")
		})
	}
}

func TestLegacyRepairRequiresExactVersionAndEpoch(t *testing.T) {
	for _, spec := range []struct {
		name   string
		change func(*TurnSuspension)
	}{
		{"stale version", func(row *TurnSuspension) { row.Version-- }},
		{"future version", func(row *TurnSuspension) { row.Version++ }},
		{"stale epoch at current version", func(row *TurnSuspension) { row.Epoch-- }},
		{"future epoch at current version", func(row *TurnSuspension) { row.Epoch++ }},
		{"other episode", func(row *TurnSuspension) { row.EpisodeID = "newer" }},
		{"other park", func(row *TurnSuspension) { row.ParkedAt = row.ParkedAt.Add(time.Second) }},
	} {
		t.Run(spec.name, func(t *testing.T) {
			ctx := context.Background()
			store, _, row := resumeReceiptFixture(t, "repair-fence", MaxUnconsumedSettlementRetries)
			row.Epoch = 2
			require.NoError(t, store.ParkTurnSuspension(ctx, row))
			current, found, err := store.GetTurnSuspension(ctx, "s", "t")
			require.NoError(t, err)
			require.True(t, found)
			stale := current.Clone()
			spec.change(stale)
			repaired, err := store.RepairLegacyTurnAttempt(ctx, stale, 0, Now())
			require.NoError(t, err)
			require.False(t, repaired)
			after, _, err := store.GetTurnSuspension(ctx, "s", "t")
			require.NoError(t, err)
			require.Equal(t, current, after, "a CAS miss must not change any turn state")
			repaired, err = store.RepairLegacyTurnAttempt(ctx, current, 0, Now())
			require.NoError(t, err)
			require.True(t, repaired, "a stale observation must not consume the repair receipt")
			after, _, err = store.GetTurnSuspension(ctx, "s", "t")
			require.NoError(t, err)
			require.Equal(t, current.Version+1, after.Version)
			require.Equal(t, current.Epoch, after.Epoch)
			require.Zero(t, after.Attempt)
		})
	}
}

func TestLegacyRepairPreservesLeaseCAS(t *testing.T) {
	ctx := context.Background()
	store, _, row := resumeReceiptFixture(t, "repair-lease", MaxUnconsumedSettlementRetries)
	now := Now()
	leased, won, err := store.TryLeaseTurn(ctx, "s", "t", "live-owner", row.Version, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, won)
	for _, expected := range []*TurnSuspension{row, leased} {
		repaired, err := store.RepairLegacyTurnAttempt(ctx, expected, 0, now)
		require.NoError(t, err)
		require.False(t, repaired, "repair cannot take a delivering row from its owner")
	}
	current, _, err := store.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	require.Equal(t, leased, current)
	released, err := store.ReleaseTurnLease(ctx, "s", "t", "wrong-owner", now)
	require.NoError(t, err)
	require.False(t, released)
	released, err = store.ReleaseTurnLease(ctx, "s", "t", "live-owner", now)
	require.NoError(t, err)
	require.True(t, released)
	current, _, err = store.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	repaired, err := store.RepairLegacyTurnAttempt(ctx, current, 0, now)
	require.NoError(t, err)
	require.True(t, repaired)
	_, won, err = store.TryLeaseTurn(ctx, "s", "t", "stale-owner", current.Version, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.False(t, won, "repair advances version; an old lease snapshot must still lose")
	fresh, _, err := store.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	_, won, err = store.TryLeaseTurn(ctx, "s", "t", "new-owner", fresh.Version, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, won)
	running, err := store.MarkTurnRunning(ctx, "s", "t", "live-owner", now)
	require.NoError(t, err)
	require.False(t, running, "the previous owner cannot complete the new lease")
}

func TestLegacyRepairConcurrentStoreHandlesHaveOneWinner(t *testing.T) {
	ctx := context.Background()
	store, path, row := resumeReceiptFixture(t, "repair-concurrent", MaxUnconsumedSettlementRetries)
	otherBase, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	defer otherBase.Close()
	other := otherBase.(*sqliteBatchStore)
	_, found, err := other.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	require.True(t, found)

	start := make(chan struct{})
	var wg sync.WaitGroup
	var winners atomic.Int32
	for i := 0; i < 12; i++ {
		writer := store
		if i%2 == 1 {
			writer = other
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			repaired, err := writer.RepairLegacyTurnAttempt(ctx, row, 0, Now())
			if err != nil {
				t.Errorf("RepairLegacyTurnAttempt: %v", err)
			} else if repaired {
				winners.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	require.EqualValues(t, 1, winners.Load())
	current, _, err := store.GetTurnSuspension(ctx, "s", "t")
	require.NoError(t, err)
	require.Zero(t, current.Attempt)
	require.Equal(t, row.Version+1, current.Version)
	db, err := store.dbc(ctx)
	require.NoError(t, err)
	var receipts int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM turn_resume_legacy_repair_receipts`).Scan(&receipts))
	require.Equal(t, 1, receipts)
}

func TestTurnRunEndPreservesDeliveryBudgetForFileAndMemory(t *testing.T) {
	for _, memory := range []bool{false, true} {
		name := "file"
		if memory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cfg := &StoreConfig{}
			if !memory {
				cfg.Path = filepath.Join(t.TempDir(), "run-end.sqlite")
			}
			base, err := NewSQLiteBatchStore(cfg)
			require.NoError(t, err)
			defer base.Close()
			store := base.(*sqliteBatchStore)
			require.Equal(t, !memory, store.IsDurable())
			require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
				SessionID: "s", TurnID: "t", EpisodeID: "e", ParkedAt: Now(),
				ObligationIDs: []string{"batch-unread"},
			}))
			row, _, err := store.GetTurnSuspension(ctx, "s", "t")
			require.NoError(t, err)
			for i := 0; i < MaxUnconsumedSettlementRetries+2; i++ {
				completion, err := store.CompleteTurn(ctx, "s", "t", int64(row.Epoch), false, Now())
				require.NoError(t, err)
				require.Equal(t, TurnStatusParked, completion.Status)
				require.Equal(t, row.Epoch+1, completion.Epoch)
				require.False(t, completion.RetryBumped)
				require.Zero(t, completion.Attempt, "a user run end is not a delivered resume")
				row, _, err = store.GetTurnSuspension(ctx, "s", "t")
				require.NoError(t, err)
			}
			now := Now()
			leased, won, err := store.TryLeaseTurn(ctx, "s", "t", "owner", row.Version, now, now.Add(time.Minute))
			require.NoError(t, err)
			require.True(t, won)
			charged, err := store.RecordTurnResumeDelivery(ctx, leased, 0, now)
			require.NoError(t, err)
			require.True(t, charged)
			completion, err := store.CompleteTurn(ctx, "s", "t", int64(row.Epoch), false, Now())
			require.NoError(t, err)
			require.Equal(t, 1, completion.Attempt, "run end preserves, never doubles, the delivery charge")
		})
	}
}
