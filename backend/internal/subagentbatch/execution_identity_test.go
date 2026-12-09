package subagentbatch

import "testing"

func TestExecutionIdentityResolvesEveryObligationKind(t *testing.T) {
	cases := []struct {
		obligation string
		kind       ExecutionKind
		recordID   string
	}{
		{"batch-123", ExecutionKindBatch, "batch-123"},
		{AgentSessionObligationID("sess-child"), ExecutionKindAgentSession, "sess-child"},
		{TeamObligationID("team-1"), ExecutionKindTeam, "team-1"},
		{BackgroundJobObligationID("job-1"), ExecutionKindBackgroundJob, "job-1"},
	}
	for _, tc := range cases {
		identity, ok := ExecutionIdentityFromObligation(tc.obligation)
		if !ok {
			t.Fatalf("%q did not resolve", tc.obligation)
		}
		if identity.Kind != tc.kind || identity.DomainRecordID != tc.recordID {
			t.Fatalf("%q = %+v, want kind=%s record=%s", tc.obligation, identity, tc.kind, tc.recordID)
		}
	}
	if _, ok := ExecutionIdentityFromObligation("   "); ok {
		t.Fatal("empty obligation must not resolve")
	}
}
