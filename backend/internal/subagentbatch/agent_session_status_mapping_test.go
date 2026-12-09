package subagentbatch

import "testing"

// TestExecutionStatusForAgentSessionEventIsSingleMapping pins that both hosts
// derive an agent-session obligation state from the same event mapping, so a
// completed child can never be "running" on one host and "succeeded" on another.
func TestExecutionStatusForAgentSessionEventIsSingleMapping(t *testing.T) {
	cases := map[string]ExecutionStatus{
		"agent_completed":   ExecutionSucceeded,
		"agent_failed":      ExecutionFailed,
		"agent_interrupted": ExecutionCanceled,
		"agent_running":     ExecutionRunning,
		" AGENT_FAILED ":    ExecutionFailed,
		"unknown-event":     "",
		"":                  "",
	}
	for event, want := range cases {
		if got := ExecutionStatusForAgentSessionEvent(event); got != want {
			t.Fatalf("event %q = %q, want %q", event, got, want)
		}
	}
}

func TestObligationErrorClassForExecution(t *testing.T) {
	cases := []struct {
		status ExecutionStatus
		kind   ExecutionKind
		want   string
	}{
		{ExecutionFailed, ExecutionKindAgentSession, "agent_failed"},
		{ExecutionCanceled, ExecutionKindAgentSession, "agent_interrupted"},
		{ExecutionFailed, ExecutionKindBatch, "failed"},
		{ExecutionCanceled, ExecutionKindBatch, "canceled"},
		{ExecutionSucceeded, ExecutionKindAgentSession, ""},
		{ExecutionRunning, ExecutionKindAgentSession, ""},
	}
	for _, tc := range cases {
		if got := ObligationErrorClassForExecution(tc.status, tc.kind); got != tc.want {
			t.Fatalf("%s/%s = %q, want %q", tc.status, tc.kind, got, tc.want)
		}
	}
}
