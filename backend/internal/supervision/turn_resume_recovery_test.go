package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestNudgeSessionArmsEverySettledTurn(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "nudge-session")
	now := time.Now().UTC()
	for _, spec := range []struct {
		turnID  string
		batchID string
	}{
		{"turn-a", "batch-a"},
		{"turn-b", "batch-b"},
	} {
		created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
			BatchID:         spec.batchID,
			RootScopeID:     "sess-nudge",
			ParentSessionID: "sess-nudge",
			ParentTurnID:    spec.turnID,
			ExecutionMode:   subagentbatch.ExecutionModeBackground,
			Status:          subagentbatch.BatchCompleted,
			TaskCount:       1,
			CreatedAt:       now,
			UpdatedAt:       now,
		}, nil)
		require.NoError(t, err)
		require.True(t, created)
		require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			SessionID:     "sess-nudge",
			TurnID:        spec.turnID,
			EpisodeID:     "ep-" + spec.turnID,
			RootScopeID:   "sess-nudge",
			ObligationIDs: []string{spec.batchID},
			ParkedAt:      now,
		}))
	}
	drains := 0
	host := TurnResumeHost{
		Batches: store,
		Drain:   func(string, string) { drains++ },
	}
	nudged, err := NudgeSession(ctx, host, "sess-nudge")
	require.NoError(t, err)
	require.Equal(t, 2, nudged)
	require.Equal(t, 2, drains)
}

func TestRecoverExpiredReturnsStaleClaimToWakeReady(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "nudge-recover")
	now := time.Now().UTC()
	_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-recover",
		RootScopeID:     "sess-recover",
		ParentSessionID: "sess-recover",
		ParentTurnID:    "turn-recover",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID:     "sess-recover",
		TurnID:        "turn-recover",
		EpisodeID:     "ep-recover",
		RootScopeID:   "sess-recover",
		ObligationIDs: []string{"batch-recover"},
		ParkedAt:      now,
	}))
	stateStore := store.(subagentbatch.TurnStateStore)
	record, found, err := stateStore.GetTurn(ctx, "sess-recover", "turn-recover")
	require.NoError(t, err)
	require.True(t, found)
	claimedAt := now.Add(-10 * time.Minute)
	_, won, err := stateStore.TryLeaseTurn(ctx, "sess-recover", "turn-recover", "claim-dead",
		record.Version, claimedAt, claimedAt.Add(subagentbatch.TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)

	service := TurnResumeService{Host: TurnResumeHost{Batches: store}}
	recovered, err := service.RecoverExpired(ctx, now.Add(-5*time.Minute), 10)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)

	loaded, found, err := store.GetTurnSuspension(ctx, "sess-recover", "turn-recover")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)

	recovered, err = service.RecoverExpired(ctx, now.Add(-5*time.Minute), 10)
	require.NoError(t, err)
	require.Zero(t, recovered)
}
