package chat

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestMailboxInstructionsIdleRecipientSeparatesDispatchResults(t *testing.T) {
	h := newTriggerDrainHarness(t)
	// Retain the whole multi-run trace rather than the harness's tiny ring.
	h.store = NewInMemoryRuntimeStore(4096)
	h.actor.stateStore, h.actor.eventStore = h.store, h.store
	ctx := context.Background()
	for i := 1; i <= 6; i++ {
		mail := toolbroker.BuildAgentMailboxMessage("parent", h.session.ID, fmt.Sprintf("dispatch %d", i), true)
		mail.ID = fmt.Sprintf("dispatch-%d", i)
		mail.Metadata["origin_turn_id"] = fmt.Sprintf("parent-turn-%d", i)
		mail.Metadata["execution_generation"] = int64(i)
		_, _, err := h.store.AppendAgentControlMailbox(ctx, h.session.ID, mail)
		require.NoError(t, err)
	}
	h.actor.Start() // No parent-side Submit/Continue/Interrupt is involved.
	require.Eventually(t, func() bool {
		return countEventType(h.events(t), EventSessionEnd) == 6
	}, 5*time.Second, 10*time.Millisecond)
	seen := map[string]int64{}
	for _, event := range h.events(t) {
		if event.Type == EventSessionEnd {
			turn, _ := event.Payload["origin_turn_id"].(string)
			seen[turn] = payloadInt64Value(event.Payload["execution_generation"])
		}
	}
	for i := 1; i <= 6; i++ {
		require.Equal(t, int64(i), seen[fmt.Sprintf("parent-turn-%d", i)])
	}
	require.Len(t, seen, 6)
}

func TestMailboxInstructionsPlainMessageDoesNotStartRun(t *testing.T) {
	h := newTriggerDrainHarness(t)
	mail := toolbroker.BuildAgentMailboxMessage("parent", h.session.ID, "FYI only", false)
	_, _, err := h.store.AppendAgentControlMailbox(context.Background(), h.session.ID, mail)
	require.NoError(t, err)
	h.actor.Start()
	require.Never(t, func() bool {
		return len(h.history(t)) > 0 || countEventType(h.events(t), EventSessionStart) > 0
	}, 150*time.Millisecond, 10*time.Millisecond)
}

func TestMailboxInstructionsSignalCannotAbandonOwnerOrForgeTerminal(t *testing.T) {
	for _, signal := range []string{toolbroker.AgentMailboxSignalClose, toolbroker.AgentMailboxSignalInterrupt} {
		t.Run(signal, func(t *testing.T) {
			h := newTriggerDrainHarness(t)
			runCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run := &sessionRunControl{sessionID: h.session.ID, turnID: "owned-turn", episodeID: "owned-episode", cancel: cancel, finished: make(chan struct{})}
			h.actor.activeRun = run
			h.actor.state = &RuntimeState{SessionID: h.session.ID, Status: SessionRunning,
				CurrentTurnID: run.turnID, CurrentEpisodeID: run.episodeID, TurnPhase: ParentTurnPhaseRunning}
			ctx, timeout := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer timeout()
			mail := toolbroker.BuildAgentSignalMailboxMessage("parent", h.session.ID, signal, "")
			require.ErrorIs(t, h.actor.consumeMailboxSignal(ctx, mail, signal), context.DeadlineExceeded)
			require.ErrorIs(t, runCtx.Err(), context.Canceled)
			require.False(t, run.abandoned.Load())
			require.False(t, run.completed.Load())
			require.Same(t, run, h.actor.activeRun)
			require.Equal(t, "owned-turn", h.actor.State().CurrentTurnID)
			require.Zero(t, countEventType(h.events(t), EventSessionEnd))
			require.Zero(t, countEventType(h.events(t), EventAgentSignalConsumed))
			// Simulate the uncooperative owner finally returning for test cleanup.
			h.actor.releaseSessionRun(run)
			run.complete(SubmitResult{})
		})
	}
}

