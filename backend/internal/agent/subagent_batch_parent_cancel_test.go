package agent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// A parent cancel records intent for exactly that turn. A running row without
// a local worker is not proof that execution has stopped.
func TestCancelOwnedForParentConvergesOnlyThatTurn(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	c := NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{
		Store: store,
		TerminalSink: func(context.Context, BatchTerminalNotification) BatchTerminalDelivery {
			return BatchTerminalDelivery{Status: BatchTerminalDeliveryPersisted}
		},
	})
	c.executor = &fakeExecutor{results: []SubagentResult{{ID: "t1", Success: true, Summary: "ok"}}}

	seed := func(batchID, sessionID, turnID string) {
		created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
			BatchID:         batchID,
			RootScopeID:     sessionID,
			ParentSessionID: sessionID,
			ParentTurnID:    turnID,
			ExecutionMode:   subagentbatch.ExecutionModeBackground,
			Status:          subagentbatch.BatchRunning,
			TaskCount:       1,
			CreatedAt:       time.Now().UTC(),
			UpdatedAt:       time.Now().UTC(),
			Version:         1,
		}, nil)
		require.NoError(t, err)
		require.True(t, created)
	}
	seed("batch-cancel-target", "sess-cancel", "turn-cancel")
	seed("batch-keep-other-turn", "sess-cancel", "turn-keep")
	seed("batch-keep-other-session", "sess-other", "turn-cancel")

	canceled, err := c.CancelOwnedForParent(ctx, "sess-cancel", "turn-cancel", "parent canceled by user")
	require.NoError(t, err)
	require.Equal(t, 1, canceled)

	target, err := store.GetBatch(ctx, "batch-cancel-target")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchRunning, target.Status)
	require.NotNil(t, target.CancelRequestedAt)
	require.Nil(t, target.FinishedAt)
	require.Equal(t, "parent canceled by user", target.CancelReason)

	otherTurn, err := store.GetBatch(ctx, "batch-keep-other-turn")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchRunning, otherTurn.Status)
	require.Nil(t, otherTurn.CancelRequestedAt)

	otherSession, err := store.GetBatch(ctx, "batch-keep-other-session")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchRunning, otherSession.Status)
	require.Nil(t, otherSession.CancelRequestedAt)

	// Idempotent: a second request neither claims exit nor replaces the reason.
	again, err := c.CancelOwnedForParent(ctx, "sess-cancel", "turn-cancel", "second request")
	require.NoError(t, err)
	require.Zero(t, again)
	target, err = store.GetBatch(ctx, "batch-cancel-target")
	require.NoError(t, err)
	require.Equal(t, "parent canceled by user", target.CancelReason)
}
