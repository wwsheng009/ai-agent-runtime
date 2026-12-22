package agentmailboxadapter

import (
	"strings"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func testBatch() subagentbatch.SubagentBatch {
	return subagentbatch.SubagentBatch{
		BatchID:         "batch-1",
		ParentSessionID: "parent",
		ParentTurnID:    "turn-1",
		UpdatedAt:       time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC),
	}
}

func testTask(status subagentbatch.TaskStatus) subagentbatch.SubagentTaskRecord {
	finished := time.Date(2026, 12, 13, 10, 1, 0, 0, time.UTC)
	return subagentbatch.SubagentTaskRecord{
		TaskID:         "task-1",
		BatchID:        "batch-1",
		ChildSessionID: "child-1",
		Role:           "reviewer",
		TaskSubject:    "review",
		Status:         status,
		Attempt:        2,
		Version:        7,
		FinishedAt:     &finished,
		UpdatedAt:      finished,
	}
}

func TestTaskReportSuccess(t *testing.T) {
	result := &subagentbatch.TaskResult{
		TaskID:      "task-1",
		Summary:     "implemented",
		Findings:    []string{"finding one", "finding two"},
		Patches:     []subagentbatch.PatchSpec{{Path: "a.go", Summary: "changed"}},
		ArtifactRef: "artifact-1",
	}
	msg, ok, err := TaskReport(testBatch(), testTask(subagentbatch.TaskSucceeded), result)
	if err != nil || !ok {
		t.Fatalf("TaskReport = (%+v, %v, %v)", msg, ok, err)
	}
	if msg.Kind != agentmailbox.KindTerminal || msg.Status != agentmailbox.StatusCompleted {
		t.Fatalf("kind/status = %s/%s", msg.Kind, msg.Status)
	}
	if msg.ParentSessionID != "parent" || msg.OriginTurnID != "turn-1" || msg.TaskID != "task-1" {
		t.Fatalf("identity = %+v", msg)
	}
	if msg.Summary != "implemented" || msg.ResultRef != "artifact-1" {
		t.Fatalf("summary/ref = %+v", msg)
	}
	for _, want := range []string{"finding one", "- finding two", "patch a.go changed"} {
		if !strings.Contains(msg.ResultBody, want) {
			t.Fatalf("result body %q missing %q", msg.ResultBody, want)
		}
	}
	if msg.Partial {
		t.Fatal("success must not be partial")
	}
}

func TestTaskReportFailedWithResult(t *testing.T) {
	result := &subagentbatch.TaskResult{
		Summary:     "partial work",
		Findings:    []string{"usable finding"},
		Error:       "verification failed",
		ArtifactRef: "artifact-2",
	}
	msg, ok, err := TaskReport(testBatch(), testTask(subagentbatch.TaskFailedWithResult), result)
	if err != nil || !ok {
		t.Fatalf("TaskReport = (%+v, %v, %v)", msg, ok, err)
	}
	if msg.Status != agentmailbox.StatusFailed || !msg.Partial {
		t.Fatalf("status/partial = %s/%v", msg.Status, msg.Partial)
	}
	if msg.ErrorClass != "task_error" {
		t.Fatalf("error class = %q, want task_error", msg.ErrorClass)
	}
	if !strings.Contains(msg.ResultBody, "usable finding") || !strings.Contains(msg.ResultBody, "error verification failed") {
		t.Fatalf("result body = %q", msg.ResultBody)
	}
}

func TestTaskReportTerminalMapping(t *testing.T) {
	cases := []struct {
		task   subagentbatch.TaskStatus
		status agentmailbox.Status
		class  string
	}{
		{subagentbatch.TaskFailed, agentmailbox.StatusFailed, "task_failed"},
		{subagentbatch.TaskFailedWithResult, agentmailbox.StatusFailed, "task_failed"},
		{subagentbatch.TaskCanceled, agentmailbox.StatusCanceled, "canceled"},
		{subagentbatch.TaskSkipped, agentmailbox.StatusCanceled, "skipped"},
		{subagentbatch.TaskTimedOut, agentmailbox.StatusTimedOut, "timed_out"},
	}
	for _, tc := range cases {
		msg, ok, err := TaskReport(testBatch(), testTask(tc.task), nil)
		if err != nil || !ok {
			t.Fatalf("%s report = (%+v, %v, %v)", tc.task, msg, ok, err)
		}
		if msg.Status != tc.status || msg.ErrorClass != tc.class {
			t.Fatalf("%s = status %s class %s", tc.task, msg.Status, msg.ErrorClass)
		}
		if strings.TrimSpace(msg.Summary) == "" {
			t.Fatalf("%s report must carry a non-empty terminal summary", tc.task)
		}
	}
}

func TestTaskReportNonTerminalIsSkipped(t *testing.T) {
	for _, status := range []subagentbatch.TaskStatus{subagentbatch.TaskPending, subagentbatch.TaskReady, subagentbatch.TaskRunning, subagentbatch.TaskParked} {
		if _, ok, err := TaskReport(testBatch(), testTask(status), nil); err != nil || ok {
			t.Fatalf("%s = ok:%v err:%v, want skipped", status, ok, err)
		}
	}
}

func TestTaskReportSuccessWithoutResultStillCarriesStatus(t *testing.T) {
	msg, ok, err := TaskReport(testBatch(), testTask(subagentbatch.TaskSucceeded), nil)
	if err != nil || !ok {
		t.Fatalf("report = (%+v, %v, %v)", msg, ok, err)
	}
	if msg.Status != agentmailbox.StatusCompleted || msg.Summary != "completed" {
		t.Fatalf("completed message = %+v", msg)
	}
}

func TestTaskReportMessageIDChangesWithAttemptAndResultVersion(t *testing.T) {
	task := testTask(subagentbatch.TaskSucceeded)
	first, ok, err := TaskReport(testBatch(), task, &subagentbatch.TaskResult{Summary: "one"})
	if err != nil || !ok {
		t.Fatalf("first report: %v %v", ok, err)
	}
	retry := task
	retry.Attempt++
	second, ok, err := TaskReport(testBatch(), retry, &subagentbatch.TaskResult{Summary: "two"})
	if err != nil || !ok {
		t.Fatalf("second report: %v %v", ok, err)
	}
	if first.MessageID == second.MessageID {
		t.Fatal("attempt/result version must produce a new idempotency key")
	}
}

func TestTaskReportRequiresParentSession(t *testing.T) {
	batch := testBatch()
	batch.ParentSessionID = ""
	if _, _, err := TaskReport(batch, testTask(subagentbatch.TaskSucceeded), nil); err == nil {
		t.Fatal("missing parent session must be rejected")
	}
}
