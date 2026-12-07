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

	projection, ok := batches.(subagentbatch.BatchStore)
	require.True(t, ok, "the SQLite batch store exposes the projection")
	state, found, err := projection.GetTurnSuspension(ctx, "sess-reconcile", "turn-reconcile-settled")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, state.Status)

	drained = nil
	observed = 0
	scheduled, err = ReconcileParkedTurn(ctx, host, running)
	require.NoError(t, err)
	require.False(t, scheduled, "a non-terminal record schedules nothing")
	require.Equal(t, 1, observed, "the cache hook still observes the durable row")
	require.Empty(t, drained, "no wake means no drain request")
	state, found, err = projection.GetTurnSuspension(ctx, "sess-reconcile-run", "turn-reconcile-running")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, state.Status, "a non-terminal turn stays parked")

	scheduled, err = ReconcileParkedTurn(ctx, host, nil)
	require.NoError(t, err)
	require.False(t, scheduled)
	require.Equal(t, 1, observed)
	require.Empty(t, drained)
}
