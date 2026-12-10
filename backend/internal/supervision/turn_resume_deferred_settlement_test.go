package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func newSettledParkFixture(t *testing.T, name string) (subagentbatch.BatchStore, *subagentbatch.TurnSuspension) {
	t.Helper()
	store := newAdmissionBatchStore(t, name)
	ctx := context.Background()
	now := time.Now().UTC()
	created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-settled",
		RootScopeID:     "sess-deferred",
		ParentSessionID: "sess-deferred",
		ParentTurnID:    "turn-deferred",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       1,
		CompletedCount:  1,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.True(t, created)
	park := &subagentbatch.TurnSuspension{
		SessionID:     "sess-deferred",
		TurnID:        "turn-deferred",
		EpisodeID:     "ep-deferred",
		RootScopeID:   "sess-deferred",
		ObligationIDs: []string{"batch-settled"},
		ParkedAt:      now.Add(-time.Minute),
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, park))
	return store, park
}

// TestNudgeBusyParentDefersSettlementInsteadOfDropping pins the P0-2 closure:
// the turn-end edge is published before the actor reports idle, so the only
// automatic nudge a parked turn gets routinely observes a busy parent. Dropping
// it there was the six-hour stall; the host must instead be asked to re-check.
func TestNudgeBusyParentDefersSettlementInsteadOfDropping(t *testing.T) {
	ctx := context.Background()
	store, park := newSettledParkFixture(t, "busy-settlement")

	injections := 0
	var deferred []*subagentbatch.TurnSuspension
	service := TurnResumeService{Host: TurnResumeHost{
		Batches:  store,
		Runnable: func(context.Context, string, string, string) bool { return false },
		InjectResume: func(context.Context, ResumeDelivery) error {
			injections++
			return nil
		},
		DeferSettlement: func(_ context.Context, record *subagentbatch.TurnSuspension) {
			deferred = append(deferred, record)
		},
	}}

	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, result.Found)
	require.True(t, result.Deferred, "a busy parent must defer, never drop")
	require.False(t, result.Injected)
	require.False(t, result.Armed)
	require.False(t, result.AttemptRecorded)
	require.Zero(t, injections)
	require.Len(t, deferred, 1)
	require.Equal(t, park.TurnID, deferred[0].TurnID)

	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)
	require.Zero(t, loaded.Attempt, "a deferred delivery must not spend the resume budget")

	// Once the parent is idle the deferred re-check lands the same settlement.
	runnable := true
	service.Host.Runnable = func(context.Context, string, string, string) bool { return runnable }
	result, err = service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, result.Injected)
	require.True(t, result.AttemptRecorded)
	require.Equal(t, 1, injections)
}
