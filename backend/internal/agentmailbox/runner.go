package agentmailbox

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	DefaultRelayInterval              = time.Second
	DefaultMailboxMaintenanceInterval = 5 * time.Minute
)

// RelayRunner owns the bounded background loop for one Relay. Stop cancels the
// loop and waits for the current pass to return.
type RelayRunner struct {
	Relay    *Relay
	Interval time.Duration
	// MaintenanceInterval bounds how often the runner compacts the mailbox.
	// Zero uses DefaultMailboxMaintenanceInterval; negative disables it.
	MaintenanceInterval time.Duration
	OnError             func(error)
	// OnPass runs after each existing relay pass. It is intended for cheap
	// durable-intent recovery that must not wait for the slower compaction
	// cadence; it does not own a separate ticker or goroutine.
	OnPass func(context.Context)
	// OnMaintenance runs in the existing bounded relay maintenance cadence.
	// Hosts may attach recovery that shares mailbox ownership without adding a
	// second ticker or lifecycle goroutine.
	OnMaintenance func(context.Context)

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func NewRelayRunner(relay *Relay) *RelayRunner {
	return &RelayRunner{Relay: relay, Interval: DefaultRelayInterval}
}

func (r *RelayRunner) Start(ctx context.Context) error {
	if r == nil || r.Relay == nil {
		return fmt.Errorf("agentmailbox: relay runner is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return fmt.Errorf("agentmailbox: relay runner already started")
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	r.cancel = cancel
	r.done = done
	r.running = true
	go r.loop(loopCtx, done)
	return nil
}

func (r *RelayRunner) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultRelayInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	maintenanceInterval := r.MaintenanceInterval
	if maintenanceInterval == 0 {
		maintenanceInterval = DefaultMailboxMaintenanceInterval
	}
	var lastMaintenance time.Time
	for {
		if _, err := r.Relay.RunOnce(ctx); err != nil && ctx.Err() == nil && r.OnError != nil {
			r.OnError(err)
		}
		if r.OnPass != nil && ctx.Err() == nil {
			r.OnPass(ctx)
		}
		if maintenanceInterval > 0 && (lastMaintenance.IsZero() || time.Since(lastMaintenance) >= maintenanceInterval) {
			if store, ok := r.Relay.Mailbox.(MaintenanceStore); ok && store != nil {
				if _, err := store.Compact(ctx, DefaultRetentionPolicy()); err != nil && ctx.Err() == nil && r.OnError != nil {
					r.OnError(err)
				}
			}
			if r.OnMaintenance != nil && ctx.Err() == nil {
				r.OnMaintenance(ctx)
			}
			lastMaintenance = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *RelayRunner) Stop(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if !r.running {
		r.mu.Unlock()
		return nil
	}
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return nil
	}
	select {
	case <-done:
		r.mu.Lock()
		r.running = false
		r.cancel = nil
		r.done = nil
		r.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *RelayRunner) RunOnce(ctx context.Context) (RelayResult, error) {
	if r == nil || r.Relay == nil {
		return RelayResult{}, fmt.Errorf("agentmailbox: relay runner is not configured")
	}
	return r.Relay.RunOnce(ctx)
}
