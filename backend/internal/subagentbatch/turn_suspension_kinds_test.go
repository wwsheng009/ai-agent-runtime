package subagentbatch

import (
	"sort"
	"testing"
)

// TestExecutionIDsByKindPartitionsThroughIdentity pins that the single kind
// mapping drives every accessor, including ObligationBatchIDs.
func TestExecutionIDsByKindPartitionsThroughIdentity(t *testing.T) {
	record := &TurnSuspension{ObligationIDs: []string{
		"batch-a",
		AgentSessionObligationID("child-1"),
		TeamObligationID("team-1"),
		BackgroundJobObligationID("job-1"),
		"batch-b",
	}}

	byKind := record.ExecutionIDsByKind()
	requireEqualStrings(t, byKind[ExecutionKindBatch], []string{"batch-a", "batch-b"})
	requireEqualStrings(t, byKind[ExecutionKindAgentSession], []string{"child-1"})
	requireEqualStrings(t, byKind[ExecutionKindTeam], []string{"team-1"})
	requireEqualStrings(t, byKind[ExecutionKindBackgroundJob], []string{"job-1"})

	requireEqualStrings(t, record.ExecutionIDsOfKind(ExecutionKindTeam), []string{"team-1"})
	requireEqualStrings(t, record.ObligationBatchIDs(), []string{"batch-a", "batch-b"})
	requireEqualStrings(t, record.ObligationAgentSessionIDs(), []string{"child-1"})
	requireEqualStrings(t, record.ObligationTeamIDs(), []string{"team-1"})
	requireEqualStrings(t, record.ObligationBackgroundJobIDs(), []string{"job-1"})
}

func requireEqualStrings(t *testing.T, got, want []string) {
	t.Helper()
	gotCopy := append([]string(nil), got...)
	sort.Strings(gotCopy)
	wantCopy := append([]string(nil), want...)
	sort.Strings(wantCopy)
	if len(gotCopy) != len(wantCopy) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range gotCopy {
		if gotCopy[i] != wantCopy[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
