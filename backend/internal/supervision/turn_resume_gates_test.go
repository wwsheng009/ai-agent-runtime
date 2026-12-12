package supervision

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestNudgeStrictJoinBlocksMissingBatch pins the resume-side strict join:
// a listed batch whose row disappeared is unknown, not terminal, so neither a
// settlement resume nor a done transition may happen off it.
func TestNudgeStrictJoinBlocksMissingBatch(t *testing.T) {
	ctx := context.Background()
	store, _ := newPartialReportFixture(t, "strict-missing-batch")
	sessionID, turnID := "sess-strict", "turn-strict"
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: sessionID, TurnID: turnID, EpisodeID: "ep-strict",
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch-done", "batch-missing"},
		ParkedAt:      time.Now().UTC(),
	}))
	var injected int32
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			require.Equal(t, TurnAttentionUnknown, delivery.Attention)
			require.False(t, delivery.Verdict.AllTerminal(true))
			atomic.AddInt32(&injected, 1)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, result.Injected, "a missing batch must return an attention decision, not settlement")
	require.True(t, result.Attention)
	require.False(t, result.Settled)
	require.Equal(t, int32(1), atomic.LoadInt32(&injected))

	stateStore := store.(subagentbatch.TurnStateStore)
	record, found, err := stateStore.GetTurn(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, record.Status)
	require.False(t, record.ResultsConsumed)

	consumed, err := stateStore.MarkResultsConsumed(ctx, sessionID, turnID, int64(record.Epoch), time.Now().UTC())
	require.NoError(t, err)
	require.True(t, consumed)
	completion, err := service.Complete(ctx, sessionID, turnID, record.Epoch)
	require.NoError(t, err)
	require.NotEqual(t, subagentbatch.TurnStatusDone, completion.Status,
		"a missing batch must not complete the turn")
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, completion.Status)
	require.True(t, completion.ResultsConsumed,
		"a repark must preserve the already-consumed receipt bit")
}

// TestNudgeInjectedPartialHonorsCadence pins the production inject path to the
// same partial-report policy as the sink path: success deltas debounce and
// coalesce, failures stay immediate.
func TestNudgeInjectedPartialHonorsCadence(t *testing.T) {
	ctx := context.Background()
	store, _ := newPartialReportFixture(t, "injected-partial-cadence")
	sessionID, turnID := "sess-cadence", "turn-cadence"
	park := func(parkedAt time.Time) {
		require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			SessionID: sessionID, TurnID: turnID, EpisodeID: "ep-cadence",
			RootScopeID:   sessionID,
			ObligationIDs: []string{"batch-done", "batch-running", "batch-wait"},
			ParkedAt:      parkedAt,
		}))
	}
	park(time.Now().UTC())
	var injected int32
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(context.Context, ResumeDelivery) error {
			atomic.AddInt32(&injected, 1)
			return nil
		},
	}}

	// A successful terminal delta inside the 2s debounce window must coalesce.
	_, err := service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.Zero(t, atomic.LoadInt32(&injected), "success delta inside Debounce must not inject")

	// Move the park time outside the window: the first success is delivered and
	// its watermark advances.
	park(time.Now().UTC().Add(-3 * time.Second))
	result, err := service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, result.Injected)
	require.Equal(t, int32(1), atomic.LoadInt32(&injected))

	// Another success inside the 30s MinGap must be coalesced.
	_, err = store.UpdateBatch(ctx, "batch-running", -1, func(b *subagentbatch.SubagentBatch) {
		b.Status = subagentbatch.BatchCompleted
	})
	require.NoError(t, err)
	_, err = service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.Equal(t, int32(1), atomic.LoadInt32(&injected), "success delta inside MinGap must not inject")

	// A failure bypasses the gap and is delivered immediately.
	_, err = store.UpdateBatch(ctx, "batch-wait", -1, func(b *subagentbatch.SubagentBatch) {
		b.Status = subagentbatch.BatchFailed
	})
	require.NoError(t, err)
	_, err = service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.Equal(t, int32(2), atomic.LoadInt32(&injected), "failure delta must bypass MinGap")
}

// TestNudgeLeasesConsumedParkedTurn pins the results-consumed/lease boundary:
// once the parent has received the child results the turn may still need one
// resume to finish, so the settlement lease must not require
// results_consumed=0.
func TestNudgeLeasesConsumedParkedTurn(t *testing.T) {
	ctx := context.Background()
	store, _ := newPartialReportFixture(t, "consumed-lease")
	sessionID, turnID := "sess-consumed-lease", "turn-consumed-lease"
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: sessionID, TurnID: turnID, EpisodeID: "ep-consumed-lease",
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch-done", "batch-running", "batch-wait"},
		ParkedAt:      time.Now().UTC(),
	}))
	stateStore := store.(subagentbatch.TurnStateStore)
	record, found, err := stateStore.GetTurn(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	consumed, err := stateStore.MarkResultsConsumed(ctx, sessionID, turnID, int64(record.Epoch), time.Now().UTC())
	require.NoError(t, err)
	require.True(t, consumed)

	var injected int32
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(context.Context, ResumeDelivery) error {
			atomic.AddInt32(&injected, 1)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, result.Injected, "a consumed+ready parked turn must still be leased for its final resume")
	require.Equal(t, int32(1), atomic.LoadInt32(&injected))
	loaded, found, err := stateStore.GetTurn(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, loaded.Status)
}
