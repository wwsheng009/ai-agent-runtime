package chat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func queueDecisionSignal(t *testing.T, h *triggerDrainHarness, mail team.MailMessage) {
	t.Helper()
	// Exercise the JSON metadata shape returned by durable storage, not only
	// the builder's in-memory json.RawMessage representation.
	raw, err := json.Marshal(mail)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &mail))
	_, _, err = h.store.AppendAgentControlMailbox(context.Background(), h.session.ID, mail)
	require.NoError(t, err)
}

func TestMailboxInstructionsApprovalDecisionResolvesRecipientWaiter(t *testing.T) {
	h := newTriggerDrainHarness(t)
	ctx := context.Background()
	require.NoError(t, h.actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionWaitingApproval
		state.PendingApproval = &ApprovalRequest{ID: "approval"}
		return nil
	}))
	waiter := h.actor.registerApprovalWaiter("approval")
	defer h.actor.unregisterApprovalWaiter("approval")
	queueDecisionSignal(t, h, toolbroker.BuildAgentApprovalMailboxMessage("parent", h.session.ID, "approval", true, json.RawMessage(`{"command":"safe"}`)))
	h.actor.Start()
	select {
	case response := <-waiter:
		require.True(t, response.Allowed)
		require.JSONEq(t, `{"command":"safe"}`, string(response.PatchedArgs))
	case <-time.After(time.Second):
		t.Fatal("recipient did not apply durable approval signal")
	}
	require.Eventually(t, func() bool {
		return countEventType(h.events(t), EventAgentSignalConsumed) == 1
	}, time.Second, time.Millisecond)
	require.Nil(t, h.actor.State().PendingApproval)
	require.Zero(t, countEventType(h.events(t), EventSessionStart), "decision must not dispatch another task")
	require.Equal(t, "", findEventType(h.events(t), EventAgentSignalConsumed).Payload["rejected"])
}

func TestMailboxInstructionsInvalidApprovalDoesNotBlockValidDecision(t *testing.T) {
	h := newTriggerDrainHarness(t)
	require.NoError(t, h.actor.updateState(context.Background(), func(state *RuntimeState) error {
		state.Status = SessionWaitingApproval
		state.PendingApproval = &ApprovalRequest{ID: "approval"}
		return nil
	}))
	waiter := h.actor.registerApprovalWaiter("approval")
	defer h.actor.unregisterApprovalWaiter("approval")
	badAllow := toolbroker.BuildAgentApprovalMailboxMessage("parent", h.session.ID, "approval", true, nil)
	badAllow.Metadata["allow"] = "true"
	badArgs := toolbroker.BuildAgentApprovalMailboxMessage("parent", h.session.ID, "approval", true, nil)
	badArgs.Metadata["patched_args"] = []interface{}{"not an object"}
	for _, mail := range []team.MailMessage{
		badAllow, badArgs,
		toolbroker.BuildAgentApprovalMailboxMessage("parent", h.session.ID, "", true, nil),
		toolbroker.BuildAgentApprovalMailboxMessage("parent", h.session.ID, "stale", true, nil),
		toolbroker.BuildAgentApprovalMailboxMessage("parent", h.session.ID, "approval", false, nil),
	} {
		queueDecisionSignal(t, h, mail)
	}
	h.actor.Start()
	select {
	case response := <-waiter:
		require.False(t, response.Allowed, "only the valid denial may reach the waiter")
	case <-time.After(time.Second):
		t.Fatal("invalid decision blocked the later valid signal")
	}
	require.Eventually(t, func() bool {
		return countEventType(h.events(t), EventAgentSignalConsumed) == 5
	}, time.Second, time.Millisecond)
	rejected := 0
	for _, event := range h.events(t) {
		if event.Type == EventAgentSignalConsumed && event.Payload["rejected"] != "" {
			rejected++
		}
	}
	require.Equal(t, 4, rejected)
	require.Zero(t, countEventType(h.events(t), EventSessionStart))
}

