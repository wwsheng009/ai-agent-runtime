package agentstatus

import (
	"testing"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// TestApplyRuntimeStateCarriesExecutionStatus pins that the projection exposes
// the normalized execution status alongside the raw runtime status, so readers
// never re-parse the wire string.
func TestApplyRuntimeStateCarriesExecutionStatus(t *testing.T) {
	cases := map[runtimechat.SessionStatus]string{
		runtimechat.SessionRunning:         "running",
		runtimechat.SessionWaitingApproval: "running",
		runtimechat.SessionWaitingInput:    "running",
		runtimechat.SessionRewinding:       "running",
		runtimechat.SessionIdle:            "pending",
		runtimechat.SessionStopped:         "canceled",
		"unknown":                          "",
	}
	for status, want := range cases {
		result := &toolbroker.AgentStatusResult{ExecutionStatus: "succeeded"}
		ApplyRuntimeState(result, runtimechat.RuntimeStateSummary{Status: status})
		if result.Status != string(status) {
			t.Fatalf("raw runtime status %q, want %q", result.Status, status)
		}
		if result.ExecutionStatus != want {
			t.Fatalf("runtime %q -> execution %q, want %q", status, result.ExecutionStatus, want)
		}
	}
}
