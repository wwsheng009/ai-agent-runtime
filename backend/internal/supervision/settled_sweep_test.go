package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestSweepParkedTurnRecordsUsesProjection(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "sweep-projection")
	now := time.Now().UTC().Truncate(time.Millisecond)
	park := func(sessionID, turnID, episodeID string) {
		require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			SessionID: sessionID, TurnID: turnID, EpisodeID: episodeID,
			RootScopeID: sessionID, ObligationIDs: []string{"batch-" + turnID},
			ParkedAt: now,
		}))
	}
	park("sess-proj-sweep-a", "turn-proj-sweep-a", "ep-a")
	park("sess-proj-sweep-b", "turn-proj-sweep-b", "ep-b")

	store, ok := batches.(interface {
		subagentbatch.ParkedTurnStateStore
		MarkTurnResultsConsumedIfMatch(ctx context.Context, sessionID, turnID, episodeID string, parkedAt time.Time, settlementEpoch int) (bool, error)
	})
	require.True(t, ok)
	consumed, err := store.MarkTurnResultsConsumedIfMatch(ctx, "sess-proj-sweep-a", "turn-proj-sweep-a", "ep-a", now, 0)
	require.NoError(t, err)
	require.True(t, consumed)

	records, err := sweepParkedTurnRecords(ctx, batches)
	require.NoError(t, err)
	require.Len(t, records, 2, "the projection preserves the legacy sweep work set")

	all, err := batches.ListAllTurnSuspensions(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2, "the legacy scan still sees both suspensions")

	rearmed, err := store.MarkParkedTurnWakeReady(ctx, "sess-proj-sweep-a", "turn-proj-sweep-a")
	require.NoError(t, err)
	require.False(t, rearmed, "a consumed turn must not be re-armed by the sweep path")
	state, found, err := store.GetParkedTurnState(ctx, "sess-proj-sweep-a", "turn-proj-sweep-a")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateConsumed, state.State)
}

func TestSweepSettledParkedTurnsSchedulesOnlySettledRecords(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "settled-sweep-batches")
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
	seed("batch-settled", "sess-settled-sweep", "turn-settled-sweep", subagentbatch.BatchCompleted)
	seed("batch-running", "sess-running-sweep", "turn-running-sweep", subagentbatch.BatchRunning)

	store := newTestStore(t, "settled-sweep-supervision")
	var observed []string
	var drained []string
	outcome, err := SweepSettledParkedTurns(ctx, SettledSweepHost{
		Batches: batches,
		Observe: func(record *subagentbatch.TurnSuspension) {
			observed = append(observed, record.TurnID)
		},
		Drain: func(rootScopeID, sessionID string) {
			drained = append(drained, rootScopeID+"|"+sessionID)
		},
	})
	require.NoError(t, err)
	require.True(t, outcome.Supported)
	require.Equal(t, 2, outcome.Scanned)
	require.Equal(t, 1, outcome.WakesScheduled)
	require.Equal(t, 1, outcome.Retained)
	require.Zero(t, outcome.Failed)
	require.ElementsMatch(t, []string{"turn-settled-sweep", "turn-running-sweep"}, observed)
	require.Equal(t, []string{"sess-settled-sweep|sess-settled-sweep"}, drained)

	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)
	settledState, found, err := projection.GetParkedTurnState(ctx, "sess-settled-sweep", "turn-settled-sweep")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateWakeReady, settledState.State)
	runningState, found, err := projection.GetParkedTurnState(ctx, "sess-running-sweep", "turn-running-sweep")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateParked, runningState.State,
		"a non-terminal record must not be woken")
	for _, root := range []string{"sess-settled-sweep", "sess-running-sweep"} {
		pending, listErr := store.ListWakePending(ctx, WakeFilter{RootScopeID: root})
		require.NoError(t, listErr)
		require.Empty(t, pending, "settlement is projection-queued")
	}
}
