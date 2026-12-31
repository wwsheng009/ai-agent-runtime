package agentcoord

import (
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func TestParentSnapshotRenderPromptExposesOnlyMailboxMessages(t *testing.T) {
	snapshot := ParentSnapshot{
		Unread: []agentmailbox.Message{
			{
				Seq:        3,
				TaskID:     "task-1",
				ChildID:    "child-1",
				Kind:       agentmailbox.KindTerminal,
				Status:     agentmailbox.StatusFailed,
				Summary:    "provider unavailable",
				ErrorClass: "provider_error",
				Retryable:  true,
			},
		},
		Wait: WaitResult{
			Pending: []string{"task-2"},
		},
	}
	text := snapshot.RenderPrompt()
	for _, want := range []string{"[Child mailbox]", "task=task-1", "status=failed", "provider unavailable", "pending_task_ids=task-2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered mailbox missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"lease", "epoch", "attempt", "batch_id", "obligation"} {
		if strings.Contains(strings.ToLower(text), forbidden) {
			t.Fatalf("control-plane field %q leaked into model prompt:\n%s", forbidden, text)
		}
	}
	if got := snapshot.LastUnreadSeq(); got != 3 {
		t.Fatalf("LastUnreadSeq = %d, want 3", got)
	}
}

func TestParentSnapshotKeepsShellStateSeparateFromChildReports(t *testing.T) {
	snapshot := ParentSnapshot{Unread: []agentmailbox.Message{{
		Seq: 7, TaskID: "job-1", Kind: agentmailbox.KindTerminal,
		Status: agentmailbox.StatusCompleted, ErrorClass: "non_zero_exit", Summary: "command: private",
		ResultRef:  "background_job:job-1",
		ResultBody: "banner\n" + strings.Repeat("进度", 1100) + "\nFINAL: 失败",
	}}}
	text, seq := snapshot.RenderWindow()
	if seq != 7 || snapshot.Unread[0].Partial || strings.Contains(text, "banner") ||
		strings.Contains(text, "FINAL:") || strings.Contains(text, "private") || strings.Contains(text, "[Child mailbox]") {
		t.Fatalf("unexpected preview: %s", text)
	}
	for _, want := range []string{"status=completed", "error_class=non_zero_exit", "job_output job_id=job-1 offset=0", "next_offset"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in shell preview", want)
		}
	}
}
