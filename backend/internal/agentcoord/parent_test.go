package agentcoord

import (
	"context"
	"path/filepath"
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

func TestParentCoordinatorFinalizesConsumedTerminalsWithoutChildActorsOrSessions(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			var store agentmailbox.Store = agentmailbox.NewMemoryStore()
			if backend == "sqlite" {
				durable, err := agentmailbox.OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
				if err != nil {
					t.Fatalf("open mailbox: %v", err)
				}
				t.Cleanup(func() { durable.Close() })
				store = durable
			}
			// Only dispatched bindings and mailbox reports exist: no child
			// actor, session registry or direct-terminal record is created.
			statuses := []agentmailbox.Status{
				agentmailbox.StatusCompleted, agentmailbox.StatusFailed,
				agentmailbox.StatusCanceled, agentmailbox.StatusTimedOut,
			}
			bindings := store.(agentmailbox.DirectExecutionBindingStore)
			keys := make([]agentmailbox.DirectExecutionKey, 0, len(statuses))
			required := make([]string, 0, len(statuses))
			for index := range statuses {
				key, err := bindings.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
					ParentSessionID: "parent", OriginTurnID: "turn-1",
					TaskID: "absent-child-" + itoa(index), ExecutionGeneration: int64(index%2 + 1),
				})
				if err != nil {
					t.Fatalf("register direct task: %v", err)
				}
				keys = append(keys, key)
				required = append(required, key.TaskID)
			}
			coordinator := NewParentCoordinator(store)
			coordinator.Required = store.(agentmailbox.RequiredTaskStore).ListRequiredTasks
			var consumedSeq int64
			coordinator.Consumed = func(context.Context, string, string) (int64, error) {
				return consumedSeq, nil
			}
			decision, err := coordinator.TurnDecision(ctx, "parent", "turn-1")
			if err != nil || decision.Finalize || decision.Reason != "pending_children" ||
				len(decision.Pending) != len(required) {
				t.Fatalf("dispatched tasks without terminals must remain pending: (%+v, %v)", decision, err)
			}
			var last agentmailbox.Message
			for index, key := range keys {
				message := mailboxMessage("done-"+key.TaskID, key.TaskID, agentmailbox.KindTerminal, statuses[index])
				message.ChildID, message.ExecutionGeneration = key.TaskID, key.ExecutionGeneration
				last, _, err = store.Append(ctx, message)
				if err != nil {
					t.Fatalf("append terminal: %v", err)
				}
				if index < len(keys)-1 {
					consumedSeq = last.Seq
				}
			}
			if err := coordinator.Ack(ctx, "parent", last.Seq); err != nil {
				t.Fatalf("ack delivery: %v", err)
			}
			decision, err = coordinator.TurnDecision(ctx, "parent", "turn-1")
			if err != nil || decision.Finalize || decision.Reason != "unconsumed_results" ||
				len(decision.MissingResults) != 1 || decision.MissingResults[0] != last.TaskID {
				t.Fatalf("delivery alone must not consume the last result: (%+v, %v)", decision, err)
			}
			consumedSeq = last.Seq
			for _, key := range keys {
				for _, kind := range []agentmailbox.Kind{agentmailbox.KindProgress, agentmailbox.KindAttention} {
					status := agentmailbox.StatusRunning
					if kind == agentmailbox.KindAttention {
						status = agentmailbox.StatusNeedsAttention
					}
					late := mailboxMessage("late-"+string(kind)+"-"+key.TaskID, key.TaskID, kind, status)
					late.ExecutionGeneration = key.ExecutionGeneration
					if _, _, err := store.Append(ctx, late); err != nil {
						t.Fatalf("append late report: %v", err)
					}
				}
			}
			snapshot, err := coordinator.Snapshot(ctx, "parent", "turn-1", required, WaitCondition{
				TaskIDs: required, Mode: WaitAll,
			})
			if err != nil || !snapshot.Wait.Satisfied || len(snapshot.Wait.Messages) != len(required) ||
				len(snapshot.Wait.Attention) != 0 || !snapshot.Decision.Finalize {
				t.Fatalf("consumed terminals must satisfy snapshot despite late reports: (%+v, %v)", snapshot, err)
			}
			decision, err = coordinator.TurnDecision(ctx, "parent", "turn-1")
			if err != nil || !decision.Finalize || decision.Reason != "finalized" ||
				len(decision.Pending)+len(decision.MissingResults)+len(decision.Attention) != 0 {
				t.Fatalf("consumed terminals alone must finalize: (%+v, %v)", decision, err)
			}
		})
	}
}

func TestParentCoordinatorProgressAndQuestionAreNotTerminal(t *testing.T) {
	for _, generation := range []int64{1, 2} {
		t.Run("generation-"+itoa(int(generation)), func(t *testing.T) {
			tests := []struct {
				name   string
				kind   agentmailbox.Kind
				status agentmailbox.Status
				reason string
			}{
				{name: "progress", kind: agentmailbox.KindProgress, status: agentmailbox.StatusRunning, reason: "pending_children"},
				{name: "question", kind: agentmailbox.KindAttention, status: agentmailbox.StatusNeedsAttention, reason: "attention_required"},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					ctx := context.Background()
					store := agentmailbox.NewMemoryStore()
					for current := int64(1); current <= generation; current++ {
						if _, err := store.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
							ParentSessionID: "parent", OriginTurnID: "turn-1",
							TaskID: "child", ExecutionGeneration: current,
						}); err != nil {
							t.Fatalf("register direct execution: %v", err)
						}
					}
					if generation > 1 {
						older := mailboxMessage("older-done", "child", agentmailbox.KindTerminal, agentmailbox.StatusCompleted)
						older.ExecutionGeneration = generation - 1
						appendMessage(t, store, older)
					}
					report := mailboxMessage(tt.name, "child", tt.kind, tt.status)
					report.ExecutionGeneration = generation
					if tt.kind == agentmailbox.KindAttention {
						report.ErrorClass, report.ResultRef = "input_required", "attention:question-1"
					}
					stored := appendMessage(t, store, report)
					coordinator := NewParentCoordinator(store)
					coordinator.Required = store.ListRequiredTasks
					if err := coordinator.Ack(ctx, "parent", stored.Seq); err != nil {
						t.Fatalf("ack non-terminal: %v", err)
					}
					snapshot, err := coordinator.Snapshot(ctx, "parent", "turn-1", []string{"child"}, WaitCondition{
						TaskIDs: []string{"child"}, Mode: WaitAll,
					})
					if err != nil || snapshot.Wait.Satisfied || len(snapshot.Wait.Messages) != 0 ||
						len(snapshot.Wait.Pending) != 1 || snapshot.Decision.Finalize ||
						snapshot.Decision.Reason != tt.reason {
						t.Fatalf("consumed %s must not satisfy snapshot: (%+v, %v)", tt.name, snapshot, err)
					}
					decision, err := coordinator.TurnDecision(ctx, "parent", "turn-1")
					if err != nil || decision.Finalize || decision.Reason != tt.reason ||
						len(decision.Pending) != 1 || decision.Pending[0] != "child" || len(decision.MissingResults) != 0 {
						t.Fatalf("consumed %s must not finalize turn: (%+v, %v)", tt.name, decision, err)
					}
				})
			}
		})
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
