package runtimehost

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

// RequiredTaskLiveness checks persisted child execution evidence. A parked
// child is idle for admission but still working for its own parent, provided
// its current turn actually has downstream obligations and a live owner.
func RequiredTaskLiveness(ctx context.Context, child string, state *chat.RuntimeState, leases chat.SessionLeaseStore,
	coordinator *agentcoord.ParentCoordinator, mailbox agentmailbox.Store,
) (agentmailbox.RequiredTaskLiveness, string, error) {
	if state != nil && state.Status == chat.SessionStopped {
		return agentmailbox.RequiredTaskLivenessIdle, "child session is stopped without a terminal report", nil
	}
	if state == nil || !state.Summary().Busy() {
		if !state.WatchingMailbox() || state.Status != chat.SessionIdle || strings.TrimSpace(state.CurrentTurnID) == "" {
			return agentmailbox.RequiredTaskLivenessIdle, "child session has no active execution", nil
		}
		var required agentcoord.RequiredTaskReader
		if coordinator != nil {
			required = coordinator.Required
		}
		if store, ok := mailbox.(agentmailbox.RequiredTaskStore); ok && required == nil {
			required = store.ListRequiredTasks
		}
		if required == nil {
			return agentmailbox.RequiredTaskLivenessIdle, "child has no required task ledger", nil
		}
		tasks, err := required(ctx, child, state.CurrentTurnID)
		if err != nil {
			return "", "", err
		}
		if len(tasks) == 0 {
			return agentmailbox.RequiredTaskLivenessIdle, "child has no downstream tasks for the current turn", nil
		}
	}
	if leases == nil {
		return agentmailbox.RequiredTaskLivenessNoLease, "child runtime claims progress without an execution lease store", nil
	}
	lease, err := leases.GetLease(ctx, child)
	if err != nil {
		return "", "", err
	}
	if lease == nil || !lease.ExpiresAt.After(time.Now()) {
		return agentmailbox.RequiredTaskLivenessNoLease, "child runtime claims progress without a live lease", nil
	}
	return agentmailbox.RequiredTaskLivenessAlive, "", nil
}
