package agentmailbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSQLiteStoreCreatesMissingParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions", "runtime", "agent_mailbox", "default.sqlite")

	store, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatalf("open store in missing parent directory: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatalf("mailbox parent directory was not created: %v", err)
	}
}

func TestSQLiteStoreDurableIdempotencyAndCursor(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "mailbox.sqlite")

	store, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	first := testMessage("m1", "s1", "t1", KindTerminal, StatusCompleted)
	stored, inserted, err := store.Append(ctx, first)
	if err != nil || !inserted || stored.Seq != 1 {
		t.Fatalf("append first = (%+v, %v, %v)", stored, inserted, err)
	}
	duplicate, inserted, err := store.Append(ctx, first)
	if err != nil || inserted || duplicate.Seq != 1 {
		t.Fatalf("duplicate append = (%+v, %v, %v)", duplicate, inserted, err)
	}
	conflict := first
	conflict.Summary = "different"
	if _, _, err := store.Append(ctx, conflict); !errors.Is(err, ErrMessageConflict) {
		t.Fatalf("conflict error = %v, want %v", err, ErrMessageConflict)
	}
	second := testMessage("m2", "s1", "t2", KindTerminal, StatusFailed)
	if _, _, err := store.Append(ctx, second); err != nil {
		t.Fatalf("append second: %v", err)
	}
	if err := store.Ack(ctx, "s1", ConsumerParent, 1); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()
	page, err := reopened.ReadAfter(ctx, "s1", ConsumerParent, 1, 10)
	if err != nil || len(page) != 1 || page[0].MessageID != "m2" {
		t.Fatalf("reopened page = (%+v, %v)", page, err)
	}
	cursor, err := reopened.Cursor(ctx, "s1", ConsumerParent)
	if err != nil || cursor != 1 {
		t.Fatalf("reopened cursor = (%d, %v), want 1", cursor, err)
	}
	high, err := reopened.HighWater(ctx, "s1")
	if err != nil || high != 2 {
		t.Fatalf("reopened high water = (%d, %v), want 2", high, err)
	}
	if err := reopened.Ack(ctx, "s1", ConsumerParent, 99); !errors.Is(err, ErrAckBeyondHighMark) {
		t.Fatalf("ack beyond high water = %v, want %v", err, ErrAckBeyondHighMark)
	}
}

func TestSQLiteStoreProgressCoalescesWithMonotonicHighWater(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	first := testMessage("p1", "s1", "t1", KindProgress, StatusRunning)
	second := testMessage("p2", "s1", "t1", KindProgress, StatusRunning)
	first.Summary = "step 1"
	second.Summary = "step 2"
	if stored, _, err := store.Append(ctx, first); err != nil || stored.Seq != 1 {
		t.Fatalf("append first progress = (%+v, %v)", stored, err)
	}
	if stored, _, err := store.Append(ctx, second); err != nil || stored.Seq != 2 {
		t.Fatalf("append second progress = (%+v, %v)", stored, err)
	}
	messages, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 10)
	if err != nil || len(messages) != 1 || messages[0].MessageID != "p2" || messages[0].Seq != 2 {
		t.Fatalf("coalesced progress = (%+v, %v)", messages, err)
	}
	terminal := testMessage("done", "s1", "t1", KindTerminal, StatusCompleted)
	if stored, _, err := store.Append(ctx, terminal); err != nil || stored.Seq != 3 {
		t.Fatalf("terminal after coalesce = (%+v, %v)", stored, err)
	}
	high, err := store.HighWater(ctx, "s1")
	if err != nil || high != 3 {
		t.Fatalf("high water = (%d, %v), want 3", high, err)
	}
}

func TestSQLiteStoreRepairsStaleHighWaterFromMessageLedger(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	for index := 1; index <= 4; index++ {
		msg := testMessage(fmt.Sprintf("m%d", index), "s1", fmt.Sprintf("t%d", index), KindTerminal, StatusCompleted)
		if stored, _, err := store.Append(ctx, msg); err != nil || stored.Seq != int64(index) {
			t.Fatalf("append %d = (%+v, %v)", index, stored, err)
		}
	}
	// Reproduce the live shape: rows through seq 4 are durable, but the
	// high-water row regressed to 2.
	if _, err := store.db.ExecContext(ctx, `
UPDATE agent_mailbox_high_water SET high_water = 2 WHERE parent_session_id = 's1'
`); err != nil {
		t.Fatalf("regress high water: %v", err)
	}
	high, err := store.HighWater(ctx, "s1")
	if err != nil || high != 4 {
		t.Fatalf("high water after regression = (%d, %v), want 4", high, err)
	}
	if err := store.Ack(ctx, "s1", ConsumerParent, 4); err != nil {
		t.Fatalf("ack durable seq 4: %v", err)
	}
	next := testMessage("m5", "s1", "t5", KindTerminal, StatusCompleted)
	stored, _, err := store.Append(ctx, next)
	if err != nil || stored.Seq != 5 {
		t.Fatalf("append after stale high water = (%+v, %v), want seq 5", stored, err)
	}
	high, err = store.HighWater(ctx, "s1")
	if err != nil || high != 5 {
		t.Fatalf("high water after append = (%d, %v), want 5", high, err)
	}
}

func TestSQLiteStoreGenericOutboxPublishesIdempotently(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	outbox := NewStoreOutbox(store)
	if outbox == nil {
		t.Fatal("sqlite store must expose a generic outbox")
	}
	msg := testMessage("m1", "s1", "t1", KindTerminal, StatusCompleted)
	if err := EnqueueOrAppend(ctx, store, msg); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := EnqueueOrAppend(ctx, store, msg); err != nil {
		t.Fatalf("enqueue duplicate: %v", err)
	}
	relay := &Relay{Outbox: outbox, Mailbox: store}
	result, err := relay.RunOnce(ctx)
	if err != nil || result.Published != 1 {
		t.Fatalf("relay result = (%+v, %v)", result, err)
	}
	messages, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 10)
	if err != nil || len(messages) != 1 || messages[0].MessageID != "m1" {
		t.Fatalf("published messages = (%+v, %v)", messages, err)
	}
	result, err = relay.RunOnce(ctx)
	if err != nil || result.Published != 0 {
		t.Fatalf("second relay result = (%+v, %v)", result, err)
	}
}

func TestSQLiteStoreTaskScopedReadIgnoresUnrelatedHistory(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	for index := 0; index < 5; index++ {
		msg := testMessage("other-"+itoaTest(index), "s1", "other-"+itoaTest(index), KindTerminal, StatusCompleted)
		if _, _, err := store.Append(ctx, msg); err != nil {
			t.Fatalf("append unrelated: %v", err)
		}
	}
	target := testMessage("target", "s1", "task-a", KindTerminal, StatusCompleted)
	stored, _, err := store.Append(ctx, target)
	if err != nil {
		t.Fatalf("append target: %v", err)
	}
	messages, err := store.ReadTaskMessages(ctx, "s1", []string{"task-a"}, 10)
	if err != nil || len(messages) != 1 || messages[0].MessageID != stored.MessageID {
		t.Fatalf("task scoped read = (%+v, %v)", messages, err)
	}
}

func itoaTest(value int) string {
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
