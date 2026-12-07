package subagentbatch

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func partialView(id string, state ObligationState) ObligationView {
	return ObligationView{ID: id, Kind: ObligationKindBatch, State: state, Terminal: true}
}

func TestNewlyTerminalObligationsExcludesReported(t *testing.T) {
	views := []ObligationView{
		partialView("batch-a", ObligationSucceeded),
		{ID: "batch-b", Kind: ObligationKindBatch, State: ObligationRunning},
		partialView("batch-c", ObligationFailed),
	}
	delta := NewlyTerminalObligations(views, []string{"batch-a"})
	require.Len(t, delta, 1)
	require.Equal(t, "batch-c", delta[0].ID)
	require.Empty(t, NewlyTerminalObligations(views, []string{"batch-a", "batch-c"}))
}

func TestPartialReportDueHonorsFailureGapAndBudget(t *testing.T) {
	now := time.Now().UTC()
	cfg := DefaultPartialReportConfig()
	success := []ObligationView{partialView("batch-a", ObligationSucceeded)}
	failure := []ObligationView{partialView("batch-a", ObligationFailed)}

	record := &TurnSuspension{Status: TurnStatusParked, ParkedAt: now.Add(-time.Minute)}
	due, reason := PartialReportDue(record, failure, now, cfg)
	require.True(t, due)
	require.Equal(t, "failure_immediate", reason)

	due, reason = PartialReportDue(record, success, now, cfg)
	require.True(t, due)
	require.Equal(t, "first_report", reason)

	reported := &TurnSuspension{
		Status:       TurnStatusParked,
		ParkedAt:     now.Add(-time.Minute),
		LastReportAt: now.Add(-10 * time.Second),
	}
	due, reason = PartialReportDue(reported, success, now, cfg)
	require.False(t, due)
	require.Equal(t, "min_gap", reason)

	reported.LastReportAt = now.Add(-31 * time.Second)
	due, reason = PartialReportDue(reported, success, now, cfg)
	require.True(t, due)
	require.Equal(t, "delta", reason)

	reported.ReportSeq = cfg.MaxPerEpoch
	due, reason = PartialReportDue(reported, success, now, cfg)
	require.False(t, due)
	require.Equal(t, "budget_exhausted", reason)

	due, reason = PartialReportDue(record, nil, now, cfg)
	require.False(t, due)
	require.Equal(t, "no_delta", reason)
}

func TestMarkPartialReportDeliveredAdvancesWatermarkOnce(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "partial-report.db")
	now := time.Now().UTC()

	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID:     "sess-report",
		TurnID:        "turn-report",
		EpisodeID:     "ep-report",
		RootScopeID:   "sess-report",
		ObligationIDs: []string{"batch-a", "batch-b"},
		ParkedAt:      now.Add(-time.Minute),
	}))

	written, err := store.MarkPartialReportDelivered(ctx, "sess-report", "turn-report", 0, []string{"batch-a"}, now)
	require.NoError(t, err)
	require.True(t, written)

	loaded, found, err := store.GetTurnSuspension(ctx, "sess-report", "turn-report")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, loaded.ReportSeq)
	require.Equal(t, []string{"batch-a"}, loaded.ReportedObligationIDs)
	require.False(t, loaded.LastReportAt.IsZero())

	stale := loaded.Version - 1
	written, err = store.MarkPartialReportDelivered(ctx, "sess-report", "turn-report", stale, []string{"batch-b"}, now)
	require.NoError(t, err)
	require.False(t, written, "stale version must not advance the watermark")

	written, err = store.MarkPartialReportDelivered(ctx, "sess-report", "turn-report", loaded.Version, []string{"batch-b"}, now.Add(time.Second))
	require.NoError(t, err)
	require.True(t, written)

	loaded, found, err = store.GetTurnSuspension(ctx, "sess-report", "turn-report")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 2, loaded.ReportSeq)
	require.ElementsMatch(t, []string{"batch-a", "batch-b"}, loaded.ReportedObligationIDs)
}

func TestPartialReportDeltaHashIsStable(t *testing.T) {
	a := PartialReportDeltaHash([]ObligationView{partialView("batch-b", ObligationSucceeded), partialView("batch-a", ObligationSucceeded)})
	b := PartialReportDeltaHash([]ObligationView{partialView("batch-a", ObligationSucceeded), partialView("batch-b", ObligationSucceeded)})
	require.Equal(t, a, b)
	require.NotEqual(t, a, PartialReportDeltaHash([]ObligationView{partialView("batch-a", ObligationSucceeded)}))
}