func TestMailboxInstructionsFinalizingNaturalResultWins(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &sessionRunControl{sessionID: "child", turnID: "turn", cancel: cancel, finished: make(chan struct{})}
	run.finalizing.Store(true)
	actor := &SessionActor{activeRun: run}
	require.Equal(t, (<-chan struct{})(run.finished), actor.cancelRunFromInbox())
	require.NoError(t, ctx.Err())
	require.False(t, run.interrupted.Load())
	require.False(t, run.abandoned.Load())
}

func TestInterruptParkedTurnPublishesExactTurnIdentity(t *testing.T) {
	h := newTriggerDrainHarness(t)
	ctx := context.Background()
	require.NoError(t, h.actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionIdle
		state.CurrentTurnID, state.CurrentEpisodeID = "parked-interrupt-turn", "parked-interrupt-episode"
		state.TurnPhase = ParentTurnPhaseWaiting
		return nil
	}))
	reply := make(chan InterruptOutcome, 1)
	h.actor.handleInterrupt(Interrupt{Ctx: ctx, TurnID: "parked-interrupt-turn", Reply: reply})
	require.Equal(t, InterruptOutcome{ActiveRunCancelled: false}, <-reply)
	event := findEventType(h.events(t), EventSessionInterrupted)
	require.NotNil(t, event)
	require.Equal(t, "parked-interrupt-turn", event.Payload["turn_id"])
	require.Equal(t, true, event.Payload["final"])
}

func TestMailboxInstructionsCloseRetiresParkedTurnAndRejectsQueuedWork(t *testing.T) {
	h := newTriggerDrainHarness(t)
	ctx := context.Background()
	require.NoError(t, h.actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionIdle
		state.CurrentTurnID, state.CurrentEpisodeID = "parked-turn", "parked-episode"
		state.TurnPhase = ParentTurnPhaseWaiting
		return nil
	}))
	mail := toolbroker.BuildAgentMailboxMessage("parent", h.session.ID, "must not run", true)
	mail.ID = "queued-before-close"
	mail.Metadata["origin_turn_id"] = "new-parent-turn"
	mail.Metadata["execution_generation"] = int64(2)
	_, _, err := h.store.AppendAgentControlMailbox(ctx, h.session.ID, mail)
	require.NoError(t, err)
	// Fence the test against the watcher's normal catch-up: the close consumer
	// still retires parked work and returns receiver-owned rejection evidence.
	h.actor.closeRequested.Store(true)
	closeMail := toolbroker.BuildAgentSignalMailboxMessage("parent", h.session.ID, toolbroker.AgentMailboxSignalClose, "")
	require.NoError(t, h.actor.consumeMailboxSignal(ctx, closeMail, toolbroker.AgentMailboxSignalClose))
	ends := []runtimeevents.Event{}
	for _, event := range h.events(t) {
		if event.Type == EventSessionEnd {
			ends = append(ends, event)
		}
	}
	require.Len(t, ends, 2)
	require.Equal(t, "parked-turn", ends[0].Payload["turn_id"])
	require.Equal(t, true, ends[0].Payload["final"])
	require.Equal(t, "new-parent-turn", ends[1].Payload["origin_turn_id"])
	require.EqualValues(t, 2, ends[1].Payload["execution_generation"])
	require.Equal(t, true, ends[1].Payload["trigger_turn_rejected"])
	session, err := h.storage.Load(ctx, h.session.ID)
	require.NoError(t, err)
	require.Equal(t, StateClosed, session.State)
	require.False(t, historyContainsUserText(h.history(t), "must not run"))
	before := countEventType(h.events(t), EventSessionEnd)
	require.NoError(t, h.actor.rejectQueuedMailboxDispatches(ctx))
	require.Equal(t, before, countEventType(h.events(t), EventSessionEnd))
}

func TestMailboxInstructionsClosedRecipientRejectsWithoutReviving(t *testing.T) {
	h := newTriggerDrainHarness(t)
	ctx := context.Background()
	h.session.State = StateClosed
	require.NoError(t, h.storage.Save(ctx, h.session))
	mail := toolbroker.BuildAgentMailboxMessage("parent", h.session.ID, "never revive", true)
	mail.Metadata["origin_turn_id"] = "parent-turn"
	mail.Metadata["execution_generation"] = int64(3)
	_, _, err := h.store.AppendAgentControlMailbox(ctx, h.session.ID, mail)
	require.NoError(t, err)
	h.actor.Start()
	require.Eventually(t, func() bool {
		return countEventType(h.events(t), EventSessionEnd) == 1
	}, time.Second, 10*time.Millisecond)
	require.Zero(t, countEventType(h.events(t), EventSessionStart))
	require.False(t, historyContainsUserText(h.history(t), "never revive"))
}

