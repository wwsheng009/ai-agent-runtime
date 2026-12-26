package chat

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func parkDirectTasks(t *testing.T, a *SessionActor, m agentmailbox.DirectExecutionBindingStore, n int) string {
	t.Helper()
	ctx := t.Context()
	turn := "parked-turn"
	for i := 1; i <= n; i++ {
		_, err := m.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{ParentSessionID: a.id, OriginTurnID: turn, TaskID: fmt.Sprint(i)})
		require.NoError(t, err)
	}
	result, err := a.SubmitPrompt(agent.WithTurnID(ctx, turn), "dispatch", nil, SubmitPromptOption{TurnIDSelected: func(string) {}})
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)
	require.Equal(t, turn, result.TurnID)
	return turn
}

func reportDirectTask(t *testing.T, a *SessionActor, m *agentmailbox.MemoryStore, turn string, i int) {
	t.Helper()
	task := fmt.Sprint(i)
	_, _, err := m.Append(t.Context(), agentmailbox.Message{ParentSessionID: a.id, OriginTurnID: turn, ExecutionGeneration: 1,
		TaskID: task, ChildID: task, MessageID: "terminal-" + task, Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted,
		Summary: "done " + task, CreatedAt: time.Now().UTC()})
	require.NoError(t, err)
	a.notifyMailboxWake(team.MailMessage{Kind: "terminal"})
}

func TestMailboxWakeLimit(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := parkDirectTasks(t, a, m, mailboxWakeLimit+1)
	for i := 1; i <= mailboxWakeLimit; i++ {
		reportDirectTask(t, a, m, turn, i)
		require.Eventually(t, func() bool {
			seq, _ := m.Cursor(t.Context(), a.id, agentmailbox.ConsumerParent)
			return seq == int64(i) && a.State().TurnPhase == ParentTurnPhaseWaiting && a.activeRunTurnID() == ""
		}, 5*time.Second, 10*time.Millisecond, "report %d", i)
	}
	reportDirectTask(t, a, m, turn, mailboxWakeLimit+1)
	require.Eventually(t, func() bool {
		s := a.State()
		return s.TurnPhase == ParentTurnPhaseAttention && s.LastRunTerminalReason == "mailbox_wake_blocked"
	}, 3*time.Second, 10*time.Millisecond)
	cursor, err := m.Cursor(t.Context(), a.id, agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Equal(t, int64(mailboxWakeLimit), cursor)
	result, err := a.SubmitPrompt(t.Context(), "read the remaining reports", nil)
	require.NoError(t, err)
	require.True(t, result.Success)
	cursor, err = m.Cursor(t.Context(), a.id, agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Equal(t, int64(mailboxWakeLimit+1), cursor)
}

type failAttentionWrites struct {
	RuntimeStateStore
	failures atomic.Int32
}

func (s *failAttentionWrites) SaveState(ctx context.Context, v *RuntimeState) error {
	if v.TurnPhase == ParentTurnPhaseAttention && s.failures.Add(1) <= 3 {
		return errors.New("transient write failure")
	}
	return s.RuntimeStateStore.SaveState(ctx, v)
}

func reportChildApproval(t *testing.T, a *SessionActor, m *agentmailbox.MemoryStore, turn string, resolved bool) {
	t.Helper()
	build := agentmailboxadapter.AttentionReport
	event := EventApprovalRequested
	if resolved {
		build = agentmailboxadapter.AttentionResolutionReport
		event = EventApprovalResolved
	}
	msg, ok, err := build(a.id, "1", "1", "child", turn, event, map[string]any{"request_id": "r", "execution_generation": int64(1)}, time.Now().UTC())
	require.NoError(t, err)
	require.True(t, ok)
	_, _, err = m.Append(t.Context(), msg)
	require.NoError(t, err)
}

func TestMailboxAttentionWriteRecovery(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	stub := &failAttentionWrites{RuntimeStateStore: a.stateStore}
	a.stateStore = stub
	turn := parkDirectTasks(t, a, m, 1)
	reportChildApproval(t, a, m, turn, false)
	require.Eventually(t, func() bool { return stub.failures.Load() >= 3 }, 3*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return a.State().TurnPhase == ParentTurnPhaseAttention }, 3*time.Second, 10*time.Millisecond)
}

func TestMailboxResolvedApproval(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := parkDirectTasks(t, a, m, 1)
	reportChildApproval(t, a, m, turn, false)
	require.Eventually(t, func() bool { return a.State().TurnPhase == ParentTurnPhaseAttention }, 3*time.Second, 10*time.Millisecond)
	reportChildApproval(t, a, m, turn, true)
	require.Eventually(t, func() bool { return a.State().TurnPhase == ParentTurnPhaseWaiting }, 3*time.Second, 10*time.Millisecond)
	reportDirectTask(t, a, m, turn, 1)
	require.Eventually(t, func() bool { return a.State().FinalizedTurnID == turn }, 4*time.Second, 10*time.Millisecond)
}

func TestMailboxNewInputWhileWaiting(t *testing.T) {
	a, m, states := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := parkDirectTasks(t, a, m, 1)
	result, err := a.SubmitPrompt(t.Context(), "any updates?", nil)
	require.NoError(t, err)
	require.NotEqual(t, turn, result.TurnID)
	require.Equal(t, result.TurnID, a.State().FinalizedTurnID)
	reportDirectTask(t, a, m, turn, 1)
	events, err := states.ListEvents(t.Context(), a.id, 0, 64)
	require.NoError(t, err)
	for _, event := range events {
		if event.Payload["turn_id"] == turn && event.Type == "parent.turn.canceled" {
			require.Equal(t, true, event.Payload["final"])
			require.Equal(t, result.TurnID, event.Payload["replacement_turn_id"])
			return
		}
	}
	t.Fatal("first turn has no finalization, cancellation or interruption event")
}

func TestMailboxOldWatchExitsOverNewWait(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	entered, release := make(chan struct{}), make(chan struct{})
	var enabled atomic.Bool
	a.agent.ParentCoordinator().Required = func(ctx context.Context, session, turn string) ([]string, error) {
		if turn == "parked-turn" && enabled.CompareAndSwap(true, false) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return m.ListRequiredTasks(ctx, session, turn)
	}
	old := parkDirectTasks(t, a, m, 1)
	enabled.Store(true)
	a.notifyMailboxWake(team.MailMessage{Kind: "terminal"})
	unblocked := false
	defer func() {
		if !unblocked {
			close(release)
		}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("old watcher did not start")
	}
	reportChildApproval(t, a, m, old, false)
	next := "next-turn"
	_, err := m.RegisterDirectRequiredTask(t.Context(), agentmailbox.DirectExecutionKey{ParentSessionID: a.id, OriginTurnID: next, TaskID: "2"})
	require.NoError(t, err)
	result, err := a.SubmitPrompt(agent.WithTurnID(t.Context(), next), "next task", nil, SubmitPromptOption{TurnIDSelected: func(string) {}})
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)
	require.Equal(t, next, result.TurnID)
	a.activeRunWG.Wait()
	require.True(t, a.mailboxBudget.watching.Load())
	close(release)
	unblocked = true
	reportDirectTask(t, a, m, next, 2)
	require.Eventually(t, func() bool { return a.State().FinalizedTurnID == next }, 4*time.Second, 10*time.Millisecond)
}

