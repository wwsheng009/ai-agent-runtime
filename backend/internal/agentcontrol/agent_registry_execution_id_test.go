package agentcontrol

import "testing"

func TestAgentRecordExecutionIDAliasesSessionID(t *testing.T) {
	record := AgentRecord{AgentID: "agent-1", SessionID: "session-1"}
	if got := record.ExecutionID(); got != "session-1" {
		t.Fatalf("execution id = %q, want session-1", got)
	}
}
