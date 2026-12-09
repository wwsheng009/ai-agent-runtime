package subagentbatch

import (
	"context"
	"testing"
)

// Re-parking a turn must never drop obligations the parent still owes: a turn
// acquires them over its lifetime (batch first, lightweight child later) and
// only ClearTurnSuspension removes the parked row.
func TestParkTurnSuspensionMergesObligations(t *testing.T) {
	ctx := context.Background()
	store := newAgentSessionTestStore(t)

	if err := store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-park", TurnID: "turn-park",
		ObligationIDs: []string{"batch-a", AgentSessionObligationID("child-1")},
		ObligationPolicies: map[string]FinalizationPolicy{
			"batch-a": FinalizationPolicyDetached,
		},
	}); err != nil {
		t.Fatalf("first park: %v", err)
	}
	// A second, partial park: the historical shape that erased obligations.
	if err := store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-park", TurnID: "turn-park",
		ObligationIDs: []string{"team-b"},
	}); err != nil {
		t.Fatalf("second park: %v", err)
	}

	want := []string{"batch-a", AgentSessionObligationID("child-1"), "team-b"}
	record, ok, err := store.GetTurnSuspension(ctx, "sess-park", "turn-park")
	if err != nil || !ok {
		t.Fatalf("read back: ok=%v err=%v", ok, err)
	}
	if len(record.ObligationIDs) != len(want) {
		t.Fatalf("obligations = %v, want %v", record.ObligationIDs, want)
	}
	for index, id := range want {
		if record.ObligationIDs[index] != id {
			t.Fatalf("obligations = %v, want %v", record.ObligationIDs, want)
		}
	}
	// "required" is the implicit default and is omitted from storage by design,
	// so the merge is verified with the non-default policy above.
	if record.ObligationPolicies["batch-a"] != FinalizationPolicyDetached {
		t.Fatalf("policies = %v, want batch-a preserved", record.ObligationPolicies)
	}

	// Re-parking the same ids stays idempotent instead of duplicating them.
	if err := store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID: "sess-park", TurnID: "turn-park", ObligationIDs: []string{"team-b"},
	}); err != nil {
		t.Fatalf("third park: %v", err)
	}
	record, _, err = store.GetTurnSuspension(ctx, "sess-park", "turn-park")
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if len(record.ObligationIDs) != len(want) {
		t.Fatalf("idempotent re-park duplicated obligations: %v", record.ObligationIDs)
	}
}
