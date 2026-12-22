package team

import (
	"context"
	"strings"
	"sync"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// AgentControlMailboxWake adapts mailbox wake notifications to the shared
// AgentControl wake registry.
type AgentControlMailboxWake struct {
	Store Store
}

var _ agentcontrol.MailboxWakeSource = AgentControlMailboxWake{}

// NewAgentControlMailboxWake creates a mailbox wake projection over a team
// store.
func NewAgentControlMailboxWake(store Store) AgentControlMailboxWake {
	return AgentControlMailboxWake{Store: store}
}

// WatchAgentControlMailboxWake subscribes to AgentControl mailbox wake events.
func (w AgentControlMailboxWake) WatchAgentControlMailboxWake(ctx context.Context, filter agentcontrol.MailboxWakeFilter) (<-chan agentcontrol.MailboxWakeEvent, func()) {
	out := make(chan agentcontrol.MailboxWakeEvent, 1)
	if ctx == nil {
		ctx = context.Background()
	}
	if w.Store == nil {
		return out, func() {}
	}
	filter = filter.Normalize()
	if filter.Workflow != "" && filter.Workflow != agentcontrol.WorkflowSpawnTeam {
		return out, func() {}
	}
	watcher, ok := w.Store.(agentControlWakeRegistryStore)
	if !ok {
		return out, func() {}
	}
	input, unwatch := watcher.WatchAgentControlWake(ctx, agentcontrol.WakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		Kind:     agentcontrol.WakeKindMailbox,
		TeamID:   filter.TeamID,
	})
	return w.watchGenericAgentControlMailboxWake(ctx, filter, input, unwatch, out)
}

func (w AgentControlMailboxWake) watchGenericAgentControlMailboxWake(ctx context.Context, filter agentcontrol.MailboxWakeFilter, input <-chan agentcontrol.WakeEvent, unwatch func(), out chan agentcontrol.MailboxWakeEvent) (<-chan agentcontrol.MailboxWakeEvent, func()) {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case event, ok := <-input:
				if !ok {
					return
				}
				if event.Kind != agentcontrol.WakeKindMailbox {
					continue
				}
				wake := mailboxWakeFromGenericWake(event)
				if wake.TeamID == "" || (filter.TeamID != "" && !strings.EqualFold(wake.TeamID, filter.TeamID)) {
					continue
				}
				select {
				case out <- wake:
				default:
				}
			}
		}
	}()
	return out, func() {
		once.Do(func() {
			close(done)
			unwatch()
		})
	}
}

// LastAgentControlMailboxWakeSeq returns the AgentControl mailbox wake
// high-water mark from the unified wake registry.
func (w AgentControlMailboxWake) LastAgentControlMailboxWakeSeq(ctx context.Context, filter agentcontrol.MailboxWakeFilter) (int64, error) {
	if w.Store == nil {
		return 0, nil
	}
	filter = filter.Normalize()
	if filter.Workflow != "" && filter.Workflow != agentcontrol.WorkflowSpawnTeam {
		return 0, nil
	}
	sequencer, ok := w.Store.(agentControlWakeRegistryStore)
	if !ok {
		return 0, nil
	}
	return sequencer.LastAgentControlWakeSeq(ctx, agentcontrol.WakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		Kind:     agentcontrol.WakeKindMailbox,
		TeamID:   filter.TeamID,
	})
}
