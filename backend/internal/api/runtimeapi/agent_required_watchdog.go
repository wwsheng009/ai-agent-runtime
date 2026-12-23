package runtimeapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

// reconcilePendingRequiredTasks runs one bounded required-task watchdog pass.
// The API host owns the session storage, hub, runtime store and lease store,
// so liveness and wake are injected here instead of living in the mailbox.
func (h *Handler) reconcilePendingRequiredTasks(ctx context.Context) (agentmailbox.RequiredTaskWatchResult, error) {
	if h == nil || h.supervisionRuntimeClosed.Load() {
		return agentmailbox.RequiredTaskWatchResult{}, nil
	}
	store := h.AgentMailboxStore()
	if store == nil {
		return agentmailbox.RequiredTaskWatchResult{}, nil
	}
	return agentmailbox.ReconcileRequiredTasks(ctx, store, agentmailbox.RequiredTaskWatchOptions{
		Probe: h.requiredTaskLiveness,
		Wake:  h.wakeStalledRequiredTask,
	})
}

func (h *Handler) requiredTaskLiveness(ctx context.Context, task agentmailbox.RequiredTaskWatchState) (agentmailbox.RequiredTaskLiveness, string, error) {
	if h == nil {
		return agentmailbox.RequiredTaskLivenessMissing, "runtime host is unavailable", nil
	}
	childSessionID := strings.TrimSpace(task.TaskID)
	if childSessionID == "" {
		return agentmailbox.RequiredTaskLivenessMissing, "required task id is empty", nil
	}
	if h.sessionManager == nil || h.sessionManager.GetStorage() == nil {
		return "", "", fmt.Errorf("session storage is unavailable")
	}
	storage := h.sessionManager.GetStorage()
	var (
		session *chat.Session
		err     error
	)
	if reader, ok := storage.(chat.SessionStorageMetadataReader); ok {
		session, err = reader.LoadMetadata(ctx, childSessionID)
	} else {
		session, err = storage.Load(ctx, childSessionID)
	}
	if err != nil {
		if errors.Is(err, chat.ErrSessionNotFound) {
			return agentmailbox.RequiredTaskLivenessMissing, "child session is missing", nil
		}
		return "", "", err
	}
	if session == nil {
		return agentmailbox.RequiredTaskLivenessMissing, "child session is missing", nil
	}
	if session.State == chat.StateClosed || session.State == chat.StateArchived {
		return agentmailbox.RequiredTaskLivenessClosed, "child session is " + string(session.State), nil
	}

	if hub := h.getSessionHub(); hub != nil {
		if actor, exists := hub.Get(childSessionID); exists && actor != nil {
			if actor.LeaseLost() {
				return agentmailbox.RequiredTaskLivenessNoLease, "child actor lost its execution lease", nil
			}
			if summary, ok := actor.StateSummary(); ok && summary.Busy() {
				return agentmailbox.RequiredTaskLivenessAlive, "", nil
			}
		}
	}

	runtimeStore := h.getSessionRuntimeStore()
	if runtimeStore != nil {
		state, err := chat.LoadRuntimeStateForInspection(ctx, runtimeStore, childSessionID)
		if err != nil {
			return "", "", err
		}
		if state != nil {
			switch state.Status {
			case chat.SessionRunning, chat.SessionWaitingApproval,
				chat.SessionWaitingInput, chat.SessionRewinding:
				leaseStore := h.getSessionLeaseStore()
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
			case chat.SessionStopped:
				return agentmailbox.RequiredTaskLivenessIdle, "child session is stopped without a terminal report", nil
			}
		}
	}
	return agentmailbox.RequiredTaskLivenessIdle, "child session has no active execution", nil
}

func (h *Handler) wakeStalledRequiredTask(ctx context.Context, task agentmailbox.RequiredTaskWatchState) error {
	if h == nil {
		return fmt.Errorf("runtime host is unavailable")
	}
	hub := h.getSessionHub()
	if hub == nil {
		return fmt.Errorf("session hub is unavailable")
	}
	childSessionID := strings.TrimSpace(task.TaskID)
	if childSessionID == "" {
		return fmt.Errorf("required task id is empty")
	}
	if h.sessionManager == nil || h.sessionManager.GetStorage() == nil {
		return fmt.Errorf("session storage is unavailable")
	}
	storage := h.sessionManager.GetStorage()
	var (
		session *chat.Session
		err     error
	)
	if reader, ok := storage.(chat.SessionStorageMetadataReader); ok {
		session, err = reader.LoadMetadata(ctx, childSessionID)
	} else {
		session, err = storage.Load(ctx, childSessionID)
	}
	if err != nil {
		return err
	}
	if session != nil && (session.State == chat.StateClosed || session.State == chat.StateArchived) {
		return fmt.Errorf("child session is %s", session.State)
	}
	return hub.WakeMailbox(childSessionID)
}
