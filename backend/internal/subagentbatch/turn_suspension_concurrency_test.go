package subagentbatch

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newTurnSuspensionConcurrencyStore(t *testing.T, name string) BatchStore {
	t.Helper()
	store, err := NewSQLiteBatchStore(&StoreConfig{
		Path: filepath.Join(t.TempDir(), name+".db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func parkConcurrencyRecord(t *testing.T, store BatchStore, turnID string, obligations []string) *TurnSuspension {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(context.Background(), &TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     "ep-" + turnID,
		SessionID:     "sess-" + turnID,
		RootScopeID:   "sess-" + turnID,
		ObligationIDs: obligations,
		ResumeQueue:   append([]string(nil), obligations...),
		ParkedAt:      now,
	}))
	record, ok, err := store.GetTurnSuspension(context.Background(), "sess-"+turnID, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, record)
	return record
}

func TestAppendTurnSuspensionObligationConcurrentDistinctIDs(t *testing.T) {
	const workers = 12
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := newTurnSuspensionConcurrencyStore(t, "append-distinct")
	initial := parkConcurrencyRecord(t, store, "turn-append-distinct", []string{"batch-base"})

	type appendResult struct {
		record  *TurnSuspension
		changed bool
		err     error
	}
	results := make([]appendResult, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			record, _, changed, err := AppendTurnSuspensionObligation(
				ctx,
				store,
				"sess-turn-append-distinct",
				"turn-append-distinct",
				"ep-turn-append-distinct",
				"sess-turn-append-distinct",
				fmt.Sprintf("batch-%02d", index),
				false,
			)
			results[index] = appendResult{record: record, changed: changed, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	epochs := make([]int, 0, workers)
	versions := make([]int64, 0, workers)
	for _, result := range results {
		require.NoError(t, result.err)
		require.True(t, result.changed)
		require.NotNil(t, result.record)
		epochs = append(epochs, result.record.SettlementEpoch)
		versions = append(versions, result.record.Version)
	}
	sort.Ints(epochs)
	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })
	expectedEpochs := make([]int, workers)
	expectedVersions := make([]int64, workers)
	for i := 0; i < workers; i++ {
		expectedEpochs[i] = i + 1
		expectedVersions[i] = initial.Version + int64(i+1)
	}
	require.Equal(t, expectedEpochs, epochs, "every append must own a unique settlement epoch")
	require.Equal(t, expectedVersions, versions, "every append must own a unique monotonically increasing version")

	final, ok, err := store.GetTurnSuspension(ctx, "sess-turn-append-distinct", "turn-append-distinct")
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, final.ObligationIDs, workers+1)
	require.Equal(t, workers, final.SettlementEpoch)
	require.Equal(t, initial.Version+int64(workers), final.Version)
	require.True(t, final.ParkedAt.Equal(initial.ParkedAt), "same-episode appends keep the park epoch")
	seen := make(map[string]struct{}, len(final.ObligationIDs))
	for _, obligationID := range final.ObligationIDs {
		seen[obligationID] = struct{}{}
	}
	require.Len(t, seen, workers+1, "concurrent appends must not duplicate or drop obligations")
}

func TestAppendTurnSuspensionObligationConcurrentSameID(t *testing.T) {
	const workers = 12
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := newTurnSuspensionConcurrencyStore(t, "append-same")
	initial := parkConcurrencyRecord(t, store, "turn-append-same", []string{"batch-base"})

	var changedCount atomic.Int32
	errs := make(chan error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, changed, err := AppendTurnSuspensionObligation(
				ctx,
				store,
				"sess-turn-append-same",
				"turn-append-same",
				"ep-turn-append-same",
				"sess-turn-append-same",
				"batch-dup",
				false,
			)
			if err != nil {
				errs <- err
				return
			}
			if changed {
				changedCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int32(1), changedCount.Load(), "the same obligation must be appended exactly once")

	final, ok, err := store.GetTurnSuspension(ctx, "sess-turn-append-same", "turn-append-same")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{"batch-base", "batch-dup"}, final.ObligationIDs)
	require.Equal(t, 1, final.SettlementEpoch)
	require.Equal(t, initial.Version+1, final.Version)
}

