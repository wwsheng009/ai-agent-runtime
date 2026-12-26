package runtimehost

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// ReplayTeamTerminalEvents reads the current summary separately. The bounded
// event page may omit it or contain text superseded by a later attempt.
func ReplayTeamTerminalEvents(store team.Store, id string, syncTerminal func(string), publish func(team.TeamEvent)) {
	id = strings.TrimSpace(id)
	if store == nil || id == "" {
		return
	}
	ctx := context.Background()
	run, err := store.GetRun(ctx, id)
	if err != nil || run == nil || run.Status == team.RunStatusActive {
		return
	}
	terminal := team.IsTerminalRunStatus(run.Status)
	if terminal {
		syncTerminal(id)
	}
	events, err := team.ReadReplayableTeamLifecycleEvents(ctx, store, id)
	if err != nil {
		return
	}
	for _, event := range events {
		publish(event.TeamEvent)
	}
	if terminal {
		summary, err := team.ReadTeamSummary(ctx, store, id, run.Status)
		if err == nil && summary.Event != nil && summary.Text != "" {
			publish(summary.Event.TeamEvent)
		}
	}
}

// TerminalWorkerCleanup coalesces concurrent live and replay notifications
// per host. A later replay can retry an interrupted cleanup.
type TerminalWorkerCleanup struct {
	inFlight sync.Map
}

func (c *TerminalWorkerCleanup) Start(id string, wait func(context.Context, string), closeWorkers func(context.Context, string) error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if _, loaded := c.inFlight.LoadOrStore(id, struct{}{}); loaded {
		return
	}
	go func() {
		defer c.inFlight.Delete(id)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		wait(ctx, id)
		_ = closeWorkers(context.Background(), id)
	}()
}

// CloseTerminalWorkers rechecks status after the wait. Only the host knows
// how to route a close request to the recipient's durable session.
func CloseTerminalWorkers(ctx context.Context, store team.Store, id string, closeSession func(context.Context, string, string) error) error {
	id = strings.TrimSpace(id)
	if store == nil || id == "" {
		return nil
	}
	run, err := store.GetRun(ctx, id)
	if err != nil || run == nil || !team.IsTerminalRunStatus(run.Status) {
		return err
	}
	workers, err := store.ListRunWorkers(ctx, id)
	if err != nil {
		return err
	}
	lead := strings.TrimSpace(run.LeadSessionID)
	seen := map[string]bool{"": true, strings.ToLower(lead): true}
	for _, worker := range workers {
		if strings.EqualFold(strings.TrimSpace(worker.ID), "lead") || strings.EqualFold(strings.TrimSpace(worker.MemberKey), "lead") {
			seen[strings.ToLower(strings.TrimSpace(worker.SessionID))] = true
		}
	}
	var firstErr error
	for _, worker := range workers {
		session := strings.TrimSpace(worker.SessionID)
		key := strings.ToLower(session)
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := closeSession(ctx, lead, session); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
