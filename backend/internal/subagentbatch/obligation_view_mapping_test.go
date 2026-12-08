package subagentbatch

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestObligationViewMapsBatchErrorAndTimestamps(t *testing.T) {
	ctx := context.Background()
	store := newAgentSessionTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, err := store.CreateBatch(ctx, &SubagentBatch{
		BatchID: "batch-failed-view", RootScopeID: "sess-view",
		ParentSessionID: "sess-view", ParentTurnID: "turn-view",
		ExecutionMode: ExecutionModeBackground, Status: BatchFailed,
		ErrorClass: "provider_timeout", ErrorDetail: "provider timed out",
		ResultSummaryRef: "artifact://summary", CreatedAt: now, UpdatedAt: now,
	}, nil)
	require.NoError(t, err)
	record := &TurnSuspension{
		SessionID: "sess-view", TurnID: "turn-view",
		ObligationIDs: []string{"batch-failed-view"},
	}
	views, err := JoinObligationViews(ctx, store, record, ObligationResolvers{})
	require.NoError(t, err)
	require.Len(t, views, 1)
	view := views[0]
	require.Equal(t, ObligationFailed, view.State)
	require.True(t, view.Terminal)
	require.Equal(t, "provider_timeout", view.ErrorClass)
	require.Equal(t, "provider timed out", view.Summary)
	require.False(t, view.UpdatedAt.IsZero())
}
