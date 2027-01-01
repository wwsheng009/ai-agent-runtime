package historyguard

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJobOutputProgressMergeAndScope(t *testing.T) {
	base := RequestProgress{SessionID: "parent"}
	b := base.BindRequest("p", "m", nil)
	b.JobOutputs = JobOutputProgress{TurnID: "one", Jobs: map[string]JobOutputReceipt{
		"partial": {Offset: 5},
		"final":   {Offset: 7, TerminalStatus: "completed", ExitCode: new(7)},
	}}
	committed := base.CommitRequest(b)
	require.Empty(t, base.JobOutputs)
	require.Equal(t, committed, committed.CommitRequest(b))
	other := base.Record("p", "m")
	other.JobOutputs = JobOutputProgress{TurnID: "one", Jobs: map[string]JobOutputReceipt{
		"partial": {Offset: 9},
		"final":   {Offset: 7},
		"empty":   {TerminalStatus: "completed", ExitCode: new(0)},
	}}
	for _, p := range []RequestProgress{committed.Merge(other), other.Merge(committed)} {
		require.EqualValues(t, 9, p.JobOutputs.Jobs["partial"].Offset)
		require.Equal(t, committed.JobOutputs.Jobs["final"], p.JobOutputs.Jobs["final"])
		require.Equal(t, other.JobOutputs.Jobs["empty"], p.JobOutputs.Jobs["empty"])
	}
	require.Len(t, committed.JobOutputs.Jobs, 2)
	require.EqualValues(t, 5, committed.JobOutputs.Jobs["partial"].Offset)
	require.Empty(t, other.JobOutputs.Jobs["final"].TerminalStatus)

	window := committed.Compacted(nil)
	require.Equal(t, committed.JobOutputs, window.JobOutputs)
	require.Equal(t, window, window.CommitRequest(b))
	rewound := committed.Replaced(nil)
	require.Empty(t, rewound.Merge(committed).JobOutputs)
	require.Empty(t, committed.Merge(rewound).JobOutputs)
	next := committed.ForTurn("two").Record("p", "m")
	for _, p := range []RequestProgress{next.Merge(committed), committed.Merge(next)} {
		require.Equal(t, "two", p.JobOutputs.TurnID)
		require.Empty(t, p.JobOutputs.Jobs)
	}
}
