package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type terminalJobResolver struct{}

func (terminalJobResolver) BackgroundJobObligationView(context.Context, string) (subagentbatch.ObligationView, bool, error) {
	return stubObligationViewForTerminal(true, true)
}

func TestTurnResumeCompleteWithoutChildResults(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "complete-no-child-results")
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: "sess-no-results", TurnID: "turn-no-results", EpisodeID: "ep-no-results",
		RootScopeID: "sess-no-results", ObligationIDs: []string{"job:job-no-results"},
		ParkedAt: time.Now().UTC(),
	}))
	stateStore := store.(subagentbatch.TurnStateStore)
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		Resolvers: subagentbatch.ObligationResolvers{
			BackgroundJobs: terminalJobResolver{},
		},
	}}
	completion, err := service.Complete(ctx, "sess-no-results", "turn-no-results", 0)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusDone, completion.Status)
	require.True(t, completion.ResultsConsumed, "no result-bearing obligation is trivially consumed")
	require.False(t, completion.CompletedAt.IsZero())

	loaded, found, err := stateStore.GetTurn(ctx, "sess-no-results", "turn-no-results")
	require.NoError(t, err)
	require.True(t, found, "done rows remain for audit")
	require.Equal(t, subagentbatch.TurnStatusDone, loaded.Status)
	require.True(t, loaded.ResultsConsumed)

	// Done rows are not part of the parked work set, but Get still reads them.
	parkedRows, err := store.ListTurnSuspensions(ctx, "sess-no-results")
	require.NoError(t, err)
	require.Empty(t, parkedRows, "ListTurnSuspensions must exclude done rows")
	parked, err := stateStore.ListParkedTurns(ctx, 16)
	require.NoError(t, err)
	for _, row := range parked {
		require.NotEqual(t, "turn-no-results", row.TurnID)
	}
}
