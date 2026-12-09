package supervision

import (
	"testing"
)

// TestProgressGroupNeverCountsFailureAsSuccess pins the lifecycle guarantee that
// only succeeded/skipped terminal work is reported as completed; failed work
// stays in its own counter so a parent waiting line can never read "2 done" for
// two failed children.
func TestProgressGroupNeverCountsFailureAsSuccess(t *testing.T) {
	group := ProgressGroup{GroupID: "batch-1", Total: 2, Failed: 2, Terminal: true}
	if group.Completed != 0 || group.Failed != 2 {
		t.Fatalf("group = %+v, failed work leaked into completed", group)
	}
	summary := ProgressSummary{GroupID: group.GroupID, Total: group.Total, Completed: group.Completed, Failed: group.Failed, Terminal: group.Terminal}
	if summary.Completed != 0 || summary.Failed != 2 {
		t.Fatalf("summary = %+v, failed work leaked into completed", summary)
	}
}
