package subagentbatch

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

type selectiveViewErrorResolver struct{ err error }

func (r selectiveViewErrorResolver) AgentSessionExecution(_ context.Context, id string) (ExecutionRecord, bool, error) {
	if id == "unreadable" {
		return ExecutionRecord{}, false, r.err
	}
	return stubTerminalExecution(ExecutionKindAgentSession, id, true, true)
}

func TestJoinObligationViewsPreservesHealthySiblingsOnReadError(t *testing.T) {
	ctx := context.Background()
	store := newJoinTestStore(t, "views-partial-read-error")
	seedJoinBatch(t, store, "healthy-batch", "parent", BatchCompleted)
	readErr := errors.New("child store unavailable")
	views, err := JoinObligationViews(ctx, store, &TurnSuspension{
		ObligationIDs: []string{"healthy-batch", AgentSessionObligationID("unreadable"), AgentSessionObligationID("healthy-child")},
	}, ObligationResolvers{AgentSessions: selectiveViewErrorResolver{err: readErr}})
	require.ErrorIs(t, err, readErr)
	require.Len(t, views, 3, "one unavailable source must not hide the other obligations")
	require.True(t, views[0].Terminal)
	require.Equal(t, ObligationUnknown, views[1].State)
	require.Equal(t, "obligation_read_failed", views[1].ErrorClass)
	require.False(t, views[1].Terminal, "read failure is not execution completion")
	require.True(t, views[2].Terminal, "resolution must continue after the failed sibling")
	verdict := VerdictFromObligationViews(views)
	require.Equal(t, 2, verdict.Terminal)
	require.Equal(t, 1, verdict.Unresolved)
	require.False(t, verdict.AllTerminal(true))
}

func TestBatchStatusObligationStateMapping(t *testing.T) {
	cases := []struct {
		status   BatchStatus
		state    ObligationState
		terminal bool
	}{
		{BatchQueued, ObligationPending, false},
		{BatchRunning, ObligationRunning, false},
		{BatchParked, ObligationRunning, false},
		{BatchPartiallyCompleted, ObligationRunning, false},
		{BatchCompleted, ObligationSucceeded, true},
		{BatchFailed, ObligationFailed, true},
		{BatchCanceled, ObligationCanceled, true},
		{BatchTimedOut, ObligationTimedOut, true},
		{BatchOrphaned, ObligationOrphaned, true},
		{BatchStatus("not-a-status"), ObligationUnknown, false},
	}
	for _, tc := range cases {
		view := ObligationView{ID: "b", Kind: ObligationKindBatch, State: BatchStatusObligationState(tc.status), Terminal: tc.status.Terminal()}
		require.Equal(t, tc.state, view.State, "status %q", tc.status)
		require.Equal(t, tc.terminal, view.Terminal, "status %q", tc.status)
		require.NoError(t, ValidateObligationView(view), "status %q", tc.status)
	}
}

func TestJoinObligationViewsCoversEveryKind(t *testing.T) {
	ctx := context.Background()
	store := newJoinTestStore(t, "views-all-kinds")
	seedJoinBatch(t, store, "batch-done", "sess-views", BatchCompleted)
	seedJoinBatch(t, store, "batch-running", "sess-views", BatchRunning)

	record := &TurnSuspension{
		TurnID:    "turn-views",
		SessionID: "sess-views",
		ObligationIDs: []string{
			"batch-done",
			"batch-running",
			"batch-missing",
			AgentSessionObligationID("child-done"),
			AgentSessionObligationID("child-running"),
			TeamObligationID("team-done"),
			BackgroundJobObligationID("job-running"),
			BackgroundJobObligationID("job-missing"),
		},
	}
	views, err := JoinObligationViews(ctx, store, record, ObligationResolvers{
		AgentSessions:  stubAgentSessionResolver{"child-done": true, "child-running": false},
		Teams:          stubTeamResolver{"team-done": true},
		BackgroundJobs: stubBackgroundJobResolver{"job-running": false},
	})
	require.NoError(t, err)
	require.Len(t, views, 8)
	for _, view := range views {
		require.NoError(t, ValidateObligationView(view), view.ID)
	}

	byID := map[string]ObligationView{}
	for _, view := range views {
		byID[view.ID] = view
	}
	require.Equal(t, ObligationSucceeded, byID["batch-done"].State)
	require.True(t, byID["batch-done"].Terminal)
	require.Equal(t, ObligationRunning, byID["batch-running"].State)
	require.Equal(t, ObligationUnknown, byID["batch-missing"].State)
	require.Equal(t, ObligationKindBatch, byID["batch-missing"].Kind)

	childDone := byID[AgentSessionObligationID("child-done")]
	require.Equal(t, ObligationKindAgentSession, childDone.Kind)
	require.True(t, childDone.Terminal)
	require.Equal(t, ObligationRunning, byID[AgentSessionObligationID("child-running")].State)

	require.True(t, byID[TeamObligationID("team-done")].Terminal)
	require.Equal(t, ObligationRunning, byID[BackgroundJobObligationID("job-running")].State)
	require.Equal(t, ObligationUnknown, byID[BackgroundJobObligationID("job-missing")].State)
}

func TestVerdictFromObligationViewsKeepsStrictSemantics(t *testing.T) {
	views := []ObligationView{
		{ID: "batch-done", Kind: ObligationKindBatch, State: ObligationSucceeded, Terminal: true},
		{ID: "batch-gone", Kind: ObligationKindBatch, State: ObligationUnknown},
		{ID: "child-running", Kind: ObligationKindAgentSession, State: ObligationRunning},
		{ID: "team-gone", Kind: ObligationKindTeam, State: ObligationUnknown},
	}
	verdict := VerdictFromObligationViews(views)
	require.Equal(t, 4, verdict.Total)
	require.Equal(t, 2, verdict.Known)
	require.Equal(t, 1, verdict.Terminal)
	require.Equal(t, 1, verdict.Pending)
	require.Equal(t, 1, verdict.MissingBatch)
	require.Equal(t, 1, verdict.Unresolved)
	require.False(t, verdict.AllTerminal(false))
	require.False(t, verdict.AllTerminal(true))
}

func TestValidateObligationViewRejectsTerminalMismatch(t *testing.T) {
	require.Error(t, ValidateObligationView(ObligationView{
		ID: "x", Kind: ObligationKindBatch, State: ObligationRunning, Terminal: true,
	}))
	require.Error(t, ValidateObligationView(ObligationView{
		ID: "x", Kind: ObligationKindBatch, State: ObligationSucceeded, Terminal: false,
	}))
}
