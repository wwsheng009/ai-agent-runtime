package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type terminalJobResolver struct{}

func (terminalJobResolver) BackgroundJobExecution(_ context.Context, jobID string) (subagentbatch.ExecutionRecord, bool, error) {
	return subagentbatch.ExecutionRecord{
		ExecutionID: jobID, Kind: subagentbatch.ExecutionKindBackgroundJob, Status: subagentbatch.ExecutionSucceeded,
	}, true, nil
}

func TestTurnResumeCompleteWithoutChildResults(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "complete-no-child-results")
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: "sess-no-results", TurnID: "turn-no-results", EpisodeID: "ep-no-results",
		RootScopeID: "sess-no-results", ObligationIDs: []string{"job:job-no-results"},
		ParkedAt: time.Now().UTC(),
	}))
	stateStore := store.(subagentbatch.TurnStateStore)
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		Resolvers: subagentbatch.ObligationResolvers{
			BackgroundJobs: terminalJobResolver{},
		},
	}}
	completion, err := service.Complete(ctx, "sess-no-results", "turn-no-results", 0)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusDone, completion.Status)
	require.True(t, completion.ResultsConsumed, "no result-bearing obligation is trivially consumed")
	require.False(t, completion.CompletedAt.IsZero())

	loaded, found, err := stateStore.GetTurn(ctx, "sess-no-results", "turn-no-results")
	require.NoError(t, err)
	require.True(t, found, "done rows remain for audit")
	require.Equal(t, subagentbatch.TurnStatusDone, loaded.Status)
	require.True(t, loaded.ResultsConsumed)

	// Done rows are not part of the parked work set, but Get still reads them.
	parkedRows, err := store.ListTurnSuspensions(ctx, "sess-no-results")
	require.NoError(t, err)
	require.Empty(t, parkedRows, "ListTurnSuspensions must exclude done rows")
	parked, err := stateStore.ListParkedTurns(ctx, 16)
	require.NoError(t, err)
	for _, row := range parked {
		require.NotEqual(t, "turn-no-results", row.TurnID)
	}
}

// This deliberately hides the delivery-receipt capability while keeping the
// old retry API visible. Lack of a receipt must not revive spend-on-run-end.
type completionWithoutDeliveryReceiptStore struct {
	subagentbatch.BatchStore
	subagentbatch.TurnStateStore
	retryCalls int
}

func (s *completionWithoutDeliveryReceiptStore) BumpUnconsumedSettlementRetry(
	context.Context, string, string, string, time.Time, int64, int,
) (bool, error) {
	s.retryCalls++
	return true, nil
}

func TestTurnResumeCompleteWithoutDeliveryReceiptDoesNotSpendBudget(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "complete-no-delivery-receipt")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	legacy := &completionWithoutDeliveryReceiptStore{
		BatchStore: store, TurnStateStore: store.(subagentbatch.TurnStateStore),
	}
	service := TurnResumeService{Host: TurnResumeHost{Batches: legacy}}
	record, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)

	for range subagentbatch.MaxUnconsumedSettlementRetries + 1 {
		completion, err := service.Complete(ctx, record.SessionID, record.TurnID, record.Epoch)
		require.NoError(t, err)
		require.False(t, completion.RetryBumped)
		require.False(t, completion.RetryExhausted)
		record, found, err = store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
		require.NoError(t, err)
		require.True(t, found)
		require.Zero(t, record.Attempt)
		require.False(t, record.ResultsConsumed)
	}
	require.Zero(t, legacy.retryCalls, "run end is not evidence of a delivered resume")
}
