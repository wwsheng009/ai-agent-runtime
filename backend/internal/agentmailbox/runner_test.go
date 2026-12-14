package agentmailbox

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRelayRunnerPublishesAndStops(t *testing.T) {
	ctx := context.Background()
	outbox := NewMemoryOutbox()
	mailbox := NewMemoryStore()
	msg := testMessage("m1", "s", "t1", KindTerminal, StatusCompleted)
	if _, _, err := outbox.Add(ctx, msg); err != nil {
		t.Fatalf("add outbox: %v", err)
	}
	runner := NewRelayRunner(&Relay{Outbox: outbox, Mailbox: mailbox})
	runner.Interval = 10 * time.Millisecond
	if err := runner.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := runner.Start(ctx); err == nil {
		t.Fatal("double start must fail")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		high, err := mailbox.HighWater(ctx, "s")
		if err != nil {
			t.Fatalf("high water: %v", err)
		}
		if high == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("relay runner did not publish the message")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := runner.Stop(stopCtx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := runner.Stop(stopCtx); err != nil {
		t.Fatalf("second stop: %v", err)
	}
}

func TestRelayRunnerReportsErrorsWithoutStopping(t *testing.T) {
	ctx := context.Background()
	outbox := NewMemoryOutbox()
	mailbox := &failingMailbox{MemoryStore: NewMemoryStore(), failures: map[string]int{"m1": 1}}
	msg := testMessage("m1", "s", "t1", KindTerminal, StatusCompleted)
	if _, _, err := outbox.Add(ctx, msg); err != nil {
		t.Fatalf("add outbox: %v", err)
	}
	errCh := make(chan error, 1)
	runner := NewRelayRunner(&Relay{Outbox: outbox, Mailbox: mailbox})
	runner.Interval = 10 * time.Millisecond
	runner.OnError = func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	if err := runner.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := runner.Stop(stopCtx); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("stop: %v", err)
		}
	}()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected a relay error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay error was not reported")
	}
}

func TestRelayRunnerStopBeforeStart(t *testing.T) {
	runner := NewRelayRunner(&Relay{})
	if err := runner.Stop(context.Background()); err != nil {
		t.Fatalf("stop before start: %v", err)
	}
}
