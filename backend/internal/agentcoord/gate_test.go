package agentcoord

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func mailboxMessage(id, task string, kind agentmailbox.Kind, status agentmailbox.Status) agentmailbox.Message {
	return agentmailbox.Message{
		MessageID:       id,
		ParentSessionID: "parent",
		OriginTurnID:    "turn-1",
		TaskID:          task,
		Kind:            kind,
		Status:          status,
		Summary:         "summary",
		CreatedAt:       time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC),
	}
}

func appendMessage(t *testing.T, store *agentmailbox.MemoryStore, msg agentmailbox.Message) agentmailbox.Message {
	t.Helper()
	stored, _, err := store.Append(context.Background(), msg)
	if err != nil {
		t.Fatalf("append message: %v", err)
	}
	return stored
}

func TestGateReadyModes(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	appendMessage(t, store, mailboxMessage("a-done", "a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	appendMessage(t, store, mailboxMessage("b-progress", "b", agentmailbox.KindProgress, agentmailbox.StatusRunning))
	gate := NewGate(store)
	gate.Now = func() time.Time { return time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC) }

	any, err := gate.Ready(ctx, "parent", WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitAny})
	if err != nil || !any.Satisfied || len(any.Messages) != 1 || len(any.Pending) != 1 {
		t.Fatalf("any = (%+v, %v)", any, err)
	}
	all, err := gate.Ready(ctx, "parent", WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitAll})
	if err != nil || all.Satisfied || len(all.Messages) != 1 {
		t.Fatalf("all before b = (%+v, %v)", all, err)
	}
	quorum, err := gate.Ready(ctx, "parent", WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitQuorum, Quorum: 2})
	if err != nil || quorum.Satisfied {
		t.Fatalf("quorum before b = (%+v, %v)", quorum, err)
	}

	appendMessage(t, store, mailboxMessage("b-done", "b", agentmailbox.KindTerminal, agentmailbox.StatusFailed))
	all, err = gate.Ready(ctx, "parent", WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitAll})
	if err != nil || !all.Satisfied || len(all.Messages) != 2 || len(all.Pending) != 0 {
		t.Fatalf("all after b = (%+v, %v)", all, err)
	}
	quorum, err = gate.Ready(ctx, "parent", WaitCondition{TaskIDs: []string{"a", "b"}, Mode: WaitQuorum, Quorum: 2})
	if err != nil || !quorum.Satisfied {
		t.Fatalf("quorum after b = (%+v, %v)", quorum, err)
	}
}

func TestGateAttentionAndTimeout(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	appendMessage(t, store, mailboxMessage("a-attention", "a", agentmailbox.KindAttention, agentmailbox.StatusNeedsAttention))
	appendMessage(t, store, mailboxMessage("b-progress", "b", agentmailbox.KindProgress, agentmailbox.StatusRunning))
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	gate := NewGate(store)
	gate.Now = func() time.Time { return now }

	result, err := gate.Ready(ctx, "parent", WaitCondition{
		TaskIDs: []string{"a", "b"}, Mode: WaitAll, Deadline: now.Add(time.Minute),
	})
	if err != nil || result.Satisfied || result.TimedOut || result.Reason != "attention_required" {
		t.Fatalf("attention result = (%+v, %v)", result, err)
	}
	if len(result.Attention) != 1 || result.Attention[0].TaskID != "a" || len(result.Pending) != 2 {
		t.Fatalf("attention payload = %+v", result)
	}

	gate.Now = func() time.Time { return now.Add(2 * time.Minute) }
	result, err = gate.Ready(ctx, "parent", WaitCondition{
		TaskIDs: []string{"a", "b"}, Mode: WaitAll, Deadline: now.Add(time.Minute),
	})
	if err != nil || result.Satisfied || !result.TimedOut || result.Reason != "timed_out" {
		t.Fatalf("timeout result = (%+v, %v)", result, err)
	}
}

