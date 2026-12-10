package supervision

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func recoverySettledRecord(t *testing.T, store subagentbatch.BatchStore, batchID, sessionID, turnID string, parkedAt time.Time) *subagentbatch.TurnSuspension {
	t.Helper()
	ctx := context.Background()
	created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         batchID,
		ParentSessionID: sessionID,
		ParentTurnID:    turnID,
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       1,
		CompletedCount:  1,
		CreatedAt:       parkedAt,
		UpdatedAt:       parkedAt,
		HeartbeatAt:     parkedAt,
		Version:         1,
	}, []subagentbatch.SubagentTaskRecord{{
		TaskID: "task-1", BatchID: batchID, Status: subagentbatch.TaskSucceeded, UpdatedAt: parkedAt, Version: 1,
	}})
	require.NoError(t, err)
	require.True(t, created)
	record := &subagentbatch.TurnSuspension{
		SessionID:     sessionID,
		TurnID:        turnID,
		RootScopeID:   sessionID,
		EpisodeID:     "ep-" + turnID,
		ObligationIDs: []string{batchID},
		ParkedAt:      parkedAt,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	loaded, found, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	return loaded
}

// TestRecoverExhaustedTurnsRepairsLegacyParkedRow pins the rescue for rows the
// old receipt gap left at the retry ceiling: their children are done but the
// turn can never be nudged again.
func TestRecoverExhaustedTurnsRepairsLegacyParkedRow(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "recover-exhausted")
	old := time.Now().UTC().Add(-6 * time.Hour)
	record := recoverySettledRecord(t, store, "batch-exhausted", "sess-exhausted", "turn-exhausted", old)

	// Reproduce pre-fix run-end charging, without modern delivery receipts.
	legacyStore := store.(interface {
		BumpUnconsumedSettlementRetry(context.Context, string, string, string, time.Time, int64, int) (bool, error)
	})
	for attempt := 1; attempt <= subagentbatch.MaxUnconsumedSettlementRetries; attempt++ {
		recorded, err := legacyStore.BumpUnconsumedSettlementRetry(
			ctx, record.SessionID, record.TurnID, record.EpisodeID, record.ParkedAt,
			record.Version, subagentbatch.MaxUnconsumedSettlementRetries,
		)
		require.NoError(t, err)
		require.True(t, recorded)
		reloaded, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
		require.NoError(t, err)
		require.True(t, found)
		record = reloaded
	}
	require.True(t, record.ResultsRetryExhausted(), "fixture must reproduce the poisoned row")

	var delivered int
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			delivered++
			require.False(t, delivery.Partial)
			require.True(t, delivery.Verdict.AllTerminal(true))
			return nil
		},
	}}
	recovered, err := service.RecoverExhaustedTurns(ctx, time.Now().UTC(), 8)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 1, delivered)

	repaired, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, repaired.Status, "the repaired row is delivered again")
	require.Equal(t, 1, repaired.Attempt, "the budget restarted at one delivery, not at the ceiling")

	// Spend the repaired budget again through accepted deliveries. The old park
	// timestamp remains eligible, but no tick may refill this episode a second time.
	for attempt := repaired.Attempt; attempt <= subagentbatch.MaxUnconsumedSettlementRetries; attempt++ {
		_, err = service.Complete(ctx, repaired.SessionID, repaired.TurnID, repaired.Epoch)
		require.NoError(t, err)
		if attempt < subagentbatch.MaxUnconsumedSettlementRetries {
			nudged, err := service.Nudge(ctx, repaired.SessionID, repaired.TurnID)
			require.NoError(t, err)
			require.True(t, nudged.Injected)
		}
		repaired, found, err = store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
		require.NoError(t, err)
		require.True(t, found)
	}
	require.True(t, repaired.ResultsRetryExhausted())
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries, delivered)
	recoveredAgain, err := service.RecoverExhaustedTurns(ctx, time.Now().UTC().Add(time.Minute), 8)
	require.NoError(t, err)
	require.Equal(t, 0, recoveredAgain)
	after, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, repaired, after, "a repeated repair must leave the exhausted snapshot untouched")
}

// TestRecoverStalledTurnsReopensOrphanedRunningResume pins the other stranding
// path: the row was marked running, the parent run never started, and no lease
// or sweep will ever visit it again.
func TestRecoverStalledTurnsReopensOrphanedRunningResume(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "recover-stalled")
	parkedAt := time.Now().UTC().Add(-30 * time.Minute)
	record := recoverySettledRecord(t, store, "batch-stalled", "sess-stalled", "turn-stalled", parkedAt)
	stateStore := store.(subagentbatch.TurnStateStore)
	owner := "dead-owner"
	_, won, err := stateStore.TryLeaseTurn(ctx, record.SessionID, record.TurnID, owner, record.Version, time.Now().UTC(), time.Now().UTC().Add(time.Minute))
	require.NoError(t, err)
	require.True(t, won)
	_, err = stateStore.MarkTurnRunning(ctx, record.SessionID, record.TurnID, owner, time.Now().UTC())
	require.NoError(t, err)

	busy := TurnResumeService{Host: TurnResumeHost{
		Batches:  store,
		Runnable: func(context.Context, string, string, string) bool { return false },
	}}
	recovered, err := busy.RecoverStalledTurns(ctx, time.Now().UTC().Add(time.Hour), 8)
	require.NoError(t, err)
	require.Equal(t, 0, recovered, "an executing parent must never be re-injected")

	var delivered int
	idle := TurnResumeService{Host: TurnResumeHost{
		Batches:  store,
		Runnable: func(context.Context, string, string, string) bool { return true },
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			delivered++
			require.True(t, delivery.Verdict.AllTerminal(true))
			return nil
		},
	}}
	recovered, err = idle.RecoverStalledTurns(ctx, time.Now().UTC().Add(time.Hour), 8)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 1, delivered, "the reopened turn is delivered once")

	repaired, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, repaired.Epoch, "the abandoned resume segment is fenced off")
	require.Equal(t, subagentbatch.TurnStatusRunning, repaired.Status)
}

