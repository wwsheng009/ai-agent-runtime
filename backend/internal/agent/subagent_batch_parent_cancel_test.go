package agent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestCancelOwnedForParentConvergesOnlyThatTurn pins U2: a parent cancel must
// converge every non-terminal batch of that parent turn through the single
// terminal writer, and must never touch another turn's or another session's
// batches.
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
	require.Equal(t, subagentbatch.BatchCanceled, target.Status)
	require.Equal(t, "parent canceled by user", target.CancelReason)

	otherTurn, err := store.GetBatch(ctx, "batch-keep-other-turn")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchRunning, otherTurn.Status)

	otherSession, err := store.GetBatch(ctx, "batch-keep-other-session")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchRunning, otherSession.Status)

	// Idempotent: a second cancel converges nothing new.
	again, err := c.CancelOwnedForParent(ctx, "sess-cancel", "turn-cancel", "parent canceled by user")
	require.NoError(t, err)
	require.Zero(t, again)
}