func TestMailboxInstructionsLedgerPagesPastLongHistory(t *testing.T) {
	h := newTriggerDrainHarness(t)
	h.store = NewInMemoryRuntimeStore(4096)
	h.actor.eventStore = h.store
	ctx := context.Background()
	_, err := h.store.AppendEvent(ctx, runtimeevents.Event{Type: EventAgentSignalConsumed, SessionID: h.session.ID,
		Payload: map[string]interface{}{"mailbox_seq": int64(17)}})
	require.NoError(t, err)
	for i := 0; i < 1200; i++ {
		_, err = h.store.AppendEvent(ctx, runtimeevents.Event{Type: "noise", SessionID: h.session.ID})
		require.NoError(t, err)
	}
	seq, err := h.actor.signalConsumedSequence(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 17, seq)
}

type instructionFailEventStore struct {
	EventStore
	appendErr error
}

func (s *instructionFailEventStore) AppendEvent(ctx context.Context, event runtimeevents.Event) (int64, error) {
	if s.appendErr != nil {
		return 0, s.appendErr
	}
	return s.EventStore.AppendEvent(ctx, event)
}

func TestMailboxInstructionsParkedRetirementKeepsStateWhenTerminalAppendFails(t *testing.T) {
	h := newTriggerDrainHarness(t)
	ctx := context.Background()
	require.NoError(t, h.actor.updateState(ctx, func(state *RuntimeState) error {
		state.CurrentTurnID, state.CurrentEpisodeID = "parked", "episode"
		state.TurnPhase = ParentTurnPhaseWaiting
		state.PendingQuestion = &UserQuestionRequest{ID: "question", Required: true}
		return nil
	}))
	failed := &instructionFailEventStore{EventStore: h.store, appendErr: fmt.Errorf("terminal store unavailable")}
	h.actor.eventStore = failed
	reply := make(chan retirePendingInteractionResult, 1)
	h.actor.handleRetirePendingInteraction(RetirePendingInteraction{Ctx: ctx, Reason: "close", Reply: reply})
	result := <-reply
	require.ErrorIs(t, result.err, failed.appendErr)
	require.False(t, result.canceledTurn)
	require.Equal(t, "parked", h.actor.State().CurrentTurnID)
	require.NotNil(t, h.actor.State().PendingQuestion)
	require.Zero(t, countEventType(h.events(t), EventSessionEnd))
	failed.appendErr = nil
	h.actor.handleRetirePendingInteraction(RetirePendingInteraction{Ctx: ctx, Reason: "close", Reply: reply})
	result = <-reply
	require.NoError(t, result.err)
	require.True(t, result.canceledTurn)
	require.Empty(t, h.actor.State().CurrentTurnID)
	require.Nil(t, h.actor.State().PendingQuestion)
	require.Equal(t, 1, countEventType(h.events(t), EventSessionEnd))
}

func TestMailboxInstructionsPreparationFailureStillReportsDispatch(t *testing.T) {
	h := newTriggerDrainHarness(t)
	h.actor.prepareRun = func(context.Context, *Session, bool) error { return fmt.Errorf("preparation failed") }
	mail := toolbroker.BuildAgentMailboxMessage("parent", h.session.ID, "work accepted before preparation", true)
	mail.Metadata["origin_turn_id"], mail.Metadata["execution_generation"] = "parent-turn", int64(4)
	_, _, err := h.store.AppendAgentControlMailbox(context.Background(), h.session.ID, mail)
	require.NoError(t, err)
	h.actor.Start()
	require.Eventually(t, func() bool { return countEventType(h.events(t), EventSessionEnd) == 1 }, time.Second, 10*time.Millisecond)
	end := findEventType(h.events(t), EventSessionEnd)
	require.Equal(t, "failed", ChildCompletionStatus(*end))
	require.Equal(t, "parent-turn", end.Payload["origin_turn_id"])
	require.EqualValues(t, 4, end.Payload["execution_generation"])
	require.Equal(t, true, end.Payload["startup"])
	require.Equal(t, true, end.Payload["final"])
	require.Eventually(t, func() bool { return !h.actor.RunInFlight() }, time.Second, time.Millisecond)
}

