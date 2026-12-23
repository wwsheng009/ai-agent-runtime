package runtimeapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// stopSessionForTerminalState is the single close/delete cleanup path for the
// HTTP host. It retires a parked interaction before stopping the live actor,
// then falls back to the durable runtime row when no actor exists (restart or
// children that never materialized in-process).
func (h *Handler) stopSessionForTerminalState(parent context.Context, sessionID, reason string) error {
	_, err := h.stopSessionForTerminalStateWithOptions(parent, sessionID, reason, true)
	return err
}

// directLifecycleClose is the host-prepared restriction for HTTP lifecycle
// actions, separate from the recipient-owned subagent_close hook below.
type directLifecycleClose struct {
	store    agentmailbox.Store
	key      agentmailbox.DirectExecutionKey
	session  *chat.Session
	required bool
}

// apiDirectCloseHooks gives API recipient actors the same durable close-intent
// ordering as the CLI host: persist before cancellation, settle only from
// verified terminal/cancellation evidence.
func apiDirectCloseHooks(h *Handler) *chat.DirectCloseHooks {
	return &chat.DirectCloseHooks{
		Prepare: func(ctx context.Context, session *chat.Session, reason string) (bool, error) {
			if h == nil || session == nil {
				return false, nil
			}
			store := h.AgentMailboxStore()
			if store == nil {
				return false, nil
			}
			key, ok := apiSessionDirectExecutionKey(session)
			if !ok {
				return false, nil
			}
			intent, err := agentmailbox.PrepareRequiredDirectClose(ctx, store, key, reason)
			if err != nil {
				return false, err
			}
			return intent != nil, nil
		},
		Settle: func(ctx context.Context, session *chat.Session, canceled bool, reason string) error {
			if h == nil || session == nil {
				return nil
			}
			store := h.AgentMailboxStore()
			if store == nil {
				return nil
			}
			key, ok := apiSessionDirectExecutionKey(session)
			if !ok {
				return nil
			}
			if canceled {
				if err := agentmailbox.ConfirmRequiredDirectCloseCancellation(ctx, store, key); err != nil {
					return err
				}
			}
			_, required, err := agentmailbox.ReconcileDirectClose(ctx, store, key, canceled, reason)
			if err != nil {
				if errors.Is(err, agentmailbox.ErrDirectTerminalMissing) {
					return nil
				}
				return err
			}
			if !required {
				return nil
			}
			return agentmailbox.CompleteRequiredDirectClose(ctx, store, key)
		},
	}
}

func apiSessionDirectExecutionKey(session *chat.Session) (agentmailbox.DirectExecutionKey, bool) {
	if session == nil {
		return agentmailbox.DirectExecutionKey{}, false
	}
	parentID := runtimeSessionContextString(session, toolbroker.AgentSessionContextParentSessionID)
	turnID := runtimeSessionContextString(session, toolbroker.AgentSessionContextParentTurnID)
	taskID := strings.TrimSpace(session.ID)
	if parentID == "" || turnID == "" || taskID == "" {
		return agentmailbox.DirectExecutionKey{}, false
	}
	return agentmailbox.DirectExecutionKey{
		ParentSessionID:     parentID,
		OriginTurnID:        turnID,
		TaskID:              taskID,
		ExecutionGeneration: agentcontrol.ContextInt64(session, toolbroker.AgentSessionContextExecutionGeneration),
	}, true
}

