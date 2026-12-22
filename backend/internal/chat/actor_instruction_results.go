package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// Admission can succeed before preparation or a startup cancellation fails the
// run. The recipient must report that result too; an acceptance receipt must
// not become a required task that can never produce a mailbox terminal.
func (a *SessionActor) publishRunStartupFailure(session *Session, run *sessionRunControl, err error) {
	if run == nil || !run.terminalEventPublished.CompareAndSwap(false, true) {
		return
	}
	payload := map[string]interface{}{
		"turn_id": run.turnID, "final": true, "success": false, "error": err.Error(),
		"status": "failed", "startup": true,
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		payload["status"] = SessionStopped
		payload["cancel_reason"] = err.Error()
	}
	appendChildDispatchPayload(payload, session)
	annotateLogicalTurnPayload(payload, run.episodeID, ParentTurnPhaseCanceled)
	a.publish(runtimeevents.Event{Type: EventSessionEnd, TraceID: run.turnID, Payload: payload})
}

// publishInboxEvent acknowledges recipient-owned work only after its evidence is
// durable. A notification must never make a failed append look successful.
func (a *SessionActor) publishInboxEvent(ctx context.Context, event runtimeevents.Event) error {
	if a.eventStore == nil {
		return fmt.Errorf("inbox consumer requires a durable event store")
	}
	event.SessionID = a.id
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	seq, err := a.eventStore.AppendEvent(ctx, event)
	if err != nil {
		return err
	}
	if event.Payload == nil {
		event.Payload = map[string]interface{}{}
	}
	event.Payload["seq"] = seq
	if a.eventBus != nil {
		a.eventBus.Publish(event)
	}
	return nil
}

// A closed recipient, not the sending parent, rejects work it cannot admit.
// The terminal event doubles as the trigger consumption ledger entry so a
// restart cannot silently revive the instruction.
func (a *SessionActor) rejectMailboxDispatch(ctx context.Context, message team.MailMessage) error {
	payload := map[string]interface{}{
		"turn_id": "mailbox:" + message.ID, "final": true, "success": false,
		"status": SessionStopped, "error": "session closed before dispatch admission",
		"cancel_reason": "agent_session_closed", "mailbox_seq": message.SessionMailboxSeq,
		"message_ids":           []string{message.ID},
		"trigger_turn_rejected": MailboxMessageRequestsTriggerTurn(message),
	}
	identity := &Session{}
	acceptMailboxDispatch(identity, &message)
	appendChildDispatchPayload(payload, identity)
	annotateLogicalTurnPayload(payload, "", ParentTurnPhaseCanceled)
	return a.publishInboxEvent(ctx, runtimeevents.Event{Type: EventSessionEnd, Payload: payload})
}

func (a *SessionActor) rejectQueuedMailboxDispatches(ctx context.Context) error {
	after, consumed, err := a.triggerTurnConsumedLedger(ctx)
	if err != nil {
		return err
	}
	for {
		messages, supported, err := a.listTriggerTurnMailboxMessages(ctx, after)
		if err != nil || !supported {
			return err
		}
		for _, message := range selectTriggerTurnMessages(messages, consumed, after) {
			if err := a.rejectMailboxDispatch(ctx, message); err != nil {
				return err
			}
		}
		next := after
		for _, message := range messages {
			if message.SessionMailboxSeq > next {
				next = message.SessionMailboxSeq
			}
		}
		if next == after {
			return nil
		}
		after = next
	}
}