func TestMailboxAttentionBeforePark(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	reportChildApproval(t, a, m, "parked-turn", false)
	turn := parkDirectTasks(t, a, m, 1)
	require.Equal(t, ParentTurnPhaseAttention, a.State().TurnPhase)
	reportChildApproval(t, a, m, turn, true)
	reportDirectTask(t, a, m, turn, 1)
	require.Eventually(t, func() bool { return a.State().FinalizedTurnID == turn }, 4*time.Second, 10*time.Millisecond)
}

func TestMailboxStalledCursorDoesNotSpin(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := parkDirectTasks(t, a, m, 1)
	a.mailboxBudget.record(&mailboxWake{turnID: turn, seq: 1})
	reportDirectTask(t, a, m, turn, 1)
	require.Eventually(t, func() bool { return a.State().LastRunTerminalReason == "mailbox_cursor_stalled" }, 3*time.Second, 10*time.Millisecond)
	require.Empty(t, a.State().FinalizedTurnID)
}

func TestMailboxInteractionNeedsMatchingResolution(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := parkDirectTasks(t, a, m, 1)
	reportChildApproval(t, a, m, turn, false)
	require.Eventually(t, func() bool { return a.State().TurnPhase == ParentTurnPhaseAttention }, 3*time.Second, 10*time.Millisecond)
	for _, identity := range []struct {
		request string
		gen     int64
		origin  string
	}{{"other", 1, turn}, {"r", 2, turn}, {"r", 1, "old-turn"}} {
		msg, ok, err := agentmailboxadapter.AttentionResolutionReport(a.id, "1", "1", "child", identity.origin,
			EventApprovalResolved, map[string]any{"request_id": identity.request, "execution_generation": identity.gen}, time.Now().UTC())
		require.NoError(t, err)
		require.True(t, ok)
		_, _, err = m.Append(t.Context(), msg)
		require.NoError(t, err)
		require.NoError(t, a.checkWaitingMailbox(a.State()))
		require.Equal(t, ParentTurnPhaseAttention, a.State().TurnPhase)
	}
	reportChildApproval(t, a, m, turn, true)
	require.Eventually(t, func() bool { return a.State().TurnPhase == ParentTurnPhaseWaiting }, 3*time.Second, 10*time.Millisecond)
}
