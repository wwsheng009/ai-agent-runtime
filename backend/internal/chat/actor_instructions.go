package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

const EventAgentSignalConsumed = "agent.signal.consumed"

func (a *SessionActor) instructionWakeChannel() chan struct{} {
	a.mailboxWakeMu.Lock()
	defer a.mailboxWakeMu.Unlock()
	if a.instructionWakeCh == nil {
		a.instructionWakeCh = make(chan struct{}, 1)
	}
	return a.instructionWakeCh
}

// wakeInstructions is only an inbox notification. The receiving actor, not the
// sender, decides when and how to execute the durable instruction.
func (a *SessionActor) wakeInstructions() {
	if a == nil {
		return
	}
	select {
	case a.instructionWakeChannel() <- struct{}{}:
	default:
	}
}

func (a *SessionActor) watchInstructions() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var messages <-chan team.MailMessage
	unwatch := func() {}
	for _, store := range []interface{}{a.stateStore, a.eventStore} {
		if source, release, ok := WatchMailboxAgentControlFirst(ctx, store, a.id); ok {
			messages, unwatch = source, release
			break
		}
	}
	defer unwatch()
	if a.eventBus != nil {
		unsubscribe := a.eventBus.SubscribeCancelable(EventMailboxReceived, func(event runtimeevents.Event) {
			if event.SessionID == a.id {
				a.wakeInstructions()
			}
		})
		defer unsubscribe()
	}
	wake := a.instructionWakeChannel()
	// Retry failed inbox work in this same recipient-owned consumer. There is
	// no second supervisor and no polling while the inbox is healthy/empty.
	var retry <-chan time.Time
	var retryTimer *time.Timer
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	// Subscribe before catch-up; a notification is only a hint and may coalesce.
	a.wakeInstructions()
	for {
		select {
		case <-a.stop:
			return
		case <-a.done:
			return
		case _, ok := <-messages:
			if !ok {
				messages = nil
				continue
			}
		case <-wake:
		case <-retry:
			retry = nil
		}
		consumeErr := a.consumeMailboxSignals(ctx)
		if consumeErr == nil {
			consumeErr = a.drainTriggerTurnMailbox()
		}
		if consumeErr != nil {
			// Do not acknowledge a failed operation or invent a terminal result.
			// A recovered store does not itself emit a notification.
			if retryTimer == nil {
				retryTimer = time.NewTimer(time.Second)
			} else {
				retryTimer.Reset(time.Second)
			}
			retry = retryTimer.C
			continue
		}
		if retryTimer != nil {
			retryTimer.Stop()
			retry = nil
		}
	}
}

func mailboxSignal(message team.MailMessage) string {
	if message.Kind != toolbroker.AgentMailboxSignalKind || !IsAgentControlMailboxMessage(message) {
		return ""
	}
	return agentcontrol.MetadataString(message.Metadata, "signal")
}

// The recipient binds a dispatch when it admits the instruction, not when the
// sender queues it. Each run keeps its own loaded session and therefore echoes
// the identity of the work it actually accepted.
func acceptMailboxDispatch(session *Session, message *team.MailMessage) {
	if session == nil || message == nil {
		return
	}
	session.SetContext(agentcontrol.SessionContextParentTurnID, agentcontrol.MetadataString(message.Metadata, "origin_turn_id"))
	session.SetContext(agentcontrol.SessionContextParentEpisodeID, agentcontrol.MetadataString(message.Metadata, "origin_episode_id"))
	session.SetContext(agentcontrol.SessionContextExecutionGeneration, payloadInt64Value(message.Metadata["execution_generation"]))
}

func appendChildDispatchPayload(payload map[string]interface{}, session *Session) {
	if payload == nil || session == nil {
		return
	}
	if turnID := agentcontrol.ContextString(session, agentcontrol.SessionContextParentTurnID); turnID != "" {
		payload["origin_turn_id"] = turnID
	}
	if episodeID := agentcontrol.ContextString(session, agentcontrol.SessionContextParentEpisodeID); episodeID != "" {
		payload["origin_episode_id"] = episodeID
	}
	if generation := agentcontrol.ContextInt64(session, agentcontrol.SessionContextExecutionGeneration); generation > 0 {
		payload["execution_generation"] = generation
	}
}

func (a *SessionActor) signalConsumedSequence(ctx context.Context) (int64, error) {
	if a.eventStore == nil {
		return 0, nil
	}
	seq, _, err := a.instructionConsumedLedger(ctx, EventAgentSignalConsumed)
	return seq, err
}

func (a *SessionActor) consumeMailboxSignals(ctx context.Context) error {
	after, err := a.signalConsumedSequence(ctx)
	if err != nil {
		return err
	}
	for {
		previous := after
		messages, supported, err := a.listTriggerTurnMailboxMessages(ctx, after)
		if err != nil || !supported {
			return err
		}
		for _, message := range messages {
			if message.SessionMailboxSeq > 0 && message.SessionMailboxSeq <= previous {
				continue
			}
			if message.SessionMailboxSeq > after {
				after = message.SessionMailboxSeq
			}
			signal := mailboxSignal(message)
			if signal == "" {
				continue
			}
			if err := a.consumeMailboxSignal(ctx, message, signal); err != nil {
				return err
			}
			if a.closeRequested.Load() {
				return nil
			}
		}
		if len(messages) == 0 || after == previous {
			return nil
		}
	}
}

