package agentmailbox

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelayRunnerRunsRecoveryOnExistingMaintenanceCadence(t *testing.T) {
	mailbox := NewMemoryStore()
	var passes atomic.Int32
	var relayPasses atomic.Int32
	runner := NewRelayRunner(&Relay{Outbox: NewMemoryOutbox(), Mailbox: mailbox})
	runner.Interval = time.Millisecond
	runner.MaintenanceInterval = 5 * time.Millisecond
	runner.OnPass = func(context.Context) { relayPasses.Add(1) }
	runner.OnMaintenance = func(context.Context) { passes.Add(1) }
	if err := runner.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := runner.Stop(ctx); err != nil {
			t.Errorf("stop relay runner: %v", err)
		}
	}()
	deadline := time.Now().Add(time.Second)
	for passes.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := passes.Load(); got < 2 {
		t.Fatalf("maintenance recovery passes = %d, want at least 2", got)
	}
	if got := relayPasses.Load(); got < 2 {
		t.Fatalf("relay-pass recovery callbacks = %d, want at least 2", got)
	}
}
