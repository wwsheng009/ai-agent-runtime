package agent

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestSettleParkedTurnOnRunEnd covers the clear half of the §6.12 parked-turn
// lifecycle (EC-E1 "turn 永不结束"): the run boundary removes the durable record
// once every obligation batch is terminal — so the chat actor stops reusing the
// parked turn_id — while a still-running obligation keeps the record for the
// next resume episode.
func TestSettleParkedTurnOnRunEnd(t *testing.T) {
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.True(t, store.IsDurable())

	ag := NewAgentWithLLM(&Config{Name: "settle-agent", Model: "gpt-4"}, nil, llm.NewLLMRuntime(nil))
	ag.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store}))
	loop := &ReActLoop{agent: ag}

	parkAgentSettleTurn(t, store, "turn-parked", "batch-running")
	seedAgentSettleBatch(t, store, "batch-running", subagentbatch.BatchRunning)

	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-parked")
	_, ok, err := store.GetTurnSuspension(ctx, "sess-1", "turn-parked")
	require.NoError(t, err)
	require.True(t, ok, "a still-running obligation must keep the parked record")

	_, err = store.UpdateBatch(ctx, "batch-running", -1, func(batch *subagentbatch.SubagentBatch) {
		batch.Status = subagentbatch.BatchCompleted
	})
	require.NoError(t, err)

	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-parked")
	_, ok, err = store.GetTurnSuspension(ctx, "sess-1", "turn-parked")
	require.NoError(t, err)
	require.True(t, ok,
		"a terminal child obligation must stay parked until its result packet was consumed")
	unconsumed, ok, err := store.GetTurnSuspension(ctx, "sess-1", "turn-parked")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, subagentbatch.TurnStatusParked, unconsumed.Status)
	require.Zero(t, unconsumed.Attempt,
		"a run end must not spend the bounded resume budget: only a delivered resume may")
	markParkedResultsConsumedForTest(t, store, "sess-1", "turn-parked")
	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-parked")
	// The audit row of a finished turn is no longer part of the "still parked"
	// read; it stays readable through TurnStateStore.GetTurn.
	settled, ok, err := store.(subagentbatch.TurnStateStore).GetTurn(ctx, "sess-1", "turn-parked")
	require.NoError(t, err)
	require.True(t, ok, "a completed turn must keep its durable audit row")
	require.Equal(t, subagentbatch.TurnStatusDone, settled.Status)
	require.True(t, settled.ResultsConsumed)
	require.False(t, settled.CompletedAt.IsZero(), "run-end completion records completed_at")

	// The run ctx is routinely canceled on this path (ESC / deadline / step
	// limit), so the clear must still land through the detached-context fallback.
	parkAgentSettleTurn(t, store, "turn-canceled-ctx", "batch-done")
	seedAgentSettleBatch(t, store, "batch-done", subagentbatch.BatchCompleted)
	markParkedResultsConsumedForTest(t, store, "sess-1", "turn-canceled-ctx")
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	loop.settleParkedTurnOnRunEnd(canceledCtx, "sess-1", "turn-canceled-ctx")
	canceled, ok, err := store.(subagentbatch.TurnStateStore).GetTurn(ctx, "sess-1", "turn-canceled-ctx")
	require.NoError(t, err)
	require.True(t, ok, "a canceled run ctx must not block the done transition")
	require.Equal(t, subagentbatch.TurnStatusDone, canceled.Status)

	// Unresolvable state is a no-op: no record, no session id, no coordinator.
	// 孤儿记录自愈：义务已全终态的历史挂起记录，在任意 run 边界一并结清；
	// 仍欠运行中义务的记录必须保留。
	parkAgentSettleTurn(t, store, "turn-stale", "batch-stale")
	seedAgentSettleBatch(t, store, "batch-stale", subagentbatch.BatchCompleted)
	markParkedResultsConsumedForTest(t, store, "sess-1", "turn-stale")
	parkAgentSettleTurn(t, store, "turn-live", "batch-live")
	seedAgentSettleBatch(t, store, "batch-live", subagentbatch.BatchRunning)

	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-live")
	staleRecord, stale, err := store.(subagentbatch.TurnStateStore).GetTurn(ctx, "sess-1", "turn-stale")
	require.NoError(t, err)
	require.True(t, stale, "a terminal orphan record must still be auditable")
	require.Equal(t, subagentbatch.TurnStatusDone, staleRecord.Status)
	liveRecord, live, err := store.GetTurnSuspension(ctx, "sess-1", "turn-live")
	require.NoError(t, err)
	require.True(t, live, "a still-running obligation keeps its record")
	require.Equal(t, subagentbatch.TurnStatusParked, liveRecord.Status)

	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-unknown")
	loop.settleParkedTurnOnRunEnd(ctx, "", "turn-parked")
	(&ReActLoop{}).settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-parked")
}

