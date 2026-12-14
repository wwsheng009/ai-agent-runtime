package agentmailbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMemoryStoreIdempotencyAndCursor(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()

	first := testMessage("m1", "s1", "t1", KindProgress, StatusRunning)
	stored, inserted, err := store.Append(ctx, first)
	if err != nil || !inserted || stored.Seq != 1 {
		t.Fatalf("append first = (%+v, %v, %v)", stored, inserted, err)
	}

	duplicate, inserted, err := store.Append(ctx, first)
	if err != nil || inserted || duplicate.Seq != stored.Seq {
		t.Fatalf("duplicate append = (%+v, %v, %v)", duplicate, inserted, err)
	}

	conflict := first
	conflict.Summary = "different"
	if _, _, err := store.Append(ctx, conflict); !errors.Is(err, ErrMessageConflict) {
		t.Fatalf("conflict error = %v, want %v", err, ErrMessageConflict)
	}

	for i := 0; i < 2; i++ {
		msg := testMessage("m"+string(rune('2'+i)), "s1", "t1", KindTerminal, StatusCompleted)
		msg.Seq = 0
		if _, _, err := store.Append(ctx, msg); err != nil {
			t.Fatalf("append terminal: %v", err)
		}
	}
	high, err := store.HighWater(ctx, "s1")
	if err != nil || high != 3 {
		t.Fatalf("high water = (%d, %v), want 3", high, err)
	}

	page, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 2)
	if err != nil || len(page) != 2 || page[0].Seq != 1 || page[1].Seq != 2 {
		t.Fatalf("first page = (%+v, %v)", page, err)
	}
	if err := store.Ack(ctx, "s1", ConsumerParent, 2); err != nil {
		t.Fatalf("ack: %v", err)
	}
	page, err = store.ReadAfter(ctx, "s1", ConsumerParent, 2, 10)
	if err != nil || len(page) != 1 || page[0].Seq != 3 {
		t.Fatalf("remaining page = (%+v, %v)", page, err)
	}
	cursor, err := store.Cursor(ctx, "s1", ConsumerParent)
	if err != nil || cursor != 2 {
		t.Fatalf("cursor = (%d, %v), want 2", cursor, err)
	}

	if err := store.Ack(ctx, "s1", ConsumerParent, 99); !errors.Is(err, ErrAckBeyondHighMark) {
		t.Fatalf("ack beyond high water = %v, want %v", err, ErrAckBeyondHighMark)
	}
	if err := store.Ack(ctx, "s1", ConsumerParent, 1); err != nil {
		t.Fatalf("older ack: %v", err)
	}
	cursor, _ = store.Cursor(ctx, "s1", ConsumerParent)
	if cursor != 2 {
		t.Fatalf("older ack regressed cursor to %d", cursor)
	}
}

func TestMemoryStoreIsolatesParentSessions(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	if _, _, err := store.Append(ctx, testMessage("same", "s1", "t1", KindTerminal, StatusCompleted)); err != nil {
		t.Fatalf("append s1: %v", err)
	}
	if _, _, err := store.Append(ctx, testMessage("same", "s2", "t2", KindTerminal, StatusCompleted)); err != nil {
		t.Fatalf("append s2: %v", err)
	}
	page, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 10)
	if err != nil || len(page) != 1 || page[0].ParentSessionID != "s1" {
		t.Fatalf("s1 page = (%+v, %v)", page, err)
	}
}

func TestMemoryStoreProgressCoalescesWithoutSeqReuse(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	first := testMessage("p1", "s1", "t1", KindProgress, StatusRunning)
	second := testMessage("p2", "s1", "t1", KindProgress, StatusRunning)
	first.Summary = "step 1"
	second.Summary = "step 2"
	first.CreatedAt = time.Now().UTC()
	second.CreatedAt = time.Now().UTC()
	stored, _, err := store.Append(ctx, first)
	if err != nil || stored.Seq != 1 {
		t.Fatalf("append first progress = (%+v, %v)", stored, err)
	}
	stored, _, err = store.Append(ctx, second)
	if err != nil || stored.Seq != 2 {
		t.Fatalf("append second progress = (%+v, %v)", stored, err)
	}
	messages, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 10)
	if err != nil || len(messages) != 1 || messages[0].MessageID != "p2" || messages[0].Seq != 2 {
		t.Fatalf("coalesced progress = (%+v, %v)", messages, err)
	}
	terminal := testMessage("done", "s1", "t1", KindTerminal, StatusCompleted)
	stored, _, err = store.Append(ctx, terminal)
	if err != nil || stored.Seq != 3 {
		t.Fatalf("terminal after coalesce = (%+v, %v)", stored, err)
	}
	high, err := store.HighWater(ctx, "s1")
	if err != nil || high != 3 {
		t.Fatalf("high water = (%d, %v), want 3", high, err)
	}
}

func TestMemoryStoreCompactAndPurgeSession(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	progress := testMessage("p1", "s1", "t1", KindProgress, StatusRunning)
	terminal := testMessage("t1", "s1", "t1", KindTerminal, StatusCompleted)
	progress.CreatedAt = time.Now().Add(-48 * time.Hour).UTC()
	terminal.CreatedAt = time.Now().Add(-48 * time.Hour).UTC()
	if _, _, err := store.Append(ctx, progress); err != nil {
		t.Fatalf("append progress: %v", err)
	}
	if _, _, err := store.Append(ctx, terminal); err != nil {
		t.Fatalf("append terminal: %v", err)
	}
	if err := store.Ack(ctx, "s1", ConsumerParent, 2); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := store.RegisterRequiredTask(ctx, "s1", "turn-1", "t1"); err != nil {
		t.Fatalf("register required: %v", err)
	}
	result, err := store.Compact(ctx, RetentionPolicy{
		Now:         time.Now().UTC(),
		TerminalAge: time.Hour,
		ProgressAge: time.Hour,
	})
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if result.ProgressDeleted != 1 || result.TerminalDeleted != 0 {
		t.Fatalf("compact result = %+v, want progress=1 terminal=0 (required protected)", result)
	}
	if err := store.PurgeSession(ctx, "s1"); err != nil {
		t.Fatalf("purge: %v", err)
	}
	messages, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 10)
	if err != nil || len(messages) != 0 {
		t.Fatalf("messages after purge = (%+v, %v)", messages, err)
	}
	required, err := store.ListRequiredTasks(ctx, "s1", "turn-1")
	if err != nil || len(required) != 0 {
		t.Fatalf("required tasks after purge = (%+v, %v)", required, err)
	}
}

func TestMessageRejectsOversizedOrEmptyTerminalPayload(t *testing.T) {
	oversized := testMessage("m1", "s1", "t1", KindTerminal, StatusCompleted)
	oversized.Summary = strings.Repeat("x", DefaultMaxSummaryRunes+1)
	if err := oversized.Validate(); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("oversized summary error = %v, want %v", err, ErrMessageTooLarge)
	}
	empty := testMessage("m2", "s1", "t2", KindTerminal, StatusCompleted)
	empty.Summary = ""
	if err := empty.Validate(); !errors.Is(err, ErrTerminalPayload) {
		t.Fatalf("empty terminal error = %v, want %v", err, ErrTerminalPayload)
	}
}
