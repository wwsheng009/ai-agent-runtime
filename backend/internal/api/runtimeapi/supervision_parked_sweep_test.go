package runtimeapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestSweepSettledParkedTurnsRetainsOrphanAndSchedulesWake is the API-side
// recovery boundary: the sweep schedules a wake for a settled orphan but
// retains its suspension until the parent run-end path confirms execution.
func TestSweepSettledParkedTurnsRetainsOrphanAndSchedulesWake(t *testing.T) {
	handler, store := newAPISupervisionBudgetTestHandler(t, "api-parked-sweep")
	batches := newAPISupervisionBatchStore(t)
	handler.SetSubagentBatchStore(batches)
	ctx := context.Background()
	now := time.Now().UTC()

	// 清扫的 turn.resumed 必须先落 EventStore 带上 seq（ProducerPersistedEvent
	// 的落盘判定），否则审计只进实时流。
	var mu sync.Mutex
	var resumed []runtimeevents.Event
	handler.getRuntimeEventBus().Subscribe(runtimeevents.EventTurnResumed, func(event runtimeevents.Event) {
		mu.Lock()
		defer mu.Unlock()
		resumed = append(resumed, event)
	})

	const sessionID = "sess_parent"
	_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch_orphan",
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    "turn_orphan",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn_orphan",
		EpisodeID:     "ep_orphan",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch_orphan"},
		ResumeQueue:   []string{"batch_orphan"},
		ParkedAt:      now,
	}))
	markParkedResultsConsumedForTest(t, batches, sessionID, "turn_orphan")

	_, err = batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch_live",
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    "turn_live",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn_live",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch_live"},
		ResumeQueue:   []string{"batch_live"},
		ParkedAt:      now,
	}))

	outcome, err := handler.sweepSettledParkedTurns(ctx, now)
	require.NoError(t, err)
	require.True(t, outcome.Supported)
	require.Equal(t, 2, outcome.Scanned)
	require.Zero(t, outcome.Cleared)
	require.Equal(t, 1, outcome.Retained)
	require.Zero(t, outcome.Failed)

	_, orphanOK, err := batches.GetTurnSuspension(ctx, sessionID, "turn_orphan")
	require.NoError(t, err)
	require.True(t, orphanOK, "a terminal orphan record must remain until parent run-end")
	_, liveOK, err := batches.GetTurnSuspension(ctx, sessionID, "turn_live")
	require.NoError(t, err)
	require.True(t, liveOK, "a still-running obligation keeps its record")

	wakes, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           sessionID,
		TargetParentSessionID: sessionID,
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	settled := false
	for _, wake := range wakes {
		if wake.WakeReason == supervision.WakeReasonObligationSettled {
			settled = true
		}
	}
	require.True(t, settled, "the sweep must leave a durable settlement wake")

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, resumed, "the sweep must not announce a resume before the parent run executes")
}

func TestSweepSettledParkedTurnsKeepsUnconsumedChildResults(t *testing.T) {
	handler, store := newAPISupervisionBudgetTestHandler(t, "api-parked-sweep-unconsumed")
	batches := newAPISupervisionBatchStore(t)
	handler.SetSubagentBatchStore(batches)
	ctx := context.Background()
	now := time.Now().UTC()

	const sessionID = "sess_parent_unconsumed"
	_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch_unconsumed",
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    "turn_unconsumed",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn_unconsumed",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch_unconsumed"},
		ResumeQueue:   []string{"batch_unconsumed"},
		ParkedAt:      now,
	}))

	outcome, err := handler.sweepSettledParkedTurns(ctx, now)
	require.NoError(t, err)
	require.Equal(t, 1, outcome.Scanned)
	require.Zero(t, outcome.Cleared,
		"settled child results must stay parked until the parent consumes them")

	record, ok, err := batches.GetTurnSuspension(ctx, sessionID, "turn_unconsumed")
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, record.ResultsConsumed)

	wakes, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           sessionID,
		TargetParentSessionID: sessionID,
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	settled := false
	for _, wake := range wakes {
		if wake.WakeReason == supervision.WakeReasonObligationSettled {
			settled = true
		}
	}
	require.True(t, settled, "the unconsumed record must leave a retry wake")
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
	cas, ok := store.(subagentbatch.TurnResultsConsumptionCASStore)
	require.True(t, ok)
	matched, err := cas.MarkTurnResultsConsumedIfMatch(
		ctx,
		sessionID,
		turnID,
		record.EpisodeID,
		record.ParkedAt,
		record.SettlementEpoch,
	)
	require.NoError(t, err)
	require.True(t, matched)
}