func (a *SessionActor) consumeMailboxSignal(ctx context.Context, message team.MailMessage, signal string) error {
	// Fail before changing a run if its instruction cannot be acknowledged.
	if a.eventStore == nil {
		return fmt.Errorf("signal consumer requires a durable event store")
	}
	closeSignal := signal == toolbroker.AgentMailboxSignalClose
	var session *Session
	if a.sessionStore != nil {
		loaded, err := a.loadSession(ctx)
		if err != nil {
			return err
		}
		session = loaded
	}
	// Required direct children record the close intent before cancellation; the
	// recipient owns cancellation and reports the real terminal result.
	preparedClose := false
	if closeSignal && session != nil {
		prepared, err := a.prepareDirectClose(ctx, session, runCancelCauseAgentSessionClose)
		if err != nil {
			return err
		}
		preparedClose = prepared
	}
	if session != nil && session.State == StateClosed {
		if signal == toolbroker.AgentMailboxSignalInterrupt && strings.TrimSpace(message.Body) != "" {
			if err := a.rejectMailboxDispatch(ctx, message); err != nil {
				return err
			}
		}
		if err := a.rejectQueuedMailboxDispatches(ctx); err != nil {
			return err
		}
		if closeSignal {
			if err := a.settleDirectClose(ctx, session, preparedClose, a.closeCancellationEvidence(false), runCancelCauseAgentSessionClose); err != nil {
				return err
			}
		}
		if err := a.recordSignalConsumed(ctx, message, signal, "session closed"); err != nil {
			return err
		}
		a.StopAsync()
		return nil
	}
	closeCancelRequested := false
	switch signal {
	case toolbroker.AgentMailboxSignalClose, toolbroker.AgentMailboxSignalInterrupt:
		var done <-chan struct{}
		if closeSignal {
			done, closeCancelRequested = a.CancelActiveRunForClose(runCancelCauseAgentSessionClose)
		} else {
			done = a.cancelRunFromInbox()
		}
		if done != nil {
			select {
			case <-done:
			case <-a.stop:
				return ErrSessionActorStopped
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		// The owner's return may expose a parked logical turn. Retire it here,
		// in the recipient, rather than asking the sender to inspect it.
		if _, err := a.RetirePendingInteraction(ctx, "agent_signal_"+signal); err != nil {
			return err
		}
		if !closeSignal && strings.TrimSpace(message.Body) != "" {
			followup := toolbroker.BuildAgentMailboxMessage(message.FromAgent, a.id, message.Body, true)
			followup.ID = message.ID + ":followup"
			for _, key := range []string{"origin_turn_id", "origin_episode_id", "execution_generation"} {
				if value, ok := message.Metadata[key]; ok {
					followup.Metadata[key] = value
				}
			}
			if _, err := DeliverMailboxEventFirstDurable(ctx, a.eventStore, a.eventBus, a.id, followup); err != nil {
				return err
			}
		}
	case toolbroker.AgentMailboxSignalResume:
		// Listening is resumed by this receiver's durable catch-up. A resume
		// request is not an approval and cannot revive a completed run.
	case toolbroker.AgentMailboxSignalApprove, toolbroker.AgentMailboxSignalAnswer:
		return a.consumeMailboxDecision(ctx, message, signal)
	default:
		// A malformed instruction must not block later valid messages.
		return a.recordSignalConsumed(ctx, message, signal, "unsupported signal")
	}
	if closeSignal && a.sessionStore != nil {
		if session == nil {
			loaded, err := a.loadSession(ctx)
			if err != nil {
				return err
			}
			session = loaded
		}
		session.State = StateClosed
		if err := a.persistSession(ctx, session); err != nil {
			return err
		}
	}
	if closeSignal {
		if err := a.rejectQueuedMailboxDispatches(ctx); err != nil {
			return err
		}
		if err := a.settleDirectClose(ctx, session, preparedClose, a.closeCancellationEvidence(closeCancelRequested), runCancelCauseAgentSessionClose); err != nil {
			return err
		}
	}
	if err := a.recordSignalConsumed(ctx, message, signal, ""); err != nil {
		return err
	}
	if closeSignal {
		a.StopAsync()
	}
	return nil
}

func (a *SessionActor) recordSignalConsumed(ctx context.Context, message team.MailMessage, signal, rejected string) error {
	if a.eventStore == nil {
		return fmt.Errorf("signal consumer requires a durable event store")
	}
	_, err := a.eventStore.AppendEvent(ctx, runtimeevents.Event{
		Type: EventAgentSignalConsumed, SessionID: a.id,
		Payload: map[string]interface{}{
			"message_id": message.ID, "mailbox_seq": message.SessionMailboxSeq,
			"signal": signal, "source": "recipient_inbox", "rejected": rejected,
		},
	})
	return err
}

// cancelRunFromInbox requests cancellation but never abandons the run or
// publishes an early terminal result. Even an uncooperative provider retains
// its owner until it really returns. Finalizing natural results win arbitration.
func (a *SessionActor) cancelRunFromInbox() <-chan struct{} {
	a.runLifecycleMu.Lock()
	defer a.runLifecycleMu.Unlock()
	a.mu.Lock()
	run := a.activeRun
	if run == nil && a.terminalRun != nil && !a.terminalRun.completed.Load() {
		run = a.terminalRun
	}
	if run == nil {
		a.mu.Unlock()
		return nil
	}
	done := run.finished
	if run.finalizing.Load() {
		a.mu.Unlock()
		return done
	}
	run.interrupted.Store(true)
	cancel, cancelCause := run.cancel, run.cancelCause
	run.cancel, run.cancelCause = nil, nil
	a.mu.Unlock()
	cancelSessionRunCause(cancelCause, cancel, runCancelSourceUserInterrupt)
	return done
}
