package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func newPartialReportFixture(t *testing.T, name string) (subagentbatch.BatchStore, *subagentbatch.TurnSuspension) {
	t.Helper()
	store := newAdmissionBatchStore(t, name)
	ctx := context.Background()
	now := time.Now().UTC()
	park := &subagentbatch.TurnSuspension{
		SessionID:     "sess-partial",
		TurnID:        "turn-partial",
		EpisodeID:     "ep-partial",
		RootScopeID:   "sess-partial",
		ObligationIDs: []string{"batch-done", "batch-running", "batch-wait"},
		ResumeQueue:   []string{"batch-done", "batch-running", "batch-wait"},
		ParkedAt:      now.Add(-time.Minute),
	}
	for _, spec := range []struct {
		id     string
		status subagentbatch.BatchStatus
	}{
		{"batch-done", subagentbatch.BatchCompleted},
		{"batch-running", subagentbatch.BatchRunning},
		{"batch-wait", subagentbatch.BatchRunning},
	} {
		created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
			BatchID:         spec.id,
			RootScopeID:     "sess-partial",
			ParentSessionID: "sess-partial",
			ParentTurnID:    "turn-partial",
			ExecutionMode:   subagentbatch.ExecutionModeBackground,
			Status:          spec.status,
			TaskCount:       1,
			CreatedAt:       now,
			UpdatedAt:       now,
		}, nil)
		require.NoError(t, err)
		require.True(t, created)
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, park))
	return store, park
}

func TestReportParkedTurnDeliversDeltaOnceThenSweepSeesWatermark(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "partial-service")
	now := time.Now().UTC()

	var delivered []PartialReport
	sink := func(_ context.Context, report PartialReport) error {

		delivered = append(delivered, report)
		return nil
	}

	written, err := ReportParkedTurn(ctx, store, park, subagentbatch.ObligationResolvers{}, now, DefaultPartialReportConfig(), sink)
	require.NoError(t, err)

	require.True(t, written)
	require.Len(t, delivered, 1)
	require.Len(t, delivered[0].Delta, 1)
	require.Equal(t, "batch-done", delivered[0].Delta[0].ID)
	require.Equal(t, "first_report", delivered[0].Reason)

	// Same stale record: the watermark already covers the delta, so no repeat.
	written, err = ReportParkedTurn(ctx, store, park, subagentbatch.ObligationResolvers{}, now.Add(time.Minute), DefaultPartialReportConfig(), sink)
	require.NoError(t, err)
	require.False(t, written)
	require.Len(t, delivered, 1)

	loaded, found, err := store.GetTurnSuspension(ctx, "sess-partial", "turn-partial")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, loaded.ReportSeq)
	require.Equal(t, []string{"batch-done"}, loaded.ReportedObligationIDs)
}

func TestReportParkedTurnYieldsToSettlementWhenAllTerminal(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "partial-settled")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) { b.Status = subagentbatch.BatchCompleted })
		require.NoError(t, err)
	}

	called := false
	written, err := ReportParkedTurn(ctx, store, park, subagentbatch.ObligationResolvers{}, time.Now().UTC(), DefaultPartialReportConfig(), func(context.Context, PartialReport) error {
		called = true
		return nil
	})
	require.NoError(t, err)
	require.False(t, written)
	require.False(t, called, "settlement owns the all-terminal path")
}

func TestReportParkedTurnFailureBypassesMinGap(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "partial-failure")
	_, err := store.UpdateBatch(ctx, "batch-running", -1, func(b *subagentbatch.SubagentBatch) { b.Status = subagentbatch.BatchFailed })
	require.NoError(t, err)
	park.LastReportAt = time.Now().UTC().Add(-time.Second)

	called := 0
	written, err := ReportParkedTurn(ctx, store, park, subagentbatch.ObligationResolvers{}, time.Now().UTC(), DefaultPartialReportConfig(), func(context.Context, PartialReport) error {
		called++
		return nil
	})
	require.NoError(t, err)
	require.True(t, written)
	require.Equal(t, 1, called)
}
