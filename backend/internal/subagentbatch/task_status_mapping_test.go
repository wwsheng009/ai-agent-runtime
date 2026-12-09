package subagentbatch

import "testing"

func TestExecutionStatusFromTaskIsSingleMapping(t *testing.T) {
	cases := map[TaskStatus]ExecutionStatus{
		TaskPending:           ExecutionPending,
		TaskReady:             ExecutionPending,
		TaskRunning:           ExecutionRunning,
		TaskParked:            ExecutionRunning,
		TaskSucceeded:         ExecutionSucceeded,
		TaskFailed:            ExecutionFailed,
		TaskFailedWithResult:  ExecutionFailed,
		TaskCanceled:          ExecutionCanceled,
		TaskSkipped:           ExecutionCanceled,
		TaskTimedOut:          ExecutionTimedOut,
		TaskStatus("mystery"): "",
	}
	for status, want := range cases {
		if got := ExecutionStatusFromTask(status); got != want {
			t.Fatalf("task status %q = %q, want %q", status, got, want)
		}
	}
}
