package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// stopLocalAgentForTerminalState is the CLI twin of the API host's close
// cleanup: retire a parked interaction, stop the actor asynchronously, and
// disarm supervision resources before the durable session is marked closed.
func (r *localActorRegistry) stopLocalAgentForTerminalState(ctx context.Context, sessionID string, session *runtimechat.Session) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if r == nil || r.Host == nil || sessionID == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if r.Host.SessionHub != nil {
		if actor, ok := r.Host.SessionHub.Get(sessionID); ok && actor != nil {
			if actor.OwnsRunContext(ctx) {
				return false, fmt.Errorf("cannot synchronously close the session from its own run")
			}
			before := actor.State()
			done, _ := actor.CancelActiveRunForClose("agent_session_closed")
			if done != nil {
				if err := runtimechat.WaitForSessionRun(ctx, done); err != nil {
					return false, fmt.Errorf("child run is still closing: %w", err)
				}
			} else if _, err := actor.RetirePendingInteraction(ctx, "agent_session_closed"); err != nil && !errors.Is(err, runtimechat.ErrSessionActorStopped) {
				logpkg.Warnf("local agent close: retire pending interaction %s: %v", sessionID, err)
				return false, err
			}
			state := actor.State()
			explicitlyCanceled := state != nil && state.CurrentTurnID == "" &&
				state.TurnPhase == runtimechat.ParentTurnPhaseCanceled &&
				state.LastRunTerminalReason == "agent_session_closed"
			if done == nil {
				explicitlyCanceled = before != nil && before.CurrentTurnID != "" &&
					(before.TurnPhase == runtimechat.ParentTurnPhaseWaiting || before.HasPendingInteraction()) &&
					explicitlyCanceled
			}
			r.Host.SessionHub.StopAsync(sessionID)
			disarmLocalChatSessionMonitorsForHost(r.Host, sessionID)
			return explicitlyCanceled, nil
		} else {
			r.retireLocalDurablePendingInteraction(ctx, sessionID)
		}
	} else {
		r.retireLocalDurablePendingInteraction(ctx, sessionID)
	}
	disarmLocalChatSessionMonitorsForHost(r.Host, sessionID)
	return false, nil
}

// checkLocalDirectCloseAdmission prevents a restored child with an unfinished
// close intent from being materialized or resumed under the same execution key.
// Missing/legacy session metadata is not evidence of a close and therefore
// remains eligible for the legacy path.
func (r *localActorRegistry) checkLocalDirectCloseAdmission(ctx context.Context, sessionID string) error {
	if r == nil || r.Host == nil || r.Host.AgentMailbox == nil || r.Host.SessionStore == nil {
		return nil
	}
	session, err := r.loadLocalAgentSessionMetadata(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		if errors.Is(err, runtimechat.ErrSessionNotFound) {
			return nil
		}
		return err
	}
	if session == nil {
		return nil
	}
	parentID := localSessionContextString(session, toolbroker.AgentSessionContextParentSessionID)
	turnID := localSessionContextString(session, toolbroker.AgentSessionContextParentTurnID)
	if parentID == "" || turnID == "" {
		return nil
	}
	return agentmailbox.CheckDirectCloseAdmission(ctx, r.Host.AgentMailbox, agentmailbox.DirectExecutionKey{
		ParentSessionID:     parentID,
		OriginTurnID:        turnID,
		TaskID:              strings.TrimSpace(sessionID),
		ExecutionGeneration: agentcontrol.ContextInt64(session, toolbroker.AgentSessionContextExecutionGeneration),
	})
}

func (r *localActorRegistry) retireLocalDurablePendingInteraction(ctx context.Context, sessionID string) {
	if r == nil || r.Host == nil || r.Host.RuntimeStore == nil {
		return
	}
	events, _, err := runtimechat.RetireDurablePendingInteraction(ctx, r.Host.RuntimeStore, sessionID, "agent_session_closed")
	if err != nil {
		logpkg.Warnf("local agent close: retire durable pending interaction %s: %v", sessionID, err)
		return
	}
	for _, event := range events {
		r.publishLocalTerminalPendingEvent(event)
	}
}

func (r *localActorRegistry) publishLocalTerminalPendingEvent(event runtimeevents.Event) {
	if r == nil || r.Host == nil {
		return
	}
	if r.Host.EventStore != nil {
		if seq, err := r.Host.EventStore.AppendEvent(context.Background(), event); err == nil {
			if event.Payload == nil {
				event.Payload = map[string]interface{}{}
			}
			event.Payload["seq"] = seq
		}
	}
	if r.Host.EventBus != nil {
		r.Host.EventBus.Publish(event)
	}
}