func TestMailboxInstructionsAnswerDecisionValidatesAndResolvesRecipientWaiter(t *testing.T) {
	h := newTriggerDrainHarness(t)
	require.NoError(t, h.actor.updateState(context.Background(), func(state *RuntimeState) error {
		state.Status = SessionWaitingInput
		state.PendingQuestion = &UserQuestionRequest{ID: "question", Required: true}
		return nil
	}))
	waiter := h.actor.registerQuestionWaiter("question")
	defer h.actor.unregisterQuestionWaiter("question")
	for _, mail := range []team.MailMessage{
		toolbroker.BuildAgentAnswerMailboxMessage("parent", h.session.ID, "", "invalid"),
		toolbroker.BuildAgentAnswerMailboxMessage("parent", h.session.ID, "stale", "invalid"),
		toolbroker.BuildAgentAnswerMailboxMessage("parent", h.session.ID, "question", ""),
		toolbroker.BuildAgentAnswerMailboxMessage("parent", h.session.ID, "question", "use staging"),
	} {
		queueDecisionSignal(t, h, mail)
	}
	h.actor.Start()
	select {
	case response := <-waiter:
		require.NoError(t, response.Err)
		require.Equal(t, "use staging", response.Answer)
	case <-time.After(time.Second):
		t.Fatal("recipient did not apply the later valid answer")
	}
	require.Eventually(t, func() bool {
		return countEventType(h.events(t), EventAgentSignalConsumed) == 4
	}, time.Second, time.Millisecond)
	require.Nil(t, h.actor.State().PendingQuestion)
	require.Equal(t, 1, countEventType(h.events(t), EventQuestionAnswered))
	require.Zero(t, countEventType(h.events(t), EventSessionStart))
}

func TestMailboxInstructionsClosedRecipientRejectsDecisions(t *testing.T) {
	for _, signal := range []string{toolbroker.AgentMailboxSignalApprove, toolbroker.AgentMailboxSignalAnswer} {
		t.Run(signal, func(t *testing.T) {
			h := newTriggerDrainHarness(t)
			h.session.State = StateClosed
			require.NoError(t, h.storage.Save(context.Background(), h.session))
			mail := toolbroker.BuildAgentApprovalMailboxMessage("parent", h.session.ID, "approval", true, nil)
			if signal == toolbroker.AgentMailboxSignalAnswer {
				mail = toolbroker.BuildAgentAnswerMailboxMessage("parent", h.session.ID, "question", "late")
			}
			require.NoError(t, h.actor.consumeMailboxSignal(context.Background(), mail, signal))
			require.Equal(t, "session closed", findEventType(h.events(t), EventAgentSignalConsumed).Payload["rejected"])
			require.Zero(t, countEventType(h.events(t), EventApprovalResolved))
			require.Zero(t, countEventType(h.events(t), EventQuestionAnswered))
			require.Zero(t, countEventType(h.events(t), EventSessionStart))
		})
	}
}

func TestMailboxInstructionsDecisionFailureRemainsUnacknowledged(t *testing.T) {
	h := newTriggerDrainHarness(t)
	h.actor.Stop()
	mail := toolbroker.BuildAgentAnswerMailboxMessage("parent", h.session.ID, "question", "answer")
	require.ErrorIs(t, h.actor.consumeMailboxDecision(context.Background(), mail, toolbroker.AgentMailboxSignalAnswer), ErrSessionActorStopped)
	require.Zero(t, countEventType(h.events(t), EventAgentSignalConsumed))
}

func TestMailboxInstructionsDecisionRejectionRequiresDurableAck(t *testing.T) {
	h := newTriggerDrainHarness(t)
	storeErr := errors.New("event store unavailable")
	h.actor.eventStore = &instructionFailEventStore{EventStore: h.store, appendErr: storeErr}
	mail := toolbroker.BuildAgentAnswerMailboxMessage("parent", h.session.ID, "", "invalid")
	require.ErrorIs(t, h.actor.consumeMailboxDecision(context.Background(), mail, toolbroker.AgentMailboxSignalAnswer), storeErr)
	require.Zero(t, countEventType(h.events(t), EventAgentSignalConsumed))
}
