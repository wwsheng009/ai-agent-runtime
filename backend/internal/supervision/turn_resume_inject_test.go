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
	require.Equal(t, subagentbatch.TurnStateSubmitted, loaded.State)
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
	require.Equal(t, subagentbatch.TurnStateWakeReady, loaded.State, "a failed injection must stay retryable")
}
