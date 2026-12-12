package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestTurnResumeCompleteRetryCeilingReturnsOneAttention(t *testing.T) {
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
	injected := 0
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			injected++
			if injected > subagentbatch.MaxUnconsumedSettlementRetries {
				require.Equal(t, TurnAttentionResults, delivery.Attention)
			}
			return nil
		},
	}}
	// The budget is spent per accepted delivery, not per parent run end: each
	// delivered resume re-parks the turn (epoch+1) with one attempt recorded.
	for attempt := 1; attempt <= subagentbatch.MaxUnconsumedSettlementRetries; attempt++ {
		result, nudgeErr := service.Nudge(ctx, "sess-ceiling", "turn-ceiling")
		require.NoError(t, nudgeErr)
		require.True(t, result.Injected)
		require.True(t, result.AttemptRecorded)
		require.Equal(t, attempt, injected)
		record, found, readErr := stateStore.GetTurn(ctx, "sess-ceiling", "turn-ceiling")
		require.NoError(t, readErr)
		require.True(t, found)
		_, err = service.Complete(ctx, "sess-ceiling", "turn-ceiling", record.Epoch)
		require.NoError(t, err)
	}
	ceiling, found, err := stateStore.GetTurn(ctx, "sess-ceiling", "turn-ceiling")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, ceiling.Status)
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries, ceiling.Attempt)
	require.False(t, ceiling.ResultsConsumed)

	result, err := service.Nudge(ctx, "sess-ceiling", "turn-ceiling")
	require.NoError(t, err)
	require.True(t, result.Armed)
	require.True(t, result.Injected)
	require.True(t, result.Attention)
	require.False(t, result.AttemptRecorded)
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries+1, injected,
		"the retry ceiling returns one decision-only resume, not another settlement retry")
	swept, err := service.Sweep(ctx, 16)
	require.NoError(t, err)
	require.Zero(t, swept.WakesScheduled)
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries+1, injected)

	after, found, err := stateStore.GetTurn(ctx, "sess-ceiling", "turn-ceiling")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, after.Status)
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries, after.Attempt)
}

// TestTurnResumeRunEndDoesNotSpendAttemptBudget pins the P1 accounting fix: a
// parent run that ends while child results are still unread must not consume
// the bounded resume budget. Only a delivered resume may spend it, otherwise a
// user turn that merely ended parks the turn at the ceiling with no delivery in
// its history.
func TestTurnResumeRunEndDoesNotSpendAttemptBudget(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "run-end-no-charge")
	_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "batch-run-end", RootScopeID: "sess-run-end",
		ParentSessionID: "sess-run-end", ParentTurnID: "turn-run-end",
		ExecutionMode: subagentbatch.ExecutionModeBackground,
		Status:        subagentbatch.BatchCompleted,
		Version:       1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: "sess-run-end", TurnID: "turn-run-end", EpisodeID: "ep-run-end",
		RootScopeID: "sess-run-end", ObligationIDs: []string{"batch-run-end"},
	}))

	stateStore := store.(subagentbatch.TurnStateStore)
	service := TurnResumeService{Host: TurnResumeHost{Batches: store}}
	for i := 0; i < subagentbatch.MaxUnconsumedSettlementRetries+2; i++ {
		record, found, readErr := stateStore.GetTurn(ctx, "sess-run-end", "turn-run-end")
		require.NoError(t, readErr)
		require.True(t, found)
		completion, completeErr := service.Complete(ctx, "sess-run-end", "turn-run-end", record.Epoch)
		require.NoError(t, completeErr)
		require.False(t, completion.RetryBumped, "a run end must not bump the delivery budget")
		require.False(t, completion.RetryExhausted)
	}

	parked, found, err := stateStore.GetTurn(ctx, "sess-run-end", "turn-run-end")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, parked.Status)
	require.Zero(t, parked.Attempt, "run ends alone must never consume the resume budget")

	injected := 0
	service.Host.InjectResume = func(context.Context, ResumeDelivery) error {
		injected++
		return nil
	}
	result, err := service.Nudge(ctx, "sess-run-end", "turn-run-end")
	require.NoError(t, err)
	require.True(t, result.Injected, "the turn must still be resumable after unrelated run ends")
	require.True(t, result.AttemptRecorded)
	require.Equal(t, 1, injected)
}
