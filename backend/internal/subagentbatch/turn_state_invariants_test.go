package subagentbatch

import "testing"

// TestTurnStateInvariants summarizes the durable state-machine invariants.
// The same-epoch single-injection invariant is covered at the service layer by
// TestTurnResumeConcurrentNudge, because injection is owned by supervision.
func TestTurnStateInvariants(t *testing.T) {
	t.Run("concurrent lease has one winner", TestTurnStateTryLeaseSingleWinner)
	t.Run("unconsumed results never complete", TestTurnStateResultsNotConsumed)
	t.Run("repark invalidates the old epoch", TestTurnStateReparkEpoch)
}
