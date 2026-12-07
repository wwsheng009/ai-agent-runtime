package commands

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestSweepSettledParkedTurnsRetainsOrphanAndResumes verifies the third-layer
// recovery boundary: a settled orphan gets a durable wake and a delivery
// attempt, but the sweep itself does not clear the suspension or announce
// turn.resumed. The parent run-end path owns that final transition.
func TestSweepSettledParkedTurnsRetainsOrphanAndResumes(t *testing.T) {
	host, store, deliveries := newResumeDispatcherTestHost(t, "aicli-parked-sweep")
	ctx := context.Background()
	attachSettledTurnWakeFixture(t, host, store, "parked-sweep-batches")

	const sessionID = "root-session"
	now := time.Now().UTC()
	// 清扫的 turn.resumed 必须先落 EventStore 带上 seq（ProducerPersistedEvent
	// 的落盘判定），否则审计只进实时流；夹具补上生产同款的 EventStore 绑定。
	eventStore, ok := host.RuntimeStore.(runtimechat.EventStore)
	require.True(t, ok, "the fixture runtime store must implement EventStore")
	host.EventStore = eventStore
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: sessionID,
		Status:    runtimechat.SessionIdle,
		UpdatedAt: now,
	}))

	var mu sync.Mutex
	var resumed []runtimeevents.Event
	host.EventBus.Subscribe(runtimeevents.EventTurnResumed, func(event runtimeevents.Event) {
		mu.Lock()
		defer mu.Unlock()
		resumed = append(resumed, event)
	})

	_, err := host.SubagentBatches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-orphan",
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    "turn-orphan",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-orphan",
		EpisodeID:     "ep-orphan",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch-orphan", "task-1"},
		ResumeQueue:   []string{"batch-orphan"},
		ParkedAt:      now,
	}))
	markParkedResultsConsumedForTest(t, host.SubagentBatches, sessionID, "turn-orphan")

	_, err = host.SubagentBatches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-live",
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    "turn-live",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-live",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch-live"},
		ResumeQueue:   []string{"batch-live"},
		ParkedAt:      now,
	}))

	// 真实链路里批次终态投影会先落一条 lifecycle 通知；唤醒投递要求 digest 有
	// 内容（digestDeliverable），没有这条通知时 drain 会把它按"空转 turn"释放。
	_, err = supervision.ProjectLifecycle(ctx, store, host.supervisionWake.Wakes, supervision.LifecycleProjection{
		RootScopeID:           sessionID,
		TargetParentSessionID: sessionID,
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "batch-orphan",
		SubjectVersion:        1,
		EventType:             "subagent.batch.completed",
		Severity:              supervision.SeverityInfo,
		SupervisionState:      supervision.SupervisionTerminated,
		Reason:                "subagent batch batch-orphan finished with status completed",
		RecommendedAction:     string(supervision.ActionClose),
		AllowedActions:        []string{string(supervision.ActionInspect)},
		ResolutionState:       supervision.ResolutionClosed,
	})
	require.NoError(t, err)

	outcome, err := host.sweepSettledParkedTurns(ctx, now)
	require.NoError(t, err)
	require.True(t, outcome.Supported, "durable batch store must report supported")
	require.Equal(t, 2, outcome.Scanned)
	require.Zero(t, outcome.Cleared)
	require.Equal(t, 1, outcome.Retained)
	require.Zero(t, outcome.Failed)

	_, orphanOK, err := host.SubagentBatches.GetTurnSuspension(ctx, sessionID, "turn-orphan")
	require.NoError(t, err)
	require.True(t, orphanOK, "a terminal orphan record must remain until parent run-end")
	_, liveOK, err := host.SubagentBatches.GetTurnSuspension(ctx, sessionID, "turn-live")
	require.NoError(t, err)
	require.True(t, liveOK, "a still-running obligation keeps its record")

	pendingWakes, pendingErr := store.ListWakePending(ctx, supervision.WakeFilter{RootScopeID: sessionID, UnclaimedOnly: true})
	t.Logf("after sweep: deliveries=%d pending_wakes=%d err=%v", deliveries.count(), len(pendingWakes), pendingErr)

	deliveries.wait(t, 3*time.Second)
	require.Equal(t, 1, deliveries.count(), "the sweep must wake the runnable parent exactly once")

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, resumed, "the sweep must not announce a resume before the parent run executes")
}

func TestSweepSettledParkedTurnsKeepsUnconsumedChildResults(t *testing.T) {
	host, store, _ := newResumeDispatcherTestHost(t, "aicli-parked-sweep-unconsumed")
	ctx := context.Background()
	attachSettledTurnWakeFixture(t, host, store, "parked-sweep-unconsumed-batches")

	const sessionID = "root-session-unconsumed"
	now := time.Now().UTC()
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: sessionID,
		Status:    runtimechat.SessionIdle,
		UpdatedAt: now,
	}))
	_, err := host.SubagentBatches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-unconsumed",
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    "turn-unconsumed",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-unconsumed",
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch-unconsumed"},
		ResumeQueue:   []string{"batch-unconsumed"},
		ParkedAt:      now,
	}))

	outcome, err := host.sweepSettledParkedTurns(ctx, now)
	require.NoError(t, err)
	require.Equal(t, 1, outcome.Scanned)
	require.Zero(t, outcome.Cleared,
		"settled child results must stay parked until the parent consumes them")

	record, ok, err := host.SubagentBatches.GetTurnSuspension(ctx, sessionID, "turn-unconsumed")
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, record.ResultsConsumed)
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
		record.SettlementEpoch,
	)
	require.NoError(t, err)
	require.True(t, matched)
}
