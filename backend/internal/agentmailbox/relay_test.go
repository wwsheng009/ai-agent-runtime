package agentmailbox

import (
	"context"
	"errors"
	"testing"
	"time"
)

type failingMailbox struct {
	*MemoryStore
	failures map[string]int
}

func (f *failingMailbox) Append(ctx context.Context, msg Message) (Message, bool, error) {
	if f.failures[msg.MessageID] > 0 {
		f.failures[msg.MessageID]--
		return Message{}, false, errors.New("mailbox unavailable")
	}
	return f.MemoryStore.Append(ctx, msg)
}

type failingMarkOutbox struct {
	*MemoryOutbox
	failNext bool
}

func (f *failingMarkOutbox) MarkPublished(ctx context.Context, messageID string, now time.Time) error {
	if f.failNext {
		f.failNext = false
		return errors.New("mark published failed")
	}
	return f.MemoryOutbox.MarkPublished(ctx, messageID, now)
}

func TestRelayPublishesPendingMessages(t *testing.T) {
	ctx := context.Background()
	outbox := NewMemoryOutbox()
	mailbox := NewMemoryStore()
	for i, id := range []string{"m1", "m2"} {
		msg := testMessage(id, "s", "t"+itoaRelay(i), KindTerminal, StatusCompleted)
		if _, _, err := outbox.Add(ctx, msg); err != nil {
			t.Fatalf("add outbox: %v", err)
		}
	}
	relay := &Relay{Outbox: outbox, Mailbox: mailbox}
	result, err := relay.RunOnce(ctx)
	if err != nil || result.Published != 2 || result.Deferred != 0 {
		t.Fatalf("relay result = (%+v, %v)", result, err)
	}
	for _, id := range []string{"m1", "m2"} {
		published, err := outbox.Published(ctx, id)
		if err != nil || !published {
			t.Fatalf("published(%s) = (%v, %v)", id, published, err)
		}
	}
	high, err := mailbox.HighWater(ctx, "s")
	if err != nil || high != 2 {
		t.Fatalf("mailbox high water = (%d, %v), want 2", high, err)
	}
}

func TestRelayDefersFailureAndRetries(t *testing.T) {
	ctx := context.Background()
	outbox := NewMemoryOutbox()
	mailbox := &failingMailbox{MemoryStore: NewMemoryStore(), failures: map[string]int{"m1": 1}}
	msg := testMessage("m1", "s", "t1", KindTerminal, StatusCompleted)
	if _, _, err := outbox.Add(ctx, msg); err != nil {
		t.Fatalf("add outbox: %v", err)
	}
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	relay := &Relay{Outbox: outbox, Mailbox: mailbox, Now: func() time.Time { return now }}
	result, err := relay.RunOnce(ctx)
	if err == nil {
		t.Fatal("first pass must return the mailbox error")
	}
	if result.Published != 0 || result.Deferred != 1 {
		t.Fatalf("first pass result = %+v", result)
	}
	attempts, err := outbox.Attempts(ctx, "m1")
	if err != nil || attempts != 1 {
		t.Fatalf("attempts = (%d, %v), want 1", attempts, err)
	}
	pending, err := outbox.ListPending(ctx, now, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending before backoff = (%+v, %v)", pending, err)
	}
	pending, err = outbox.ListPending(ctx, now.Add(time.Second), 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending after backoff = (%+v, %v)", pending, err)
	}

	relay.Now = func() time.Time { return now.Add(time.Second) }
	result, err = relay.RunOnce(ctx)
	if err != nil || result.Published != 1 || result.Deferred != 0 {
		t.Fatalf("second pass = (%+v, %v)", result, err)
	}
	published, err := outbox.Published(ctx, "m1")
	if err != nil || !published {
		t.Fatalf("published = (%v, %v)", published, err)
	}
	high, err := mailbox.HighWater(ctx, "s")
	if err != nil || high != 1 {
		t.Fatalf("high water = (%d, %v), want 1", high, err)
	}
}

