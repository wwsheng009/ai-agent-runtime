package supervision

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestParkedTurnShadowClassification(t *testing.T) {
	parked := subagentbatch.ParkedTurnStateParked
	ready := subagentbatch.ParkedTurnStateWakeReady
	claimed := subagentbatch.ParkedTurnStateClaimed
	submitted := subagentbatch.ParkedTurnStateSubmitted
	consumed := subagentbatch.ParkedTurnStateConsumed

	cases := []struct {
		name            string
		legacyScheduled bool
		state           subagentbatch.ParkedTurnState
		found           bool
		want            string
	}{
		{name: "scheduled and wake ready", legacyScheduled: true, state: ready, found: true},
		{name: "scheduled and claimed", legacyScheduled: true, state: claimed, found: true},
		{name: "scheduled and submitted", legacyScheduled: true, state: submitted, found: true},
		{name: "scheduled and consumed", legacyScheduled: true, state: consumed, found: true},
		{name: "scheduled but parked", legacyScheduled: true, state: parked, found: true, want: "scheduled_but_parked"},
		{name: "scheduled but missing", legacyScheduled: true, found: false, want: "missing_projection"},
		{name: "not scheduled and parked", legacyScheduled: false, state: parked, found: true},
		{name: "not scheduled and consumed", legacyScheduled: false, state: consumed, found: true},
		{name: "not scheduled and submitted", legacyScheduled: false, state: submitted, found: true},
		{name: "armed but not scheduled", legacyScheduled: false, state: ready, found: true, want: "armed_but_not_scheduled"},
		{name: "claimed but not scheduled", legacyScheduled: false, state: claimed, found: true, want: "armed_but_not_scheduled"},
		{name: "not scheduled and missing", legacyScheduled: false, found: false, want: "missing_projection"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, parkedTurnShadowMismatch(tc.legacyScheduled, tc.state, tc.found))
		})
	}
}

func TestParkedTurnShadowCountsMismatch(t *testing.T) {
	beforeComparisons, beforeMismatches := ParkedTurnShadowStats()
	state := &subagentbatch.ParkedTurnStateRecord{State: subagentbatch.ParkedTurnStateParked}
	observeParkedTurnShadow("shadow-session", "shadow-turn", true, state, true)
	comparisons, mismatches := ParkedTurnShadowStats()
	require.Equal(t, beforeComparisons+1, comparisons)
	require.Equal(t, beforeMismatches+1, mismatches, "legacy scheduled + projection parked must count")
}