func TestBumpUnconsumedSettlementRetryConcurrentBounded(t *testing.T) {
	const workers = 12
	const maxRetries = 3
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := newTurnSuspensionConcurrencyStore(t, "retry-bump")
	initial := parkConcurrencyRecord(t, store, "turn-retry-bump", []string{"batch-result"})
	retryStore, ok := store.(TurnSuspensionRetryStore)
	require.True(t, ok)

	// All observers in one wave hold the same version snapshot: exactly one may
	// spend that snapshot's retry. A new run-end must re-read before the next
	// wave can advance again.
	bumpWave := func(expectedVersion int64) int32 {
		var appliedCount atomic.Int32
		errs := make(chan error, workers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				applied, err := retryStore.BumpUnconsumedSettlementRetry(
					ctx,
					"sess-turn-retry-bump",
					"turn-retry-bump",
					"ep-turn-retry-bump",
					initial.ParkedAt,
					expectedVersion,
					maxRetries,
				)
				if err != nil {
					errs <- err
					return
				}
				if applied {
					appliedCount.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		return appliedCount.Load()
	}

	current := initial
	var err error
	for cycle := 1; cycle <= maxRetries; cycle++ {
		require.Equal(t, int32(1), bumpWave(current.Version),
			"one observed snapshot may spend exactly one retry")
		var ok bool
		current, ok, err = store.GetTurnSuspension(ctx, "sess-turn-retry-bump", "turn-retry-bump")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, cycle, current.ResultsRetryCount)
		require.Equal(t, cycle, current.SettlementEpoch)
		require.Equal(t, initial.Version+int64(cycle), current.Version)
	}
	require.Zero(t, bumpWave(current.Version), "the bounded retry budget must not be overspent")

	final, ok, err := store.GetTurnSuspension(ctx, "sess-turn-retry-bump", "turn-retry-bump")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, maxRetries, final.ResultsRetryCount)
	require.Equal(t, maxRetries, final.SettlementEpoch)
	require.Equal(t, initial.Version+int64(maxRetries), final.Version)
	require.False(t, final.ResultsConsumed)
}

// TestClearTurnSuspensionIfMatchRacesAppend keeps the epoch fence honest under
// real concurrency: whichever operation wins the database lock, the appended
// obligation must survive. A stale clear may delete the old segment only before
// the append is visible; it must never delete a row that already contains the
// new obligation.
func TestClearTurnSuspensionIfMatchRacesAppend(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := newTurnSuspensionConcurrencyStore(t, "clear-append-race")

	const iterations = 30
	for i := 0; i < iterations; i++ {
		turnID := fmt.Sprintf("turn-clear-race-%02d", i)
		sessionID := "sess-" + turnID
		record := parkConcurrencyRecord(t, store, turnID, []string{"batch-base"})
		stale := record.Clone()
		extraID := fmt.Sprintf("batch-extra-%02d", i)

		start := make(chan struct{})
		var clearMatched bool
		var clearErr, appendErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			clearMatched, clearErr = ClearTurnSuspensionIfMatch(ctx, store, stale)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _, _, appendErr = AppendTurnSuspensionObligation(
				ctx,
				store,
				sessionID,
				turnID,
				"ep-"+turnID,
				sessionID,
				extraID,
				false,
			)
		}()
		close(start)
		wg.Wait()
		require.NoError(t, clearErr)
		require.NoError(t, appendErr)
		_ = clearMatched

		final, ok, err := store.GetTurnSuspension(ctx, sessionID, turnID)
		require.NoError(t, err)
		require.True(t, ok, "the append race must leave a durable record")
		require.Contains(t, final.ObligationIDs, extraID,
			"a stale clear must never delete the newly appended obligation")
	}
}
