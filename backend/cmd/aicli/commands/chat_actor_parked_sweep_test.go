package commands

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestSweepSettledParkedTurnsRetainsOrphanAndResumes verifies the third-layer
// recovery boundary: a settled orphan gets a durable wake and a delivery
// attempt, but the sweep itself does not clear the suspension or announce
// turn.resumed. The parent run-end path owns that final transition.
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
