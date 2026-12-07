package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestTurnResumeE2E covers the API-host spawn -> park -> terminal -> resume ->
// done path against a durable batch store.
func TestTurnResumeE2E(t *testing.T) {
	ctx := context.Background()
	batches := newAPISupervisionBatchStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	sessionID, turnID, batchID := "sess-e2e-api", "turn-e2e-api", "batch-e2e-api"
	_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         batchID,
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    turnID,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: sessionID, TurnID: turnID, EpisodeID: "ep-e2e-api",
		RootScopeID: sessionID, ObligationIDs: []string{batchID}, ParkedAt: now,
	}))

	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches: batches,
		InjectResume: func(context.Context, supervision.ResumeDelivery) error {
			return nil
		},
	}}
	if _, err := service.Nudge(ctx, sessionID, turnID); err != nil {
		t.Fatalf("resume nudge before terminal: %v", err)
	}

	_, err = batches.UpdateBatch(ctx, batchID, -1, func(b *subagentbatch.SubagentBatch) {
		b.Status = subagentbatch.BatchCompleted
	})
	require.NoError(t, err)
	stateStore := batches.(subagentbatch.TurnStateStore)
	result, err := service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, result.Injected, "terminal spawn must be resumed")
	record, found, err := stateStore.GetTurn(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, record.Status)

	consumed, err := stateStore.MarkResultsConsumed(ctx, sessionID, turnID, int64(record.Epoch), now)
	require.NoError(t, err)
	require.True(t, consumed)
	completion, err := service.Complete(ctx, sessionID, turnID, record.Epoch)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusDone, completion.Status)
	require.True(t, completion.ResultsConsumed)

	final, found, err := stateStore.GetTurn(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusDone, final.Status)
	require.True(t, final.ResultsConsumed)
	require.False(t, final.CompletedAt.IsZero())
}
