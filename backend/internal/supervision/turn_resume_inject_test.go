package supervision

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestNudgeInjectsSettlementDirectly(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-inject-settled")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	var deliveries []ResumeDelivery
	drains := 0
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		Drain:   func(string, string) { drains++ },
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			deliveries = append(deliveries, delivery)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, result.Injected)
	require.True(t, result.Settled)
	require.Zero(t, drains, "direct injection must not drain a wake")
	require.Len(t, deliveries, 1)
	require.False(t, deliveries[0].Partial)

	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, loaded.Status)
}

func TestNudgeInjectsPartialAndAdvancesWatermark(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-inject-partial")
	var deliveries []ResumeDelivery
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			deliveries = append(deliveries, delivery)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, result.Injected)
	require.True(t, result.Partial)
	require.Len(t, deliveries, 1)
	require.True(t, deliveries[0].Partial)
	require.Len(t, deliveries[0].Delta, 1)

	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, loaded.ReportSeq)

	if _, err := service.Nudge(ctx, park.SessionID, park.TurnID); err != nil {
		t.Fatalf("second nudge: %v", err)
	}
	require.Len(t, deliveries, 1, "the same delta must not inject twice")
}

func TestNudgeInjectErrorLeavesTurnParked(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-inject-error")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	drains := 0
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		Drain:   func(string, string) { drains++ },
		InjectResume: func(context.Context, ResumeDelivery) error {
			return errors.New("injector unavailable")
		},
	}}
	_, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.Error(t, err)
	require.Zero(t, drains, "a failed injection must not fall back to a wake drain")
	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status, "a failed injection must stay retryable")
	require.Zero(t, loaded.Attempt, "a rejected submission must not consume delivery budget")
}

func TestNudgeAcceptedMarkerFailureDoesNotRedeliver(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-accepted-marker-error")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	deliveries := 0
	markerErr := errors.New("result receipt write failed")
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(context.Context, ResumeDelivery) error {
			deliveries++
			return NewAcceptedDeliveryError(markerErr, true)
		},
	}}
	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.ErrorIs(t, err, markerErr)
	require.True(t, result.Injected, "the prompt was accepted despite its marker failure")
	require.True(t, result.AttemptRecorded)
	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, loaded.Status)
	require.Equal(t, 1, loaded.Attempt)
	require.False(t, loaded.ResultsConsumed, "acceptance is not a result-consumption receipt")

	_, err = service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.Equal(t, 1, deliveries, "a bookkeeping failure must not resubmit an accepted prompt")
}

func TestNudgeLegacyDrainWithoutAcceptanceDoesNotSpendBudget(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-drain-no-receipt")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	drains := 0
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		Drain:   func(string, string) { drains++ },
	}}
	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, result.Armed)
	require.False(t, result.Injected)
	require.False(t, result.AttemptRecorded)
	require.Equal(t, 1, drains)
	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Zero(t, loaded.Attempt)
}

func TestNudgeAcceptedPartialMarkerFailureAdvancesWatermark(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-accepted-partial-error")
	markerErr := errors.New("post-acceptance marker failed")
	deliveries := 0
	host := TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			require.True(t, delivery.Partial)
			deliveries++
			return NewAcceptedDeliveryError(markerErr, false)
		},
	}
	delivered, err := NudgeParentParked(ctx, host, park.SessionID)
	require.ErrorIs(t, err, markerErr)
	require.True(t, delivered, "an accepted partial remains delivered when its marker fails")
	require.Equal(t, 1, deliveries)
	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, loaded.ReportSeq)
	require.Zero(t, loaded.Attempt, "progress reports do not spend settlement budget")
	require.False(t, loaded.ResultsConsumed)
	require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)

	delivered, err = NudgeParentParked(ctx, host, park.SessionID)
	require.NoError(t, err)
	require.False(t, delivered)
	require.Equal(t, 1, deliveries, "do not resubmit the already accepted delta")
}
