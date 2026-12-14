package agentcoord

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func TestParentSnapshotRenderPromptHasAggregateBudget(t *testing.T) {
	unread := make([]agentmailbox.Message, 0, 40)
	for index := 0; index < 40; index++ {
		unread = append(unread, agentmailbox.Message{
			MessageID:       "m-" + itoa(index),
			ParentSessionID: "parent",
			TaskID:          "task-" + itoa(index),
			Kind:            agentmailbox.KindTerminal,
			Status:          agentmailbox.StatusCompleted,
			Summary:         strings.Repeat("summary ", 200),
			ResultBody:      strings.Repeat("body ", 1000),
		})
	}
	text := (ParentSnapshot{Unread: unread}).RenderPrompt()
	if len(text) > maxParentMailboxPromptBytes+4096 {
		t.Fatalf("rendered mailbox prompt exceeds aggregate budget: %d", len(text))
	}
	if !strings.Contains(text, "mailbox prompt truncated") {
		t.Fatalf("rendered mailbox prompt omits truncation marker")
	}
}

func TestMailboxReadResultKeepsProgressVisibleWithoutSatisfyingWait(t *testing.T) {
	result := MailboxReadResult([]agentmailbox.Message{
		mailboxMessage("p-1", "task-1", agentmailbox.KindProgress, agentmailbox.StatusRunning),
	})
	if result.Satisfied || result.Reason != "progress" || len(result.Progress) != 1 {
		t.Fatalf("progress result = %+v", result)
	}
}

func TestParentCoordinatorWaitNewReturnsProgressWithoutSatisfyingGate(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	appendMessage(t, store, mailboxMessage("p-1", "task-1", agentmailbox.KindProgress, agentmailbox.StatusRunning))
	coordinator := NewParentCoordinator(store)
	waitCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	result, err := coordinator.WaitNew(waitCtx, "parent", 0, 10, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if result.Satisfied || result.TimedOut || result.Reason != "progress" || len(result.Progress) != 1 {
		t.Fatalf("progress wait = %+v", result)
	}
}

func TestParentCoordinatorSingleMailboxPath(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	a := appendMessage(t, store, mailboxMessage("a-done", "a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	appendMessage(t, store, mailboxMessage("b-attention", "b", agentmailbox.KindAttention, agentmailbox.StatusNeedsAttention))

	coordinator := NewParentCoordinator(store)
	coordinator.Now = func() time.Time { return time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC) }
	snapshot, err := coordinator.Snapshot(ctx, "parent", "turn-1", []string{"a", "b"}, WaitCondition{
		TaskIDs: []string{"a", "b"}, Mode: WaitAny,
	})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if !snapshot.Wait.Satisfied || snapshot.Decision.Finalize || snapshot.Decision.Reason != "attention_required" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if len(snapshot.Unread) != 2 || snapshot.Cursor != 0 {
		t.Fatalf("unread/cursor = %d/%d", len(snapshot.Unread), snapshot.Cursor)
	}

	if err := coordinator.Ack(ctx, "parent", a.Seq); err != nil {
		t.Fatalf("ack a: %v", err)
	}
	snapshot, err = coordinator.Snapshot(ctx, "parent", "turn-1", []string{"a", "b"}, WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitAny})
	if err != nil {
		t.Fatalf("snapshot after ack: %v", err)
	}
	if snapshot.Cursor != a.Seq || len(snapshot.Unread) != 1 || snapshot.Unread[0].TaskID != "b" {
		t.Fatalf("snapshot after ack = %+v", snapshot)
	}

	b := appendMessage(t, store, mailboxMessage("b-done", "b", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	snapshot, err = coordinator.Snapshot(ctx, "parent", "turn-1", []string{"a", "b"}, WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitAll})
	if err != nil {
		t.Fatalf("snapshot after b: %v", err)
	}
	if !snapshot.Wait.Satisfied || snapshot.Decision.Finalize || len(snapshot.Decision.MissingResults) != 1 ||
		snapshot.Decision.MissingResults[0] != "b" {
		t.Fatalf("snapshot after b = %+v", snapshot)
	}
	if err := coordinator.Ack(ctx, "parent", b.Seq); err != nil {
		t.Fatalf("ack b: %v", err)
	}
	snapshot, err = coordinator.Snapshot(ctx, "parent", "turn-1", []string{"a", "b"}, WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitAll})
	if err != nil {
		t.Fatalf("final snapshot: %v", err)
	}
	if !snapshot.Decision.Finalize || snapshot.Decision.Reason != "finalized" {
		t.Fatalf("final snapshot = %+v", snapshot)
	}
}

func TestParentCoordinatorUnreadPromptAfterSkipsDeliveredPendingPage(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	first := appendMessage(t, store, mailboxMessage("first", "task-1", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	second := appendMessage(t, store, mailboxMessage("second", "task-2", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	coordinator := NewParentCoordinator(store)

	text, seq, err := coordinator.UnreadPromptAfter(ctx, "parent", first.Seq)
	if err != nil {
		t.Fatalf("unread after first: %v", err)
	}
	if seq != second.Seq || strings.Contains(text, "task=task-1") || !strings.Contains(text, "task=task-2") {
		t.Fatalf("unread after first = seq %d text %q", seq, text)
	}
}
