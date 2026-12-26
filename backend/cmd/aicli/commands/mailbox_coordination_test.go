package commands

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/goal"
)

func TestLocalRequiredTaskParkedChild(t *testing.T) {
	ctx := t.Context()
	store := agentmailbox.NewMemoryStore()
	host, states := newLocalRequiredWatchdogHost(t, store)
	key := registerLocalRequiredWatch(t, store, 1)
	_, err := store.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{ParentSessionID: key.TaskID, OriginTurnID: "nested", TaskID: "grandchild"})
	require.NoError(t, err)
	require.NoError(t, states.SaveState(ctx, &chat.RuntimeState{
		SessionID: key.TaskID, Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseWaiting,
		CurrentTurnID: "nested", CurrentEpisodeID: "episode",
	}))
	_, err = states.AcquireLease(ctx, chat.LeaseRequest{SessionID: key.TaskID, OwnerID: "live", TTL: time.Minute, Now: time.Now().UTC()})
	require.NoError(t, err)
	installLocalRequiredWatchActor(t, host)
	require.NoError(t, host.SessionHub.WakeMailbox(key.TaskID))
	primeLocalRequiredWatch(t, store, key, 2)
	result, err := host.reconcileLocalRequiredTasks(ctx)
	require.NoError(t, err)
	liveness, reason, err := host.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: key.TaskID})
	require.NoError(t, err)
	require.Empty(t, reason)
	require.Equal(t, agentmailbox.RequiredTaskLivenessAlive, liveness)
	require.Zero(t, result.Attention)

	require.NoError(t, states.SaveState(ctx, &chat.RuntimeState{
		SessionID: key.TaskID, Status: chat.SessionIdle, TurnPhase: chat.ParentTurnPhaseWaiting,
		CurrentTurnID: "no-downstream", CurrentEpisodeID: "episode",
	}))
	liveness, _, err = host.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: key.TaskID})
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessIdle, liveness)
}

func TestGoalDriverAfterMailboxResume(t *testing.T) {
	s, cleanup := newGoalAutoContinueTestSession(t, goal.StatusActive)
	defer cleanup()
	s.goalDriverEnabled = true
	s.ChatExecutor = &aicliActorChatExecutor{}
	s.LocalRuntimeHost = &localChatRuntimeHost{ToolSurface: wrapGoalToolSurface(s, nil)}
	ok, err := shouldAutoContinueActiveGoal(s)
	require.NoError(t, err)
	require.True(t, ok)
	bridge := newChatRuntimeEventBridge(s)
	bridge.setPrimarySessionID(s.RuntimeSession.ID)
	bridge.startProcessor()
	t.Cleanup(bridge.Shutdown)
	emit := func(kind, episode, phase string, final bool, resume bool) {
		e := events.Event{Type: kind, SessionID: s.RuntimeSession.ID, Timestamp: time.Now().UTC(),
			Payload: map[string]any{"turn_id": "audit", "episode_id": episode, "turn_phase": phase, "final": final, "success": final, "mailbox_resume": resume}}
		bridge.Handle(e)
		if kind == chat.EventSessionEnd {
			observeGoalDriverTerminal(s, e)
		}
		require.True(t, bridge.WaitForCurrentEvents(3*time.Second))
	}
	bridge.BeginRun()
	emit(chat.EventSessionStart, "first", "running", false, false)
	emit("parent.turn.waiting", "first", "waiting", false, false)
	emit(chat.EventSessionEnd, "first", "waiting", false, false)
	// Mirrors the foreground executor returning a WaitingForMailbox result.
	s.actorTurnWaitingForMailbox.Store(true)
	bridge.EndRun()
	require.False(t, s.goalKickPending.Load(), "parked episode must not schedule a continuation")
	emit(chat.EventSessionStart, "second", "running", false, true)
	emit("parent.turn.finalized", "second", "finalized", true, false)
	emit(chat.EventSessionEnd, "second", "finalized", true, false)
	reason, err := goalDriverHostGateReason(s)
	require.NoError(t, err)
	require.Empty(t, reason)
	require.True(t, s.goalKickPending.Load())
	s.goalKickPending.Store(false)
	emit(chat.EventSessionEnd, "second", "finalized", true, false)
	require.False(t, s.goalKickPending.Load())
	bridge.Handle(events.Event{Type: chat.EventSessionStart, SessionID: s.RuntimeSession.ID, Payload: map[string]any{"turn_id": "new"}})
	bridge.Handle(events.Event{Type: "parent.turn.waiting", SessionID: s.RuntimeSession.ID, Payload: map[string]any{"turn_id": "new"}})
	emit(chat.EventSessionEnd, "second", "finalized", true, false)
	require.True(t, s.actorTurnWaitingForMailbox.Load(), "late terminal must not clear the successor's wait")
}

func TestChatWebTurnRecorderAfterAttention(t *testing.T) {
	session, bus := newTurnRecorderTestSession(t)
	ensureChatWebTurnRecorder(session)
	send := func(kind, phase string) {
		bus.Publish(events.Event{Type: kind, SessionID: "session_t",
			Payload: map[string]any{"turn_id": "audit-web", "turn_phase": phase, "final": false}})
	}
	send(chat.EventSessionStart, "running")
	send(chat.EventSessionEnd, "waiting")
	require.Equal(t, "waiting", recorderForSession(session).lookup("audit-web").Status)
	send("parent.turn.attention_required", "attention_required")
	record := recorderForSession(session).lookup("audit-web")
	require.Equal(t, "attention_required", record.Status)
	require.Empty(t, record.FinishedAt)
	send(chat.EventSessionStart, "running")
	require.Equal(t, "running", recorderForSession(session).lookup("audit-web").Status)
	send("parent.turn.finalized", "finalized")
	require.Equal(t, "completed", recorderForSession(session).lookup("audit-web").Status)
	send("parent.turn.waiting", "waiting")
	require.Equal(t, "completed", recorderForSession(session).lookup("audit-web").Status)
}
