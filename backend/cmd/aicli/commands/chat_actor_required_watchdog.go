package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

// reconcileLocalRequiredTasks runs one bounded required-task watchdog pass for
// the local CLI host. Probe/wake are host-injected because only the host owns
// the session hub, runtime state store and execution lease store.
func (h *localChatRuntimeHost) reconcileLocalRequiredTasks(ctx context.Context) (agentmailbox.RequiredTaskWatchResult, error) {
	if h == nil || h.AgentMailbox == nil {
		return agentmailbox.RequiredTaskWatchResult{}, nil
	}
	return agentmailbox.ReconcileRequiredTasks(ctx, h.AgentMailbox, agentmailbox.RequiredTaskWatchOptions{
		Probe: h.requiredTaskLiveness,
		Wake:  h.wakeStalledRequiredTask,
	})
}

func (h *localChatRuntimeHost) requiredTaskLiveness(ctx context.Context, task agentmailbox.RequiredTaskWatchState) (agentmailbox.RequiredTaskLiveness, string, error) {
	if h == nil {
		return agentmailbox.RequiredTaskLivenessMissing, "runtime host is unavailable", nil
	}
	childSessionID := strings.TrimSpace(task.TaskID)
	if childSessionID == "" {
		return agentmailbox.RequiredTaskLivenessMissing, "required task id is empty", nil
	}
	session, err := h.loadSessionMetadata(ctx, childSessionID)
	if err != nil {
		if errors.Is(err, runtimechat.ErrSessionNotFound) {
			return agentmailbox.RequiredTaskLivenessMissing, "child session is missing", nil
		}
		return "", "", err
	}
	if session == nil {
		return agentmailbox.RequiredTaskLivenessMissing, "child session is missing", nil
	}
	if session.State == runtimechat.StateClosed || session.State == runtimechat.StateArchived {
		return agentmailbox.RequiredTaskLivenessClosed, "child session is " + string(session.State), nil
	}

	if h.SessionHub != nil {
		if actor, exists := h.SessionHub.Get(childSessionID); exists && actor != nil {
			if actor.LeaseLost() {
				return agentmailbox.RequiredTaskLivenessNoLease, "child actor lost its execution lease", nil
			}
			if summary, ok := actor.StateSummary(); ok && summary.Busy() {
				return agentmailbox.RequiredTaskLivenessAlive, "", nil
			}
		}
	}

	if h.RuntimeStore != nil {
		state, err := h.loadRuntimeStatus(ctx, childSessionID)
		if err != nil {
			return "", "", err
		}
		if state != nil {
			switch state.Status {
			case runtimechat.SessionRunning, runtimechat.SessionWaitingApproval,
				runtimechat.SessionWaitingInput, runtimechat.SessionRewinding:
				leaseStore := h.LeaseStore
				if leaseStore == nil {
					if store, ok := h.RuntimeStore.(runtimechat.SessionLeaseStore); ok {
						leaseStore = store
					}
				}
				if leaseStore == nil {
					return agentmailbox.RequiredTaskLivenessNoLease, "child runtime claims progress without an execution lease store", nil
				}
				lease, leaseErr := leaseStore.GetLease(ctx, childSessionID)
				if leaseErr != nil {
					return "", "", leaseErr
				}
				if lease == nil || !lease.ExpiresAt.After(time.Now().UTC()) {
					return agentmailbox.RequiredTaskLivenessNoLease, "child runtime claims progress without a live lease", nil
				}
				return agentmailbox.RequiredTaskLivenessAlive, "", nil
			case runtimechat.SessionStopped:
				return agentmailbox.RequiredTaskLivenessIdle, "child session is stopped without a terminal report", nil
			}
		}
	}
	return agentmailbox.RequiredTaskLivenessIdle, "child session has no active execution", nil
}

func (h *localChatRuntimeHost) wakeStalledRequiredTask(ctx context.Context, task agentmailbox.RequiredTaskWatchState) error {
	if h == nil || h.SessionHub == nil {
		return fmt.Errorf("session hub is unavailable")
	}
	childSessionID := strings.TrimSpace(task.TaskID)
	if childSessionID == "" {
		return fmt.Errorf("required task id is empty")
	}
	session, err := h.loadSessionMetadata(ctx, childSessionID)
	if err != nil {
		return err
	}
	if session != nil && (session.State == runtimechat.StateClosed || session.State == runtimechat.StateArchived) {
		return fmt.Errorf("child session is %s", session.State)
	}
	return h.SessionHub.WakeMailbox(childSessionID)
}