func TestRelayDuplicateAppendDoesNotDuplicateMailboxRow(t *testing.T) {
	ctx := context.Background()
	outbox := &failingMarkOutbox{MemoryOutbox: NewMemoryOutbox(), failNext: true}
	mailbox := NewMemoryStore()
	msg := testMessage("m1", "s", "t1", KindTerminal, StatusCompleted)
	if _, _, err := outbox.Add(ctx, msg); err != nil {
		t.Fatalf("add outbox: %v", err)
	}
	relay := &Relay{Outbox: outbox, Mailbox: mailbox}
	result, err := relay.RunOnce(ctx)
	if err == nil || result.Published != 1 {
		t.Fatalf("first pass = (%+v, %v), want published with mark error", result, err)
	}
	result, err = relay.RunOnce(ctx)
	if err != nil || result.Published != 1 {
		t.Fatalf("second pass = (%+v, %v)", result, err)
	}
	high, err := mailbox.HighWater(ctx, "s")
	if err != nil || high != 1 {
		t.Fatalf("high water = (%d, %v), want 1", high, err)
	}
}

func TestRelayEmitsAttentionAfterMaxAttempts(t *testing.T) {
	ctx := context.Background()
	outbox := NewMemoryOutbox()
	mailbox := &failingMailbox{
		MemoryStore: NewMemoryStore(),
		failures:    map[string]int{"m1": 100},
	}
	msg := testMessage("m1", "s", "t1", KindTerminal, StatusCompleted)
	msg.ExecutionGeneration = 2
	msg.OriginTurnID = "turn"
	if _, _, err := outbox.Add(ctx, msg); err != nil {
		t.Fatalf("add outbox: %v", err)
	}
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	relay := &Relay{
		Outbox:      outbox,
		Mailbox:     mailbox,
		MaxAttempts: 2,
		Now:         func() time.Time { return now },
	}
	result, err := relay.RunOnce(ctx)
	if err == nil || result.Deferred != 1 || result.Attention != 0 {
		t.Fatalf("first pass = (%+v, %v)", result, err)
	}
	now = now.Add(time.Second)
	result, err = relay.RunOnce(ctx)
	if err != nil || result.Attention != 1 || result.Deferred != 1 || result.Published != 0 {
		t.Fatalf("dead-letter pass = (%+v, %v)", result, err)
	}
	published, err := outbox.Published(ctx, "m1")
	if err != nil || published {
		t.Fatalf("outbox published = (%v, %v)", published, err)
	}
	messages, err := mailbox.ReadAfter(ctx, "s", ConsumerParent, 0, 10)
	if err != nil || len(messages) != 1 {
		t.Fatalf("mailbox messages = (%+v, %v)", messages, err)
	}
	if messages[0].Kind != KindAttention || messages[0].Status != StatusNeedsAttention ||
		messages[0].ExecutionGeneration != msg.ExecutionGeneration || messages[0].OriginTurnID != msg.OriginTurnID ||
		messages[0].ErrorClass != "delivery_failed" {
		t.Fatalf("delivery failure attention = %+v", messages[0])
	}
	if messages[0].ResultRef != "delivery_failed:m1" {
		t.Fatalf("delivery failure result ref = %q, want delivery_failed:m1", messages[0].ResultRef)
	}
	if err := RequeueDeliveryFailure(ctx, outbox, messages[0], now.Add(time.Second)); err != nil {
		t.Fatalf("requeue delivery failure: %v", err)
	}
	pending, err := outbox.ListPending(ctx, now.Add(time.Second), 10)
	if err != nil || len(pending) != 1 || pending[0].Message.MessageID != "m1" {
		t.Fatalf("requeued pending = (%+v, %v)", pending, err)
	}
	delete(mailbox.failures, "m1")
	relay.Now = func() time.Time { return now.Add(time.Second) }
	result, err = relay.RunOnce(ctx)
	if err != nil || result.Published != 1 {
		t.Fatalf("replayed original message = (%+v, %v)", result, err)
	}
}

func itoaRelay(value int) string {
	return string(rune('0' + value))
}
