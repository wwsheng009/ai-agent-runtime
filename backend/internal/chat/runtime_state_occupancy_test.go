package chat

import "testing"

func TestRuntimeStateExecutionOccupiesSlot(t *testing.T) {
	cases := []struct {
		name    string
		state   *RuntimeState
		active  bool
		known   bool
		comment string
	}{
		{name: "nil", state: nil, active: false, known: false},
		{name: "fresh idle", state: &RuntimeState{Status: SessionIdle}, active: false, known: false},
		{name: "idle finalized", state: &RuntimeState{Status: SessionIdle, TurnPhase: ParentTurnPhaseFinalized}, active: false, known: true},
		{name: "idle canceled", state: &RuntimeState{Status: SessionIdle, TurnPhase: ParentTurnPhaseCanceled}, active: false, known: true},
		{name: "idle attention", state: &RuntimeState{Status: SessionIdle, TurnPhase: ParentTurnPhaseAttention}, active: false, known: true},
		{name: "waiting turn", state: &RuntimeState{Status: SessionIdle, TurnPhase: ParentTurnPhaseWaiting}, active: true, known: true},
		{name: "running", state: &RuntimeState{Status: SessionRunning}, active: true, known: true},
		{name: "waiting approval", state: &RuntimeState{Status: SessionWaitingApproval}, active: true, known: true},
		{name: "waiting input", state: &RuntimeState{Status: SessionWaitingInput}, active: true, known: true},
		{name: "active job", state: &RuntimeState{Status: SessionIdle, ActiveJobIDs: []string{"job-1"}}, active: true, known: true},
		{name: "stopped", state: &RuntimeState{Status: SessionStopped}, active: false, known: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			active, known := tc.state.ExecutionOccupiesSlot()
			if active != tc.active || known != tc.known {
				t.Fatalf("ExecutionOccupiesSlot()=(%t,%t), want (%t,%t)", active, known, tc.active, tc.known)
			}
		})
	}
}
