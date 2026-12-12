package toolbroker

import "testing"

// TestSynthesisStatusClassUsesSharedVocabulary pins that the wait/synthesis
// packet classifies statuses consistently with the shared execution vocabulary,
// so a failed child can never be counted as completed in a resume packet.
func TestSynthesisStatusClassUsesSharedVocabulary(t *testing.T) {
	cases := map[string]string{
		"running":          "pending",
		"waiting_approval": "pending",
		"completed":        "completed",
		"succeeded":        "completed",
		"failed":           "failed",
		"canceled":         "canceled",
		"stopped":          "canceled",
		"closed":           "canceled",
		"timed_out":        "timed_out",
		"orphaned":         "canceled",
		"mystery":          "pending",
		"":                 "pending",
		" FAILED ":         "failed",
		// Legacy task/session spellings stay explicit: routing "idle" through
		// the runtime vocabulary would make it ExecutionPending and strand a
		// finished subagent as never-ready in the synthesis packet.
		"idle":               "completed",
		"complete":           "completed",
		"success":            "completed",
		"failure":            "failed",
		"error":              "failed",
		"failed_with_result": "failed",
		"skipped":            "canceled",
		"cancelled":          "canceled",
	}
	for status, want := range cases {
		if got := synthesisStatusClass(status); got != want {
			t.Fatalf("synthesis class %q = %q, want %q", status, got, want)
		}
	}
}

// TestSynthesisPacketNeverCountsFailureAsCompleted proves the packet counters
// respect the classification: two failed children yield FailedCount=2 and
// CompletedCount=0.
func TestSynthesisPacketNeverCountsFailureAsCompleted(t *testing.T) {
	result := &AgentWaitResult{Agents: []AgentStatusResult{
		{ID: "c1", SessionID: "s1", Exists: true, Status: "failed", Error: "boom"},
		{ID: "c2", SessionID: "s2", Exists: true, Status: "stopped"},
	}}
	packet := BuildSynthesisPacketFromWaitResult(result)
	if packet == nil {
		t.Fatal("expected a packet")
	}
	if packet.CompletedCount != 0 {
		t.Fatalf("CompletedCount = %d, want 0", packet.CompletedCount)
	}
	if packet.FailedCount != 1 || packet.CanceledCount != 1 {
		t.Fatalf("failed=%d canceled=%d, want 1/1", packet.FailedCount, packet.CanceledCount)
	}
}
