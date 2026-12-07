package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestReconcileParkedTurn(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "parked-reconcile-batches")
	now := time.Now().UTC()
	park := func(batchID, sessionID, turnID string, status subagentbatch.BatchStatus) *subagentbatch.TurnSuspension {
		_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
			BatchID:         batchID,
			RootScopeID:     sessionID,
			ParentSessionID: sessionID,
			ParentTurnID:    turnID,
			ExecutionMode:   subagentbatch.ExecutionModeBackground,
			Status:          status,
			TaskCount:       1,
			CreatedAt:       now,
			UpdatedAt:       now,
		}, nil)
		require.NoError(t, err)
		require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			TurnID:        turnID,
			EpisodeID:     "ep-" + turnID,
			SessionID:     sessionID,
			RootScopeID:   sessionID,
			ObligationIDs: []string{batchID},
			ParkedAt:      now,
		}))
		stored, found, err := batches.GetTurnSuspension(ctx, sessionID, turnID)
		require.NoError(t, err)
		require.True(t, found)
		return stored
	}
	settled := park("batch-reconcile-settled", "sess-reconcile", "turn-reconcile-settled", subagentbatch.BatchCompleted)
	running := park("batch-reconcile-running", "sess-reconcile-run", "turn-reconcile-running", subagentbatch.BatchRunning)

	var drained []string
	observed := 0
	host := SettledSweepHost{
		Batches: batches,
		Drain: func(rootScopeID, sessionID string) {
			drained = append(drained, rootScopeID+"|"+sessionID)
		},
		Observe: func(*subagentbatch.TurnSuspension) { observed++ },
	}

	scheduled, err := ReconcileParkedTurn(ctx, host, settled)
	require.NoError(t, err)
	require.True(t, scheduled)
	require.Equal(t, 1, observed)
	require.Equal(t, []string{"sess-reconcile|sess-reconcile"}, drained)

	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok, "the SQLite batch store exposes the projection")
	state, found, err := projection.GetParkedTurnState(ctx, "sess-reconcile", "turn-reconcile-settled")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateWakeReady, state.State)

	drained = nil
	observed = 0
	scheduled, err = ReconcileParkedTurn(ctx, host, running)
	require.NoError(t, err)
	require.False(t, scheduled, "a non-terminal record schedules nothing")
	require.Equal(t, 1, observed, "the cache hook still observes the durable row")
	require.Empty(t, drained, "no wake means no drain request")
	state, found, err = projection.GetParkedTurnState(ctx, "sess-reconcile-run", "turn-reconcile-running")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateParked, state.State, "a non-terminal turn stays parked")

	scheduled, err = ReconcileParkedTurn(ctx, host, nil)
	require.NoError(t, err)
	require.False(t, scheduled)
	require.Equal(t, 1, observed)
	require.Empty(t, drained)
}

func TestReconcileParkedTurnProjectionQueueSkipsWakeRow(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "parked-projection-queue-batches")
	now := time.Now().UTC()
	_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "batch-proj-queue", RootScopeID: "sess-proj-queue",
		ParentSessionID: "sess-proj-queue", ParentTurnID: "turn-proj-queue",
		ExecutionMode: subagentbatch.ExecutionModeBackground,
		Status:        subagentbatch.BatchCompleted, TaskCount: 1, CreatedAt: now, UpdatedAt: now,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-proj-queue", EpisodeID: "ep-proj-queue",
		SessionID: "sess-proj-queue", RootScopeID: "sess-proj-queue",
		ObligationIDs: []string{"batch-proj-queue"}, ParkedAt: now,
	}))
	record, found, err := batches.GetTurnSuspension(ctx, "sess-proj-queue", "turn-proj-queue")
	require.NoError(t, err)
	require.True(t, found)

	store := newTestStore(t, "parked-projection-queue-supervision")
	host := SettledSweepHost{
		Batches: batches,
		Drain:   func(string, string) {},
	}
	scheduled, err := ReconcileParkedTurn(ctx, host, record)
	require.NoError(t, err)
	require.True(t, scheduled)

	rows, err := store.ListWakePending(ctx, WakeFilter{TargetParentSessionID: "sess-proj-queue"})
	require.NoError(t, err)
	require.Empty(t, rows, "projection queue must not insert a wake_pending row")

	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)
	state, found, err := projection.GetParkedTurnState(ctx, "sess-proj-queue", "turn-proj-queue")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateWakeReady, state.State)
}

