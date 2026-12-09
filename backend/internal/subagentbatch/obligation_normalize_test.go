package subagentbatch

import "testing"

// TestNormalizeObligationViewDerivesTerminalFromState pins that a detail
// resolver cannot hand back a State/Terminal pair that disagrees: normalization
// recomputes Terminal from the shared execution mapping.
func TestNormalizeObligationViewDerivesTerminalFromState(t *testing.T) {
	cases := []struct {
		state ObligationState
	}{
		{ObligationPending}, {ObligationRunning}, {ObligationSucceeded},
		{ObligationFailed}, {ObligationCanceled}, {ObligationTimedOut},
		{ObligationOrphaned}, {ObligationUnknown},
	}
	for _, tc := range cases {
		// Deliberately pass the wrong Terminal value to prove it is recomputed.
		view := normalizeObligationView(ObligationView{ID: "x", Kind: ObligationKindBatch, State: tc.state, Terminal: !ExecutionTerminal(ExecutionStatusFromObligationState(tc.state))})
		if err := ValidateObligationView(view); err != nil {
			t.Fatalf("state %q normalized to inconsistent view: %v", tc.state, err)
		}
	}
}