// applyTerminalSessionAction is the HTTP lifecycle counterpart of the
// subagent_close protocol. It prepares the durable direct-close intent before
// cancel/cleanup, keeps required rows intact until a terminal is durable, and
// only then runs the destructive session action.
func (h *Handler) applyTerminalSessionAction(
	parent context.Context,
	sessionID, reason string,
	action func(context.Context, string) error,
) error {
	ctx := parent
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID = strings.TrimSpace(sessionID)
	receipt, err := h.prepareDirectLifecycleClose(ctx, sessionID)
	if err != nil {
		return err
	}
	stopReason := reason
	if receipt != nil && receipt.required {
		// The child execution protocol has one stable cancellation reason
		// regardless of whether the enclosing HTTP action is close or delete.
		// Keep the session lifecycle reason for ordinary sessions, but make the
		// direct terminal and session_end projection agree with subagent_close.
		stopReason = "agent_session_closed"
	}
	cancellationEvidence, err := h.stopSessionForTerminalStateWithOptions(ctx, sessionID, stopReason, receipt == nil || !receipt.required)
	if err != nil {
		return err
	}
	if receipt != nil && receipt.required {
		if cancellationEvidence {
			if err := agentmailbox.ConfirmRequiredDirectCloseCancellation(ctx, receipt.store, receipt.key); err != nil {
				return fmt.Errorf("confirm required child cancellation %s: %w", sessionID, err)
			}
		}
		if _, required, reconcileErr := agentmailbox.ReconcileDirectClose(
			ctx, receipt.store, receipt.key, cancellationEvidence, "agent_session_closed",
		); reconcileErr != nil {
			return fmt.Errorf("required child terminal not durable for %s: %w", sessionID, reconcileErr)
		} else if !required {
			return fmt.Errorf("required child task disappeared during close %s", sessionID)
		}
		if controller := h.getAgentSessionController(); controller != nil && receipt.session != nil {
			if err := controller.cleanupAPISpawnIsolation(ctx, receipt.session); err != nil {
				return fmt.Errorf("cleanup session isolation %s: %w", sessionID, err)
			}
		}
		// Close the durable intent before invoking a destructive lifecycle
		// action.  A delete callback may use the closed intent as the final
		// purge admission check; completing it afterwards would leave a
		// window in which the session is gone while its mailbox still owns a
		// required obligation.
		if err := agentmailbox.CompleteRequiredDirectClose(ctx, receipt.store, receipt.key); err != nil {
			return fmt.Errorf("complete required child close %s: %w", sessionID, err)
		}
	}
	if action != nil {
		if err := action(ctx, sessionID); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) prepareDirectLifecycleClose(ctx context.Context, sessionID string) (*directLifecycleClose, error) {
	if h == nil || h.sessionManager == nil {
		return nil, nil
	}
	store := h.AgentMailboxStore()
	if store == nil {
		return nil, nil
	}
	session, err := h.sessionManager.GetSession(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	parentID := runtimeSessionContextString(session, toolbroker.AgentSessionContextParentSessionID)
	turnID := runtimeSessionContextString(session, toolbroker.AgentSessionContextParentTurnID)
	if parentID == "" || turnID == "" {
		return nil, nil
	}
	key := agentmailbox.DirectExecutionKey{
		ParentSessionID:     parentID,
		OriginTurnID:        turnID,
		TaskID:              strings.TrimSpace(sessionID),
		ExecutionGeneration: agentcontrol.ContextInt64(session, toolbroker.AgentSessionContextExecutionGeneration),
	}
	intent, err := agentmailbox.PrepareRequiredDirectClose(ctx, store, key, "agent_session_closed")
	if err != nil {
		return nil, err
	}
	return &directLifecycleClose{
		store:    store,
		key:      key,
		session:  session,
		required: intent != nil,
	}, nil
}

// stopSessionForTerminalStateWithOptions is the close primitive with an
// explicit cleanup switch. Direct required children keep their execution
// identity until the mailbox terminal has been durably arbitrated; callers
// close the isolation/session rows only after that receipt exists.
func (h *Handler) stopSessionForTerminalStateWithOptions(parent context.Context, sessionID, reason string, cleanupIsolation bool) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if h == nil || sessionID == "" {
		return false, nil
	}
	ctx := parent
	if ctx == nil {
		ctx = context.Background()
	}
	explicitlyCanceled := false
	if hub := h.peekSessionHub(); hub != nil {
		if actor, ok := hub.Get(sessionID); ok && actor != nil {
			if actor.OwnsRunContext(ctx) {
				return false, fmt.Errorf("cannot synchronously close the session from its own run")
			}
			before := actor.State()
			done, _ := actor.CancelActiveRunForClose(reason)
			if done != nil {
				if err := chat.WaitForSessionRun(ctx, done); err != nil {
					return false, fmt.Errorf("session run is still closing: %w", err)
				}
			} else if _, err := actor.RetirePendingInteraction(ctx, reason); err != nil && !errors.Is(err, chat.ErrSessionActorStopped) {
				logger.Warnf("session close: retire pending interaction %s: %v", sessionID, err)
				return false, err
			}
			state := actor.State()
			explicitlyCanceled = state != nil && state.CurrentTurnID == "" &&
				state.TurnPhase == chat.ParentTurnPhaseCanceled &&
				state.LastRunTerminalReason == strings.TrimSpace(reason)
			if done == nil {
				explicitlyCanceled = before != nil && before.CurrentTurnID != "" &&
					(before.TurnPhase == chat.ParentTurnPhaseWaiting || before.HasPendingInteraction()) &&
					explicitlyCanceled
			}
			hub.StopAsync(sessionID)
		} else {
			h.retireDurablePendingInteraction(ctx, sessionID, reason)
		}
	} else {
		h.retireDurablePendingInteraction(ctx, sessionID, reason)
	}
	if cleanupIsolation && h.sessionManager != nil {
		if session, err := h.sessionManager.Get(ctx, sessionID); err == nil && session != nil {
			if controller := h.getAgentSessionController(); controller != nil {
				if err := controller.cleanupAPISpawnIsolation(ctx, session); err != nil {
					return false, fmt.Errorf("cleanup session isolation %s: %w", sessionID, err)
				}
			}
		}
	}
	h.forgetGoalDriverSession(sessionID)
	return explicitlyCanceled, nil
}

// retireDurablePendingInteraction closes a persisted approval/question that has
// no live waiter and publishes the terminal events. The bus bridge persists the
// events, keeping notification state and the event stream aligned.
func (h *Handler) retireDurablePendingInteraction(ctx context.Context, sessionID, reason string) {
	store := h.getSessionRuntimeStore()
	if store == nil {
		return
	}
	events, _, err := chat.RetireDurablePendingInteraction(ctx, store, sessionID, reason)
	if err != nil {
		logger.Warnf("session close: retire durable pending interaction %s: %v", sessionID, err)
		return
	}
	h.publishTerminalPendingEvents(events)
}

// expireDurableApprovalIfNeeded lazily reconciles a restored approval whose
// window elapsed while no actor owned the session. It is called from status
// snapshots (including AgentControl cleanup) and before resume.
func (h *Handler) expireDurableApprovalIfNeeded(ctx context.Context, sessionID string, state *chat.RuntimeState) (*chat.RuntimeState, bool) {
	if h == nil || state == nil || state.PendingApproval == nil {
		return state, false
	}
	store := h.getSessionRuntimeStore()
	if store == nil {
		return state, false
	}
	events, changed, err := chat.ExpireDurableApproval(ctx, store, sessionID, time.Now().UTC())
	if err != nil {
		logger.Warnf("session approval sweeper: expire %s: %v", sessionID, err)
		return state, false
	}
	if !changed {
		return state, false
	}
	h.publishTerminalPendingEvents(events)
	reloaded, loadErr := store.LoadState(ctx, sessionID)
	if loadErr != nil || reloaded == nil {
		return state, true
	}
	return reloaded, true
}

func (h *Handler) publishTerminalPendingEvents(events []runtimeevents.Event) {
	if h == nil || len(events) == 0 {
		return
	}
	bus := h.getRuntimeEventBus()
	if bus == nil {
		return
	}
	for _, event := range events {
		event.SessionID = strings.TrimSpace(event.SessionID)
		bus.Publish(event)
	}
}
