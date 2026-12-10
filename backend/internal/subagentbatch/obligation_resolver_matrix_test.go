package subagentbatch

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type matrixAgentResolver struct {
	terminal bool
	found    bool
}

func (r matrixAgentResolver) AgentSessionExecution(_ context.Context, id string) (ExecutionRecord, bool, error) {
	return stubTerminalExecution(ExecutionKindAgentSession, id, r.terminal, r.found)
}

type matrixTeamResolver struct {
	terminal bool
	found    bool
}

func (r matrixTeamResolver) TeamExecution(_ context.Context, id string) (ExecutionRecord, bool, error) {
	return stubTerminalExecution(ExecutionKindTeam, id, r.terminal, r.found)
}

type matrixJobResolver struct {
	terminal bool
	found    bool
}

func (r matrixJobResolver) BackgroundJobExecution(_ context.Context, id string) (ExecutionRecord, bool, error) {
	return stubTerminalExecution(ExecutionKindBackgroundJob, id, r.terminal, r.found)
}

func matrixRecord(batchIDs []string, otherIDs ...string) *TurnSuspension {
	ids := append(append([]string{}, batchIDs...), otherIDs...)
	record := &TurnSuspension{
		TurnID:        "turn-join",
		SessionID:     "sess-join",
		ObligationIDs: ids,
	}
	if len(batchIDs) > 1 {
		record.ObligationIDs = append([]string{}, batchIDs...)
	}
	return record
}

