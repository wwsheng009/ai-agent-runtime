package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestChatAgentPickerStatusCarriesExecutionID pins that the /agents picker row
// exposes the canonical execution identity, matching every other child view.
func TestChatAgentPickerStatusCarriesExecutionID(t *testing.T) {
	record := agentcontrol.AgentRecord{
		AgentID: "agent-1", SessionID: "sess-child-1", AgentPath: "/root/child",
		Status: agentcontrol.AgentStatusActive,
	}
	status := chatAgentPickerStatusFromRecord(nil, record)
	require.Equal(t, "sess-child-1", status.ExecutionID)
	require.Equal(t, "sess-child-1", status.SessionID)
}

// TestChatAgentBatchItemExecutionIdMatchesChild pins that batch task rows also
// expose an execution id consistent with localBatchTaskStatusResult.
func TestChatAgentBatchItemExecutionIdMatchesChild(t *testing.T) {
	task := subagentbatch.SubagentTaskRecord{
		TaskID: "task-1", BatchID: "batch-1", ChildSessionID: "child-1",
		Status: subagentbatch.TaskRunning,
	}
	item := chatAgentBatchItem("sess-parent", "batch-1", task)
	require.Equal(t, "child-1", item.ExecutionID)
	require.Equal(t, "sess-parent", item.ParentSessionID)
	require.Equal(t, string(runtimechat.SessionRunning), item.Status)
}

func TestParkedBatchTaskRemainsRunningInLocalSnapshot(t *testing.T) {
	got := localBatchTaskStatusResult("child", "batch", subagentbatch.SubagentTaskRecord{
		TaskID: "task", Status: subagentbatch.TaskParked,
	})
	require.Equal(t, string(runtimechat.SessionRunning), got.Status)
	require.Equal(t, string(subagentbatch.ExecutionRunning), got.ExecutionStatus)
	require.Equal(t, string(subagentbatch.TaskParked), got.CurrentTaskStatus)
}
