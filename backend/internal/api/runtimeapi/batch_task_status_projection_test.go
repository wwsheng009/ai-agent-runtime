package runtimeapi

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestAPIBatchTaskStatusResultUsesExecutionVocabulary(t *testing.T) {
	cases := []struct {
		taskStatus subagentbatch.TaskStatus
		rawStatus  string
		execution  subagentbatch.ExecutionStatus
	}{
		{subagentbatch.TaskPending, string(chat.SessionRunning), subagentbatch.ExecutionPending},
		{subagentbatch.TaskReady, string(chat.SessionRunning), subagentbatch.ExecutionPending},
		{subagentbatch.TaskRunning, string(chat.SessionRunning), subagentbatch.ExecutionRunning},
		{subagentbatch.TaskParked, string(chat.SessionRunning), subagentbatch.ExecutionRunning},
		{subagentbatch.TaskSucceeded, string(chat.SessionIdle), subagentbatch.ExecutionSucceeded},
		{subagentbatch.TaskFailed, string(chat.SessionStopped), subagentbatch.ExecutionFailed},
		{subagentbatch.TaskFailedWithResult, string(chat.SessionStopped), subagentbatch.ExecutionFailed},
		{subagentbatch.TaskCanceled, string(chat.SessionStopped), subagentbatch.ExecutionCanceled},
		{subagentbatch.TaskTimedOut, string(chat.SessionStopped), subagentbatch.ExecutionTimedOut},
		{subagentbatch.TaskSkipped, string(chat.SessionStopped), subagentbatch.ExecutionCanceled},
	}
	for _, tc := range cases {
		got := apiBatchTaskStatusResult("child", "batch", subagentbatch.SubagentTaskRecord{
			TaskID: "task", BatchID: "batch", Status: tc.taskStatus,
		})
		require.Equal(t, tc.rawStatus, got.Status, "task=%s raw status", tc.taskStatus)
		require.Equal(t, string(tc.execution), got.ExecutionStatus, "task=%s execution status", tc.taskStatus)
	}
}
