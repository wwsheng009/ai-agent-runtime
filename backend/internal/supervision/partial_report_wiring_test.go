package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestReconcileParkedTurnReportsPartialOnEdge(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "partial-edge")
	var delivered []PartialReport
	host := SettledSweepHost{
		Batches: store,
		PartialReport: func(_ context.Context, report PartialReport) error {
			delivered = append(delivered, report)
			return nil
		},
	}

	scheduled, err := ReconcileParkedTurn(ctx, host, park)
	require.NoError(t, err)
	require.False(t, scheduled, "a partial report never arms a settlement wake")
	require.Len(t, delivered, 1)
	require.Len(t, delivered[0].Delta, 1)
	require.Equal(t, "batch-done", delivered[0].Delta[0].ID)

	fresh, found, err := store.GetTurnSuspension(ctx, "sess-partial", "turn-partial")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, fresh.ReportSeq)

	_, err = ReconcileParkedTurn(ctx, host, fresh)
	require.NoError(t, err)
	require.Len(t, delivered, 1, "the same delta must not be reported twice")
}

func TestSweepReportsPartialForUnsettledTurn(t *testing.T) {
	ctx := context.Background()
	store, _ := newPartialReportFixture(t, "partial-sweep")
	var delivered []PartialReport
	host := SettledSweepHost{
		Batches: store,
		PartialReport: func(_ context.Context, report PartialReport) error {
			delivered = append(delivered, report)
			return nil
		},
	}

	outcome, err := SweepSettledParkedTurns(ctx, host)
	require.NoError(t, err)
	require.Equal(t, 1, outcome.Scanned)
	require.Zero(t, outcome.WakesScheduled)
	require.Len(t, delivered, 1)
	require.Equal(t, "batch-done", delivered[0].Delta[0].ID)

	outcome, err = SweepSettledParkedTurns(ctx, host)
	require.NoError(t, err)
	require.Equal(t, 1, outcome.Scanned)
	require.Len(t, delivered, 1, "the fallback sweep must honor the durable watermark")
}

func TestSweepReportsFailureImmediatelyEvenWithinGap(t *testing.T) {
	ctx := context.Background()
	store, _ := newPartialReportFixture(t, "partial-sweep-failure")
	_, err := store.UpdateBatch(ctx, "batch-running", -1, func(b *subagentbatch.SubagentBatch) {
		b.Status = subagentbatch.BatchFailed
	})
	require.NoError(t, err)
	// Simulate a very recent successful report; the failure must still go out.
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID:             "sess-partial",
		TurnID:                "turn-partial",
		EpisodeID:             "ep-partial",
		RootScopeID:           "sess-partial",
		ObligationIDs:         []string{"batch-done", "batch-running", "batch-wait"},
		ResumeQueue:           []string{"batch-done", "batch-running", "batch-wait"},
		ParkedAt:              time.Now().UTC().Add(-time.Minute),
		LastReportAt:          time.Now().UTC().Add(-time.Second),
		ReportSeq:             1,
		ReportedObligationIDs: []string{"batch-done"},
	}))

	delivered := 0
	host := SettledSweepHost{
		Batches: store,
		PartialReport: func(context.Context, PartialReport) error {
			delivered++
			return nil
		},
	}
	_, err = SweepSettledParkedTurns(ctx, host)
	require.NoError(t, err)
	require.Equal(t, 1, delivered)
}
