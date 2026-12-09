package supervision

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestChildCompletionClassificationIsShared pins U4 item "delete callers'
// direct closed/stopped/done/terminated checks": the child-status word list
// exists once, and both the lifecycle projection and the execution-run
// finalizer derive their outcome from it, so they cannot disagree.
func TestChildCompletionClassificationIsShared(t *testing.T) {
	cases := []struct {
		status string
		class  subagentbatch.ChildCompletionClass
		run    string
	}{
		{"completed", subagentbatch.ChildCompletionSucceeded, RunStatusSucceeded},
		{"succeeded", subagentbatch.ChildCompletionSucceeded, RunStatusSucceeded},
		{"idle", subagentbatch.ChildCompletionSucceeded, RunStatusSucceeded},
		{"failed", subagentbatch.ChildCompletionFailed, RunStatusFailed},
		{"error", subagentbatch.ChildCompletionFailed, RunStatusFailed},
		{"stopped", subagentbatch.ChildCompletionCanceled, RunStatusCanceled},
		{"interrupted", subagentbatch.ChildCompletionCanceled, RunStatusCanceled},
		{"canceled", subagentbatch.ChildCompletionCanceled, RunStatusCanceled},
		{"cancelled", subagentbatch.ChildCompletionCanceled, RunStatusCanceled},
	}
	for _, tc := range cases {
		if got := subagentbatch.ClassifyChildCompletion(tc.status); got != tc.class {
			t.Fatalf("ClassifyChildCompletion(%q) = %q, want %q", tc.status, got, tc.class)
		}
		if got := childRunTerminalStatus(tc.status); got != tc.run {
			t.Fatalf("childRunTerminalStatus(%q) = %q, want %q", tc.status, got, tc.run)
		}
	}
}

// TestProjectAgentCompletionAndRunFinalizerAgree proves the two former
// hand-written switches now produce the same outcome for the same child status:
// failed->failed, stopped/interrupted->canceled, everything else->succeeded.
func TestProjectAgentCompletionAndRunFinalizerAgree(t *testing.T) {
	for _, status := range []string{"failed", "error", "stopped", "interrupted", "canceled", "completed", "idle", "succeeded"} {
		class := subagentbatch.ClassifyChildCompletion(status)
		runStatus := childRunTerminalStatus(status)
		agree := (class == subagentbatch.ChildCompletionFailed && runStatus == RunStatusFailed) ||
			(class == subagentbatch.ChildCompletionCanceled && runStatus == RunStatusCanceled) ||
			(class == subagentbatch.ChildCompletionSucceeded && runStatus == RunStatusSucceeded)
		if !agree {
			t.Fatalf("status %q: class=%q run=%q disagree", status, class, runStatus)
		}
	}
}