func TestReconcileParkedSession(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "reconcile-session-batches")
	now := time.Now().UTC()
	seed := func(batchID, sessionID, turnID string, status subagentbatch.BatchStatus) {
		_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
			BatchID:         batchID,
			RootScopeID:     sessionID,
			ParentSessionID: sessionID,
			ParentTurnID:    turnID,
			ExecutionMode:   subagentbatch.ExecutionModeBackground,
			Status:          status,
			TaskCount:       1,
			CreatedAt:       now,
			UpdatedAt:       now,
		}, nil)
		require.NoError(t, err)
		require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			TurnID:        turnID,
			EpisodeID:     "ep-" + turnID,
			SessionID:     sessionID,
			RootScopeID:   sessionID,
			ObligationIDs: []string{batchID},
			ParkedAt:      now,
		}))
	}
	seed("batch-session-settled", "sess-session", "turn-session-settled", subagentbatch.BatchCompleted)
	seed("batch-session-running", "sess-session", "turn-session-running", subagentbatch.BatchRunning)
	seed("batch-other-running", "sess-other", "turn-other-running", subagentbatch.BatchRunning)

	store := newTestStore(t, "reconcile-session-supervision")
	scheduled, err := ReconcileParkedSession(ctx, SettledSweepHost{
		Batches: batches,
	}, "sess-session", "root-scope")
	require.NoError(t, err)
	require.True(t, scheduled)

	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)
	settledState, found, err := projection.GetParkedTurnState(ctx, "sess-session", "turn-session-settled")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateWakeReady, settledState.State,
		"only the terminal record of this session may wake")
	runningState, found, err := projection.GetParkedTurnState(ctx, "sess-session", "turn-session-running")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateParked, runningState.State)
	pending, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-scope"})
	require.NoError(t, err)
	require.Empty(t, pending, "settlement is projection-queued, not a wake row")

	scheduled, err = ReconcileParkedSession(ctx, SettledSweepHost{
		Batches: batches,
	}, "sess-other", "root-scope")
	require.NoError(t, err)
	require.False(t, scheduled, "a session with no terminal record schedules nothing")
}

func TestReconcileParkedTurnIsIdempotent(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "parked-reconcile-idempotent")
	now := time.Now().UTC()
	_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-idem",
		RootScopeID:     "sess-idem",
		ParentSessionID: "sess-idem",
		ParentTurnID:    "turn-idem",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       1,
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-idem",
		EpisodeID:     "ep-idem",
		SessionID:     "sess-idem",
		RootScopeID:   "sess-idem",
		ObligationIDs: []string{"batch-idem"},
		ParkedAt:      now,
	}))
	record, found, err := batches.GetTurnSuspension(ctx, "sess-idem", "turn-idem")
	require.NoError(t, err)
	require.True(t, found)

	store := newTestStore(t, "parked-reconcile-idem-supervision")
	host := SettledSweepHost{Batches: batches}

	scheduled, err := ReconcileParkedTurn(ctx, host, record)
	require.NoError(t, err)
	require.True(t, scheduled)
	scheduled, err = ReconcileParkedTurn(ctx, host, record)
	require.NoError(t, err)
	require.True(t, scheduled, "coalesced re-reconcile still reports a wake")

	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)
	state, found, err := projection.GetParkedTurnState(ctx, "sess-idem", "turn-idem")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateWakeReady, state.State,
		"repeated reconciles keep one armed projection")
	pending, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "sess-idem"})
	require.NoError(t, err)
	require.Empty(t, pending)
}
