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