func TestSettleParkedTurnOnRunEndKeepsDeliveryBudgetForResumes(t *testing.T) {
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches-retry.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ag := NewAgentWithLLM(&Config{Name: "settle-retry-agent", Model: "gpt-4"}, nil, llm.NewLLMRuntime(nil))
	ag.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store}))
	bus := runtimeevents.NewBus()
	ag.SetEventBus(bus)
	var exhaustedMu sync.Mutex
	exhausted := 0
	bus.Subscribe(runtimeevents.EventTurnResultsUnconsumed, func(event runtimeevents.Event) {
		exhaustedMu.Lock()
		defer exhaustedMu.Unlock()
		exhausted++
		require.Equal(t, "turn-retry", event.Payload["turn_id"])
		require.Equal(t, true, event.Payload["attempt_exhausted"])
		require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries, event.Payload["attempt"])
	})
	projected := 0
	ag.SetTurnSuspensionProjector(func(_ context.Context, record *subagentbatch.TurnSuspension) error {
		require.NotNil(t, record)
		require.Greater(t, record.Attempt, 0)
		projected++
		return nil
	})
	loop := &ReActLoop{agent: ag}

	parkAgentSettleTurn(t, store, "turn-retry", "batch-retry")
	seedAgentSettleBatch(t, store, "batch-retry", subagentbatch.BatchCompleted)

	// Run ends alone never spend the resume budget: before this fix a user turn
	// that merely ended while a child result was unread exhausted the retries of
	// resumes that were never delivered, stranding the parked turn at the
	// ceiling with no delivery in its history.
	for i := 0; i <= subagentbatch.MaxUnconsumedSettlementRetries+1; i++ {
		loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-retry")
		record, ok, readErr := store.GetTurnSuspension(ctx, "sess-1", "turn-retry")
		require.NoError(t, readErr)
		require.True(t, ok)
		require.Equal(t, subagentbatch.TurnStatusParked, record.Status)
		require.Zero(t, record.Attempt)
	}
	require.Zero(t, projected, "an unconsumed run end alone must not project a retry edge")

	// The budget is spent by delivered resumes. Three deliveries (each followed
	// by an unconsumed parent run end) reach the ceiling, and the exhaustion edge
	// is projected exactly once for the episode.
	stateStore := store.(subagentbatch.TurnStateStore)
	deliveryStore := store.(subagentbatch.TurnResumeDeliveryStore)
	for attempt := 1; attempt <= subagentbatch.MaxUnconsumedSettlementRetries; attempt++ {
		before, ok, readErr := stateStore.GetTurn(ctx, "sess-1", "turn-retry")
		require.NoError(t, readErr)
		require.True(t, ok)
		now := time.Now().UTC()
		leased, won, leaseErr := stateStore.TryLeaseTurn(ctx, "sess-1", "turn-retry", "test-owner", before.Version, now, now.Add(time.Minute))
		require.NoError(t, leaseErr)
		require.True(t, won)
		_, markErr := stateStore.MarkTurnRunning(ctx, "sess-1", "turn-retry", "test-owner", now)
		require.NoError(t, markErr)
		recorded, recordErr := deliveryStore.RecordTurnResumeDelivery(
			ctx, leased,
			subagentbatch.MaxUnconsumedSettlementRetries, now,
		)
		require.NoError(t, recordErr)
		require.True(t, recorded)
		loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-retry")
	}

	record, ok, readErr := store.GetTurnSuspension(ctx, "sess-1", "turn-retry")
	require.NoError(t, readErr)
	require.True(t, ok)
	require.Equal(t, subagentbatch.MaxUnconsumedSettlementRetries, record.Attempt)

	// The ceiling run end projects the exhausted snapshot once; a later run end
	// at the same ceiling must stay silent.
	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-retry")
	exhaustedMu.Lock()
	require.Equal(t, 1, exhausted, "the exhaustion edge must be emitted exactly once")
	exhaustedMu.Unlock()
	require.Greater(t, projected, 0, "the ceiling snapshot is projected")

	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-retry")
	exhaustedMu.Lock()
	require.Equal(t, 1, exhausted, "a later run end at the same ceiling must not repeat the edge")
	exhaustedMu.Unlock()
}

func parkAgentSettleTurn(t *testing.T, store subagentbatch.BatchStore, turnID, batchID string) {
	t.Helper()
	require.NoError(t, store.ParkTurnSuspension(context.Background(), &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     "ep-settle",
		SessionID:     "sess-1",
		RootScopeID:   "sess-1",
		ObligationIDs: []string{batchID},
	}))
}

func markParkedResultsConsumedForTest(
	t *testing.T,
	store subagentbatch.BatchStore,
	sessionID, turnID string,
) {
	t.Helper()
	ctx := context.Background()
	record, ok, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, record)
	matched, err := subagentbatch.MarkTurnResultsConsumedForIdentity(
		ctx,
		store,
		sessionID,
		turnID,
		record.EpisodeID,
		record.ParkedAt,
		record.Epoch,
	)
	require.NoError(t, err)
	require.True(t, matched, "the test receipt must target the exact parked snapshot")
}

func seedAgentSettleBatch(t *testing.T, store subagentbatch.BatchStore, batchID string, status subagentbatch.BatchStatus) {
	t.Helper()
	_, err := store.CreateBatch(context.Background(), &subagentbatch.SubagentBatch{
		BatchID:         batchID,
		RootScopeID:     "sess-1",
		ParentSessionID: "sess-1",
		Status:          status,
	}, nil)
	require.NoError(t, err)
}