// TestJoinTurnObligationsBehaviorMatrix freezes the single obligation join
// across every kind and durable state. It is the safety net for the S7/S8
// convergence: settle/sweep, strict resume, and progress must all keep reading
// the same verdict.
func TestJoinTurnObligationsBehaviorMatrix(t *testing.T) {
	ctx := context.Background()
	store := newJoinTestStore(t, "join-matrix")
	seedJoinBatch(t, store, "batch-completed", "sess-join", BatchCompleted)
	seedJoinBatch(t, store, "batch-running", "sess-join", BatchRunning)
	seedJoinBatch(t, store, "batch-failed", "sess-join", BatchFailed)
	seedJoinBatch(t, store, "batch-canceled", "sess-join", BatchCanceled)

	terminalAgent := matrixAgentResolver{terminal: true, found: true}
	runningAgent := matrixAgentResolver{terminal: false, found: true}
	missingAgent := matrixAgentResolver{terminal: false, found: false}
	terminalTeam := matrixTeamResolver{terminal: true, found: true}
	missingTeam := matrixTeamResolver{terminal: false, found: false}
	terminalJob := matrixJobResolver{terminal: true, found: true}
	missingJob := matrixJobResolver{terminal: false, found: false}

	cases := []struct {
		name       string
		store      BatchStore
		record     *TurnSuspension
		resolvers  ObligationResolvers
		want       TurnJoinVerdict
		wantSettle bool
		wantStrict bool
	}{
		{
			name: "batch completed", store: store,
			record:     matrixRecord([]string{"batch-completed"}),
			want:       TurnJoinVerdict{Total: 1, Known: 1, Terminal: 1},
			wantSettle: true, wantStrict: true,
		},
		{
			name: "batch running", store: store,
			record: matrixRecord([]string{"batch-running"}),
			want:   TurnJoinVerdict{Total: 1, Known: 1, Pending: 1},
		},
		{
			name: "batch failed is terminal", store: store,
			record:     matrixRecord([]string{"batch-failed"}),
			want:       TurnJoinVerdict{Total: 1, Known: 1, Terminal: 1},
			wantSettle: true, wantStrict: true,
		},
		{
			name: "batch canceled is terminal", store: store,
			record:     matrixRecord([]string{"batch-canceled"}),
			want:       TurnJoinVerdict{Total: 1, Known: 1, Terminal: 1},
			wantSettle: true, wantStrict: true,
		},
		{
			name: "batch missing blocks both", store: store,
			record: matrixRecord([]string{"batch-missing"}),
			want:   TurnJoinVerdict{Total: 1, MissingBatch: 1},
		},
		{
			name: "completed plus missing batch settles but never resumes", store: store,
			record:     matrixRecord([]string{"batch-completed", "batch-missing"}),
			want:       TurnJoinVerdict{Total: 2, Known: 1, Terminal: 1, MissingBatch: 1},
			wantSettle: true, wantStrict: false,
		},
		{
			name: "agent session completed", store: store,
			record:     matrixRecord(nil, "agent_session:c1"),
			resolvers:  ObligationResolvers{AgentSessions: terminalAgent},
			want:       TurnJoinVerdict{Total: 1, Known: 1, Terminal: 1},
			wantSettle: true, wantStrict: true,
		},
		{
			name: "agent session running", store: store,
			record:    matrixRecord(nil, "agent_session:c1"),
			resolvers: ObligationResolvers{AgentSessions: runningAgent},
			want:      TurnJoinVerdict{Total: 1, Known: 1, Pending: 1},
		},
		{
			name: "agent session row missing blocks both", store: store,
			record:    matrixRecord(nil, "agent_session:c1"),
			resolvers: ObligationResolvers{AgentSessions: missingAgent},
			want:      TurnJoinVerdict{Total: 1, Unresolved: 1},
		},
		{
			name: "agent session resolver unwired blocks both", store: store,
			record: matrixRecord(nil, "agent_session:c1"),
			want:   TurnJoinVerdict{Total: 1, Unresolved: 1},
		},
		{
			name: "team completed", store: store,
			record:     matrixRecord(nil, "team:t1"),
			resolvers:  ObligationResolvers{Teams: terminalTeam},
			want:       TurnJoinVerdict{Total: 1, Known: 1, Terminal: 1},
			wantSettle: true, wantStrict: true,
		},
		{
			name: "team row missing blocks both", store: store,
			record:    matrixRecord(nil, "team:t1"),
			resolvers: ObligationResolvers{Teams: missingTeam},
			want:      TurnJoinVerdict{Total: 1, Unresolved: 1},
		},
		{
			name: "job completed", store: store,
			record:     matrixRecord(nil, "job:j1"),
			resolvers:  ObligationResolvers{BackgroundJobs: terminalJob},
			want:       TurnJoinVerdict{Total: 1, Known: 1, Terminal: 1},
			wantSettle: true, wantStrict: true,
		},
		{
			name: "job row missing blocks both", store: store,
			record:    matrixRecord(nil, "job:j1"),
			resolvers: ObligationResolvers{BackgroundJobs: missingJob},
			want:      TurnJoinVerdict{Total: 1, Unresolved: 1},
		},
		{
			name: "mixed cohort all terminal", store: store,
			record: matrixRecord([]string{"batch-completed"}, "agent_session:c1", "team:t1", "job:j1"),
			resolvers: ObligationResolvers{
				AgentSessions: terminalAgent, Teams: terminalTeam, BackgroundJobs: terminalJob,
			},
			want:       TurnJoinVerdict{Total: 4, Known: 4, Terminal: 4},
			wantSettle: true, wantStrict: true,
		},
		{
			name: "mixed cohort with one running child", store: store,
			record: matrixRecord([]string{"batch-completed"}, "agent_session:c1", "team:t1", "job:j1"),
			resolvers: ObligationResolvers{
				AgentSessions: runningAgent, Teams: terminalTeam, BackgroundJobs: terminalJob,
			},
			want: TurnJoinVerdict{Total: 4, Known: 4, Terminal: 3, Pending: 1},
		},
		{
			name:   "zero obligations never settles",
			store:  store,
			record: &TurnSuspension{TurnID: "turn-join", SessionID: "sess-join"},
			want:   TurnJoinVerdict{},
		},
		{
			name:   "nil record never settles",
			store:  store,
			record: nil,
			want:   TurnJoinVerdict{},
		},
		{
			name:   "nil store cannot read a batch",
			store:  nil,
			record: matrixRecord([]string{"batch-completed"}),
			want:   TurnJoinVerdict{Total: 1, MissingBatch: 1},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdict, err := JoinTurnObligations(ctx, tc.store, tc.record, tc.resolvers)
			require.NoError(t, err)
			require.Equal(t, tc.want, verdict)

			settled, err := TurnObligationsSettledWithResolvers(ctx, tc.store, tc.record, tc.resolvers)
			require.NoError(t, err)
			require.Equal(t, tc.wantSettle, settled, "settle/sweep reading")

			strict, err := TurnObligationsAllTerminalWithResolvers(ctx, tc.store, tc.record, tc.resolvers)
			require.NoError(t, err)
			require.Equal(t, tc.wantStrict, strict, "strict resume reading")

			progress, err := CountObligationProgressWithResolvers(ctx, tc.store, tc.record, tc.resolvers)
			require.NoError(t, err)
			require.Equal(t, tc.want.Total, progress.Total)
			require.Equal(t, tc.want.Terminal, progress.Terminal)
			require.Equal(t, tc.wantStrict, progress.AllTerminal())
		})
	}
}
