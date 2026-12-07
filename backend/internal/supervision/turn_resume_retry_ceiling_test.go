package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestTurnResumeCompleteRetryCeilingDoesNotNudge(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "complete-retry-ceiling")
	_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "batch-ceiling", RootScopeID: "sess-ceiling",
		ParentSessionID: "sess-ceiling", ParentTurnID: "turn-ceiling",
		ExecutionMode: subagentbatch.ExecutionModeBackground,
		Status:        subagentbatch.BatchCompleted,
		Version:       1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: "sess-ceiling", TurnID: "turn-ceiling", EpisodeID: "ep-ceiling",
		RootScopeID: "sess-ceiling", ObligationIDs: []string{"batch-ceiling"},
	}))

	stateStore := store.(subagentbatch.TurnStateStore)
	service := TurnResumeService{Host: TurnResumeHost{Batches: store}}
	for i := 0; i < subagentbatch.MaxUnconsumedSettlementRetries; i++ {
		record, found, readErr := stateStore.GetTurn(ctx, "sess-ceiling", "turn-ceiling")
		require.NoError(t, readErr)
		require.True(t, found)
		_, err = service.Complete(ctx, "sess-ceiling", "turn-ceiling", record.Epoch)
		require.NoError(t, err)
	}
	ceiling, found, err := stateStore.GetTurn(ctx, "sess-ceiling", "turn-ceiling")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, ceiling.Status)
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries, ceiling.Attempt)
	require.False(t, ceiling.ResultsConsumed)

	injected := 0
	service.Host.InjectResume = func(context.Context, ResumeDelivery) error {
		injected++
		return nil
	}
	result, err := service.Nudge(ctx, "sess-ceiling", "turn-ceiling")
	require.NoError(t, err)
	require.False(t, result.Armed)
	require.False(t, result.Injected)
	require.Zero(t, injected, "the retry ceiling must not trigger an automatic resume")
	swept, err := service.Sweep(ctx, 16)
	require.NoError(t, err)
	require.Zero(t, swept.WakesScheduled)
	require.Zero(t, injected)

	after, found, err := stateStore.GetTurn(ctx, "sess-ceiling", "turn-ceiling")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, after.Status)
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries, after.Attempt)
}