func TestRecoverExhaustedTurnsReceiptSurvivesTicksAndRestart(t *testing.T) {
	for _, anonymous := range []bool{false, true} {
		name := "episode"
		if anonymous {
			name = "anonymous legacy record"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "repair-restart.sqlite")
			store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: path})
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })
			row := recoverySettledRecord(t, store, "batch-restart", "sess-restart", "turn-restart", time.Now().UTC().Add(-time.Hour))
			if anonymous {
				row.EpisodeID = ""
			}
			row.Attempt = subagentbatch.MaxUnconsumedSettlementRetries
			require.NoError(t, store.ParkTurnSuspension(ctx, row))
			// A busy parent isolates repair from modern delivery evidence: the
			// receipt alone must prevent a future refill, including after restart.
			service := TurnResumeService{Host: TurnResumeHost{
				Batches: store, Runnable: func(context.Context, string, string, string) bool { return false },
			}}
			repaired, err := service.RecoverExhaustedTurns(ctx, time.Now().UTC(), 8)
			require.NoError(t, err)
			require.Equal(t, 1, repaired)
			row, found, err := store.GetTurnSuspension(ctx, row.SessionID, row.TurnID)
			require.NoError(t, err)
			require.True(t, found)
			require.Zero(t, row.Attempt)
			row.Attempt = subagentbatch.MaxUnconsumedSettlementRetries
			row.Epoch++
			if !anonymous {
				row.ParkedAt = row.ParkedAt.Add(time.Minute)
			}
			require.NoError(t, store.ParkTurnSuspension(ctx, row))
			for tick := 0; tick < 3; tick++ {
				repaired, err = service.RecoverExhaustedTurns(ctx, time.Now().UTC().Add(time.Hour), 8)
				require.NoError(t, err)
				require.Zero(t, repaired)
			}
			require.NoError(t, store.Close())
			reopened, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: path})
			require.NoError(t, err)
			defer reopened.Close()
			service = TurnResumeService{Host: TurnResumeHost{Batches: reopened}}
			repaired, err = service.RecoverExhaustedTurns(ctx, time.Now().UTC().Add(24*time.Hour), 8)
			require.NoError(t, err)
			require.Zero(t, repaired, "a new process cutoff must not refill the same legacy episode")
			row, found, err = reopened.GetTurnSuspension(ctx, row.SessionID, row.TurnID)
			require.NoError(t, err)
			require.True(t, found)
			require.True(t, row.ResultsRetryExhausted())
			for range 2 {
				reset, err := reopened.(subagentbatch.TurnAttemptResetStore).ResetTurnAttempt(ctx, row.SessionID, row.TurnID, int64(row.Epoch), 0, time.Now().UTC())
				require.NoError(t, err)
				require.True(t, reset, "explicit operator reset is repeatable and independent of automatic repair")
				row.Attempt = subagentbatch.MaxUnconsumedSettlementRetries
				require.NoError(t, reopened.ParkTurnSuspension(ctx, row))
			}
		})
	}
}

// Hides the one-shot repair capability but keeps manual reset available.
// Automatic recovery must fail closed rather than call the operator API.
type recoveryManualOnlyStore struct {
	subagentbatch.BatchStore
	subagentbatch.TurnAttemptResetStore
	resetCalls int
}

func (s *recoveryManualOnlyStore) ResetTurnAttempt(context.Context, string, string, int64, int, time.Time) (bool, error) {
	s.resetCalls++
	return true, nil
}

func TestRecoverExhaustedTurnsNeverFallsBackToManualReset(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "repair-no-manual-fallback")
	row := recoverySettledRecord(t, store, "batch-manual", "sess-manual", "turn-manual", time.Now().UTC().Add(-time.Hour))
	row.Attempt = subagentbatch.MaxUnconsumedSettlementRetries
	require.NoError(t, store.ParkTurnSuspension(ctx, row))
	manual := &recoveryManualOnlyStore{BatchStore: store, TurnAttemptResetStore: store.(subagentbatch.TurnAttemptResetStore)}
	service := TurnResumeService{Host: TurnResumeHost{Batches: manual}}
	repaired, err := service.RecoverExhaustedTurns(ctx, time.Time{}, 8)
	require.NoError(t, err)
	require.Zero(t, repaired)
	require.Zero(t, manual.resetCalls)
}