func TestMailboxInstructionsCloseCancelsActualRecipientRun(t *testing.T) {
	actor, provider := newBackgroundReceiptActor(t)
	store := actor.stateStore.(*InMemoryRuntimeStore)
	actor.eventStore, actor.triggerTurnDrain = store, true
	ctx := context.Background()
	mail := toolbroker.BuildAgentMailboxMessage("parent", actor.id, "wait in provider", true)
	mail.Metadata["origin_turn_id"], mail.Metadata["execution_generation"] = "parent-turn", int64(5)
	_, _, err := store.AppendAgentControlMailbox(ctx, actor.id, mail)
	require.NoError(t, err)
	actor.Start()
	select {
	case <-provider.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the recipient did not admit its own mailbox dispatch")
	}
	closeMail := toolbroker.BuildAgentSignalMailboxMessage("parent", actor.id, toolbroker.AgentMailboxSignalClose, "")
	_, _, err = store.AppendAgentControlMailbox(ctx, actor.id, closeMail)
	require.NoError(t, err)
	require.Eventually(t, actor.IsStopped, 3*time.Second, 10*time.Millisecond)
	events, err := store.ListEvents(ctx, actor.id, 0, 0)
	require.NoError(t, err)
	require.Equal(t, 1, countEventType(events, EventSessionEnd))
	require.Equal(t, 1, countEventType(events, EventAgentSignalConsumed))
	end := findEventType(events, EventSessionEnd)
	require.Equal(t, string(SessionStopped), ChildCompletionStatus(*end))
	require.Equal(t, "parent-turn", end.Payload["origin_turn_id"])
	require.EqualValues(t, 5, end.Payload["execution_generation"])
	session, err := actor.sessionStore.Load(ctx, actor.id)
	require.NoError(t, err)
	require.Equal(t, StateClosed, session.State)
}

func TestMailboxInstructionsSQLiteClosedRejectionsRemainConsumed(t *testing.T) {
	h := newTriggerDrainHarness(t)
	store, err := NewSQLiteRuntimeStore(&RuntimeStoreConfig{Path: filepath.Join(t.TempDir(), "instructions.sqlite")})
	require.NoError(t, err)
	t.Cleanup(func() { h.actor.Stop(); _ = store.Close() })
	h.actor.stateStore, h.actor.eventStore = store, store
	ctx := context.Background()
	h.session.State = StateClosed
	require.NoError(t, h.storage.Save(ctx, h.session))
	for i := 1; i <= 3; i++ {
		mail := toolbroker.BuildAgentMailboxMessage("parent", h.session.ID, "closed work", true)
		mail.ID = fmt.Sprintf("closed-%d", i)
		mail.Metadata["origin_turn_id"], mail.Metadata["execution_generation"] = "parent-turn", int64(i)
		_, _, err := store.AppendAgentControlMailbox(ctx, h.session.ID, mail)
		require.NoError(t, err)
	}
	h.actor.Start()
	require.Eventually(t, h.actor.IsStopped, 3*time.Second, 10*time.Millisecond)
	events, err := store.ListEvents(ctx, h.session.ID, 0, 100)
	require.NoError(t, err)
	require.Equal(t, 3, countEventType(events, EventSessionEnd))
	require.Zero(t, countEventType(events, EventSessionStart))
	// Recovery reads durable terminal evidence, not an in-memory child status.
	recovered := &SessionActor{id: h.session.ID, stateStore: store, eventStore: store}
	require.NoError(t, recovered.rejectQueuedMailboxDispatches(ctx))
	events, err = store.ListEvents(ctx, h.session.ID, 0, 100)
	require.NoError(t, err)
	require.Equal(t, 3, countEventType(events, EventSessionEnd))
}