func TestGateReadsMultiplePages(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	for i := 0; i < gatePageSize+10; i++ {
		msg := mailboxMessage("attention-"+itoa(i), "other-"+itoa(i), agentmailbox.KindAttention, agentmailbox.StatusNeedsAttention)
		appendMessage(t, store, msg)
	}
	appendMessage(t, store, mailboxMessage("a-done", "a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	gate := NewGate(store)
	result, err := gate.Ready(ctx, "parent", WaitCondition{TaskIDs: []string{"a"}, Mode: WaitAll})
	if err != nil || !result.Satisfied || len(result.Messages) != 1 || result.Messages[0].MessageID != "a-done" {
		t.Fatalf("paged result = (%+v, %v)", result, err)
	}
}

func TestGateHistoryBound(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	for i := 0; i < 20; i++ {
		appendMessage(t, store, mailboxMessage("attention-"+itoa(i), "other-"+itoa(i), agentmailbox.KindAttention, agentmailbox.StatusNeedsAttention))
	}
	gate := NewGate(readAfterOnlyStore{store: store})
	gate.MaxMessages = 10
	_, err := gate.Ready(ctx, "parent", WaitCondition{TaskIDs: []string{"a"}, Mode: WaitAll})
	if !errors.Is(err, ErrHistoryTooLarge) {
		t.Fatalf("history bound error = %v, want %v", err, ErrHistoryTooLarge)
	}
}

type readAfterOnlyStore struct {
	store *agentmailbox.MemoryStore
}

func (s readAfterOnlyStore) ReadAfter(ctx context.Context, parentSessionID, consumer string, afterSeq int64, limit int) ([]agentmailbox.Message, error) {
	return s.store.ReadAfter(ctx, parentSessionID, consumer, afterSeq, limit)
}

func TestTurnGateRequiresConsumedLatestTerminal(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	a := appendMessage(t, store, mailboxMessage("a-done-1", "a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	appendMessage(t, store, mailboxMessage("b-failed", "b", agentmailbox.KindTerminal, agentmailbox.StatusFailed))

	gate := NewGate(store)
	decision, err := gate.Decide(ctx, "parent", []string{"a", "b"}, a.Seq)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if decision.Finalize || decision.Reason != "unconsumed_results" ||
		len(decision.MissingResults) != 1 || decision.MissingResults[0] != "b" {
		t.Fatalf("decision before b consumed = %+v", decision)
	}

	high, err := store.HighWater(ctx, "parent")
	if err != nil {
		t.Fatalf("high water: %v", err)
	}
	decision, err = gate.Decide(ctx, "parent", []string{"a", "b"}, high)
	if err != nil || !decision.Finalize || decision.Reason != "finalized" {
		t.Fatalf("decision after all consumed = (%+v, %v)", decision, err)
	}

	// A retry produces a new terminal message with a higher seq. The old cursor
	// must not mark the new result consumed.
	appendMessage(t, store, mailboxMessage("a-done-2", "a", agentmailbox.KindTerminal, agentmailbox.StatusFailed))
	decision, err = gate.Decide(ctx, "parent", []string{"a", "b"}, high)
	if err != nil || decision.Finalize || decision.Reason != "unconsumed_results" {
		t.Fatalf("decision after retry = (%+v, %v)", decision, err)
	}
}

func TestDecideTurnAttentionPrecedesPending(t *testing.T) {
	decision := DecideTurn(TurnInput{
		RequiredTaskIDs: []string{"a", "b"},
		Terminal: []agentmailbox.Message{
			{TaskID: "a", Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted, Seq: 1, MessageID: "a"},
		},
		Attention: []agentmailbox.Message{
			{TaskID: "b", Kind: agentmailbox.KindAttention, Status: agentmailbox.StatusNeedsAttention, Seq: 2, MessageID: "b"},
		},
		ConsumedSeq: 1,
	})
	if decision.Finalize || decision.Reason != "attention_required" ||
		len(decision.Attention) != 1 || decision.Attention[0] != "b" {
		t.Fatalf("decision = %+v", decision)
	}
}

func TestWaitConditionNormalize(t *testing.T) {
	condition, err := WaitCondition{TaskIDs: []string{" b ", "a", "a"}, Mode: WaitQuorum, Quorum: 2}.Normalize()
	if err != nil || len(condition.TaskIDs) != 2 || condition.Quorum != 2 {
		t.Fatalf("normalize = (%+v, %v)", condition, err)
	}
	if _, err := (WaitCondition{TaskIDs: []string{"a"}, Mode: WaitQuorum, Quorum: 2}).Normalize(); !errors.Is(err, ErrInvalidWaitCondition) {
		t.Fatalf("invalid quorum error = %v", err)
	}
	if _, err := (WaitCondition{Mode: "unknown"}).Normalize(); !errors.Is(err, ErrInvalidWaitCondition) {
		t.Fatalf("invalid mode error = %v", err)
	}
}

func TestGateWithDurableSQLiteMailbox(t *testing.T) {
	ctx := context.Background()
	store, err := agentmailbox.OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open mailbox: %v", err)
	}
	defer store.Close()
	msg := mailboxMessage("a-done", "a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted)
	stored, _, err := store.Append(ctx, msg)
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	gate := NewGate(store)
	decision, err := gate.Decide(ctx, "parent", []string{"a"}, 0)
	if err != nil || decision.Finalize || decision.Reason != "unconsumed_results" {
		t.Fatalf("decision before ack = (%+v, %v)", decision, err)
	}
	if err := store.Ack(ctx, "parent", agentmailbox.ConsumerParent, stored.Seq); err != nil {
		t.Fatalf("ack: %v", err)
	}
	decision, err = gate.Decide(ctx, "parent", []string{"a"}, stored.Seq)
	if err != nil || !decision.Finalize || decision.Reason != "finalized" {
		t.Fatalf("decision after ack = (%+v, %v)", decision, err)
	}
}

func TestLatestMessagesByTaskKeepsTerminalAcrossLaterProgressAndAttention(t *testing.T) {
	messages := []agentmailbox.Message{
		mailboxMessageSeq("done", "a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted, 1),
		mailboxMessageSeq("late-progress", "a", agentmailbox.KindProgress, agentmailbox.StatusRunning, 2),
		mailboxMessageSeq("late-attention", "a", agentmailbox.KindAttention, agentmailbox.StatusNeedsAttention, 3),
	}
	latest := latestMessagesByTask(messages, []string{"a"})
	message, ok := latest["a"]
	if !ok || message.MessageID != "done" || message.Kind != agentmailbox.KindTerminal {
		t.Fatalf("terminal must remain authoritative after later non-terminal reports: %+v", message)
	}
}

func TestLatestMessagesByTaskDoesNotLetLateOlderGenerationWin(t *testing.T) {
	older := mailboxMessageSeq("generation-1", "a", agentmailbox.KindTerminal, agentmailbox.StatusCanceled, 3)
	older.ExecutionGeneration = 1
	newer := mailboxMessageSeq("generation-2", "a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted, 2)
	newer.ExecutionGeneration = 2
	latest := latestMessagesByTask([]agentmailbox.Message{newer, older}, []string{"a"})
	message, ok := latest["a"]
	if !ok || message.MessageID != newer.MessageID || message.ExecutionGeneration != 2 {
		t.Fatalf("late generation one must not replace generation two: %+v", message)
	}

	decision := DecideTurn(TurnInput{
		RequiredTaskIDs: []string{"a"},
		Terminal:        []agentmailbox.Message{newer, older},
		ConsumedSeq:     newer.Seq,
	})
	if !decision.Finalize || decision.Reason != "finalized" {
		t.Fatalf("generation-aware pure gate decision = %+v", decision)
	}
}

func TestTurnGateDoesNotLetOlderGenerationSatisfyNewDirectExecution(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	bindings := agentmailbox.DirectExecutionBindingStore(store)
	first := agentmailbox.DirectExecutionKey{
		ParentSessionID: "parent", OriginTurnID: "turn-1", TaskID: "child", ExecutionGeneration: 1,
	}
	second := first
	second.ExecutionGeneration = 2
	if _, err := bindings.RegisterDirectRequiredTask(ctx, first); err != nil {
		t.Fatalf("register generation 1: %v", err)
	}
	if _, err := bindings.RegisterDirectRequiredTask(ctx, second); err != nil {
		t.Fatalf("register generation 2: %v", err)
	}
	older := mailboxMessage("child-generation-1", "child", agentmailbox.KindTerminal, agentmailbox.StatusCompleted)
	older.ExecutionGeneration = 1
	storedOlder, _, err := store.Append(ctx, older)
	if err != nil {
		t.Fatalf("append generation 1: %v", err)
	}

	gate := NewGate(store)
	decision, err := gate.decide(ctx, "parent", "turn-1", []string{"child"}, storedOlder.Seq)
	if err != nil {
		t.Fatalf("decide before generation 2: %v", err)
	}
	if decision.Finalize || decision.Reason != "pending_children" || len(decision.Pending) != 1 {
		t.Fatalf("older generation must not satisfy generation 2: %+v", decision)
	}

	newer := older
	newer.MessageID = "child-generation-2"
	newer.ExecutionGeneration = 2
	storedNewer, _, err := store.Append(ctx, newer)
	if err != nil {
		t.Fatalf("append generation 2: %v", err)
	}
	decision, err = gate.decide(ctx, "parent", "turn-1", []string{"child"}, storedOlder.Seq)
	if err != nil {
		t.Fatalf("decide with unconsumed generation 2: %v", err)
	}
	if decision.Finalize || decision.Reason != "unconsumed_results" || len(decision.MissingResults) != 1 {
		t.Fatalf("generation 2 terminal must require consumption: %+v", decision)
	}
	decision, err = gate.decide(ctx, "parent", "turn-1", []string{"child"}, storedNewer.Seq)
	if err != nil || !decision.Finalize {
		t.Fatalf("generation 2 terminal after consumption = (%+v, %v)", decision, err)
	}
}

func TestParentSnapshotUsesTurnAwareStepGateGenerationFilter(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	bindings := agentmailbox.DirectExecutionBindingStore(store)
	first := agentmailbox.DirectExecutionKey{
		ParentSessionID: "parent", OriginTurnID: "turn-1", TaskID: "child", ExecutionGeneration: 1,
	}
	second := first
	second.ExecutionGeneration = 2
	if _, err := bindings.RegisterDirectRequiredTask(ctx, first); err != nil {
		t.Fatalf("register generation 1: %v", err)
	}
	if _, err := bindings.RegisterDirectRequiredTask(ctx, second); err != nil {
		t.Fatalf("register generation 2: %v", err)
	}
	older := mailboxMessage("snapshot-generation-1", "child", agentmailbox.KindTerminal, agentmailbox.StatusCompleted)
	older.ExecutionGeneration = 1
	if _, _, err := store.Append(ctx, older); err != nil {
		t.Fatalf("append generation 1: %v", err)
	}

	coordinator := NewParentCoordinator(store)
	snapshot, err := coordinator.Snapshot(ctx, "parent", "turn-1", []string{"child"}, WaitCondition{
		TaskIDs: []string{"child"}, Mode: WaitAll,
	})
	if err != nil {
		t.Fatalf("snapshot before generation 2: %v", err)
	}
	if snapshot.Wait.Satisfied || snapshot.Decision.Finalize ||
		snapshot.Decision.Reason != "pending_children" {
		t.Fatalf("older generation must not satisfy snapshot wait: %+v", snapshot)
	}

	newer := older
	newer.MessageID = "snapshot-generation-2"
	newer.ExecutionGeneration = 2
	if _, _, err := store.Append(ctx, newer); err != nil {
		t.Fatalf("append generation 2: %v", err)
	}
	snapshot, err = coordinator.Snapshot(ctx, "parent", "turn-1", []string{"child"}, WaitCondition{
		TaskIDs: []string{"child"}, Mode: WaitAll,
	})
	if err != nil {
		t.Fatalf("snapshot after generation 2: %v", err)
	}
	if !snapshot.Wait.Satisfied || len(snapshot.Wait.Messages) != 1 ||
		snapshot.Wait.Messages[0].ExecutionGeneration != 2 {
		t.Fatalf("generation 2 snapshot wait = %+v", snapshot.Wait)
	}
}

type taskScopedReadStore struct {
	*agentmailbox.MemoryStore
	readAfterCalls int
}

func (s *taskScopedReadStore) ReadAfter(ctx context.Context, parentSessionID, consumer string, afterSeq int64, limit int) ([]agentmailbox.Message, error) {
	s.readAfterCalls++
	return s.MemoryStore.ReadAfter(ctx, parentSessionID, consumer, afterSeq, limit)
}

func TestGateUsesTaskScopedReadForTurnDecision(t *testing.T) {
	ctx := context.Background()
	store := &taskScopedReadStore{MemoryStore: agentmailbox.NewMemoryStore()}
	stored := appendMessage(t, store.MemoryStore, mailboxMessage("done", "task-a", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	appendMessage(t, store.MemoryStore, mailboxMessage("unrelated", "task-z", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	gate := NewGate(store)

	decision, err := gate.Decide(ctx, "parent", []string{"task-a"}, stored.Seq)
	if err != nil || !decision.Finalize {
		t.Fatalf("decision = (%+v, %v)", decision, err)
	}
	if store.readAfterCalls != 0 {
		t.Fatalf("turn gate must use the task-scoped port, ReadAfter calls=%d", store.readAfterCalls)
	}
}

func mailboxMessageSeq(id, task string, kind agentmailbox.Kind, status agentmailbox.Status, seq int64) agentmailbox.Message {
	message := mailboxMessage(id, task, kind, status)
	message.Seq = seq
	return message
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append(digits, byte('0'+value%10))
		value /= 10
	}
	for left, right := 0, len(digits)-1; left < right; left, right = left+1, right-1 {
		digits[left], digits[right] = digits[right], digits[left]
	}
	return string(digits)
}
