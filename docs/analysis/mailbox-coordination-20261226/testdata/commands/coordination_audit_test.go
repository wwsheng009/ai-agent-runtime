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

func TestAuditLocalParkedChild(t *testing.T) {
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
	t.Logf("child has a live lease and a pending grandchild, probe=%v reason=%q result=%+v", liveness, reason, result)
	if result.Attention > 0 {
		t.Logf("attention class=%s", localRequiredWatchAttention(t, ctx, store).ErrorClass)
	}
	require.Equal(t, agentmailbox.RequiredTaskLivenessAlive, liveness)
	require.Zero(t, result.Attention)
}

func TestAuditGoalAfterMailboxResume(t *testing.T) {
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
	t.Logf("driver requested continuation for parked episode=%t", s.goalKickPending.Swap(false))
	emit(chat.EventSessionStart, "second", "running", false, true)
	emit("parent.turn.finalized", "second", "finalized", true, false)
	emit(chat.EventSessionEnd, "second", "finalized", true, false)
	reason, err := goalDriverHostGateReason(s)
	require.NoError(t, err)
	t.Logf("after final event, goal gate=%q continuation requested=%t", reason, s.goalKickPending.Load())
	require.Empty(t, reason)
	require.True(t, s.goalKickPending.Load())
}

func TestAuditWebTurnAfterAttention(t *testing.T) {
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
	t.Logf("web turn status after parent.turn.attention_required=%s", record.Status)
	require.Equal(t, "attention_required", record.Status)
}
