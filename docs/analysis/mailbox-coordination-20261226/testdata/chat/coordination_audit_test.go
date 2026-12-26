package chat

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func auditPark(t *testing.T, a *SessionActor, m agentmailbox.DirectExecutionBindingStore, n int) string {
	t.Helper()
	ctx := t.Context()
	turn := "audit-turn"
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

func auditReport(t *testing.T, a *SessionActor, m *agentmailbox.MemoryStore, turn string, i int) {
	t.Helper()
	task := fmt.Sprint(i)
	_, _, err := m.Append(t.Context(), agentmailbox.Message{ParentSessionID: a.id, OriginTurnID: turn, ExecutionGeneration: 1,
		TaskID: task, ChildID: task, MessageID: "terminal-" + task, Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted,
		Summary: "done " + task, CreatedAt: time.Now().UTC()})
	require.NoError(t, err)
	a.notifyMailboxWake(team.MailMessage{Kind: "terminal"})
}

func auditObserve(t *testing.T, a *SessionActor, m *agentmailbox.MemoryStore, turn string) {
	t.Helper()
	s := a.State()
	d, err := a.agent.ParentTurnDecision(t.Context(), a.id, turn)
	require.NoError(t, err)
	cursor, err := m.Cursor(t.Context(), a.id, agentmailbox.ConsumerParent)
	require.NoError(t, err)
	t.Logf("phase=%s status=%s current=%s finalized=%s reason=%s cursor=%d gate=%s pending=%v missing=%v wake=%d watcher=%v", s.TurnPhase, s.Status, s.CurrentTurnID, s.FinalizedTurnID, s.LastRunTerminalReason, cursor, d.Reason, d.Pending, d.MissingResults, d.WakeSeq, a.mailboxBudget.watching.Load())
}

func TestAuditWakeLimit(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := auditPark(t, a, m, mailboxWakeLimit+1)
	for i := 1; i <= mailboxWakeLimit; i++ {
		auditReport(t, a, m, turn, i)
		require.Eventually(t, func() bool {
			seq, _ := m.Cursor(t.Context(), a.id, agentmailbox.ConsumerParent)
			return seq == int64(i) && a.State().TurnPhase == ParentTurnPhaseWaiting && a.activeRunTurnID() == ""
		}, 5*time.Second, 10*time.Millisecond, "report %d", i)
	}
	auditReport(t, a, m, turn, mailboxWakeLimit+1)
	time.Sleep(4 * mailboxWaitPollInterval)
	auditObserve(t, a, m, turn)
	s := a.State()
	require.True(t, s.FinalizedTurnID == turn || (s.TurnPhase == ParentTurnPhaseAttention && s.LastRunTerminalReason != ""),
		"unconsumed terminal must resume or produce an actionable error")
}

type auditFailState struct {
	RuntimeStateStore
	failures atomic.Int32
}

func (s *auditFailState) SaveState(ctx context.Context, v *RuntimeState) error {
	if v.TurnPhase == ParentTurnPhaseAttention && s.failures.Add(1) <= 3 {
		return errors.New("transient write failure")
	}
	return s.RuntimeStateStore.SaveState(ctx, v)
}

func auditAttention(t *testing.T, a *SessionActor, m *agentmailbox.MemoryStore, turn string, resolved bool) {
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

func TestAuditAttentionWriteRecovery(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	stub := &auditFailState{RuntimeStateStore: a.stateStore}
	a.stateStore = stub
	turn := auditPark(t, a, m, 1)
	auditAttention(t, a, m, turn, false)
	require.Eventually(t, func() bool { return stub.failures.Load() >= 3 }, 3*time.Second, 10*time.Millisecond)
	time.Sleep(4 * mailboxWaitPollInterval)
	auditObserve(t, a, m, turn)
	require.Equal(t, ParentTurnPhaseAttention, a.State().TurnPhase, "a failed save should not orphan a waiting actor")
}

func TestAuditResolvedApproval(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := auditPark(t, a, m, 1)
	auditAttention(t, a, m, turn, false)
	require.Eventually(t, func() bool { return a.State().TurnPhase == ParentTurnPhaseAttention }, 3*time.Second, 10*time.Millisecond)
	auditAttention(t, a, m, turn, true)
	auditReport(t, a, m, turn, 1)
	time.Sleep(4 * mailboxWaitPollInterval)
	auditObserve(t, a, m, turn)
	require.Equal(t, turn, a.State().FinalizedTurnID, "approval resolved and terminal arrived")
}

func TestAuditNewInputWhileWaiting(t *testing.T) {
	a, m, states := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	turn := auditPark(t, a, m, 1)
	result, err := a.SubmitPrompt(t.Context(), "any updates?", nil)
	require.NoError(t, err)
	t.Logf("followup turn=%s success=%v waiting=%v", result.TurnID, result.Success, result.WaitingForMailbox)
	auditReport(t, a, m, turn, 1)
	time.Sleep(4 * mailboxWaitPollInterval)
	auditObserve(t, a, m, turn)
	events, err := states.ListEvents(t.Context(), a.id, 0, 64)
	require.NoError(t, err)
	for _, event := range events {
		if event.Payload["turn_id"] == turn && (event.Type == "parent.turn.canceled" ||
			event.Type == EventSessionInterrupted || event.Type == "parent.turn.finalized") {
			return
		}
	}
	t.Fatal("first turn has no finalization, cancellation or interruption event")
}

func TestAuditSQLiteOutboxRoundTrip(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("recreate_actor_%v", restart), func(t *testing.T) {
			ctx := t.Context()
			store, err := agentmailbox.OpenSQLiteStore(filepath.Join(t.TempDir(), "mail.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			c := agentcoord.NewParentCoordinator(store)
			c.Required = store.ListRequiredTasks
			history := newTestSQLiteSessionStorage(t, nil)
			a, _, states := newMailboxTestActor(t, history)
			a.agent.SetParentCoordinator(c)
			turn := auditPark(t, a, store, 2)
			id := a.id
			if restart {
				a.Stop()
			}
			relay := agentmailbox.Relay{Mailbox: store, Outbox: agentmailbox.NewStoreOutbox(store)}
			for i, status := range []string{"failed", "canceled"} {
				child := fmt.Sprint(i + 1)
				event := events.Event{Type: EventSessionEnd, SessionID: child, Timestamp: time.Now().UTC(),
					Payload: map[string]any{"origin_turn_id": turn, "execution_generation": int64(1), "final": true, "success": false, "status": status}}
				require.NoError(t, agentmailboxadapter.DirectChildReport(ctx, store, id, child, "worker", turn, status, event, event.Payload, "", 1))
			}
			decision, err := c.TurnDecision(ctx, id, turn)
			require.NoError(t, err)
			require.Len(t, decision.Pending, 2)
			published, err := relay.RunOnce(ctx)
			require.NoError(t, err)
			require.Equal(t, 2, published.Published)
			if restart {
				provider := &runMetaSequenceProvider{name: "audit"}
				runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: provider.Name()})
				require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
				parent := agent.NewAgentWithLLM(&agent.Config{Name: "parent", Model: provider.Name(), MaxSteps: 3}, nil, runtime)
				parent.SetParentCoordinator(c)
				a, err = NewSessionActor(id, SessionActorConfig{Agent: parent, LLMRuntime: runtime, SessionStore: history, StateStore: states, EventStore: states})
				require.NoError(t, err)
				t.Cleanup(a.Stop)
			}
			require.Eventually(t, func() bool { return a.State().FinalizedTurnID == turn && a.activeRunTurnID() == "" }, 4*time.Second, 10*time.Millisecond)
			cursor, err := c.Cursor(ctx, id)
			require.NoError(t, err)
			require.Equal(t, int64(2), cursor)
			t.Logf("outbox published=%d, no live notification, cursor=%d, phase=%s", published.Published, cursor, a.State().TurnPhase)
		})
	}
}

func TestAuditOldWatchExitsOverNewWait(t *testing.T) {
	a, m, _ := newMailboxTestActor(t, newTestSQLiteSessionStorage(t, nil))
	entered, release := make(chan struct{}), make(chan struct{})
	var enabled atomic.Bool
	a.agent.ParentCoordinator().Required = func(ctx context.Context, session, turn string) ([]string, error) {
		if turn == "audit-turn" && enabled.CompareAndSwap(true, false) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return m.ListRequiredTasks(ctx, session, turn)
	}
	old := auditPark(t, a, m, 1)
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
	auditAttention(t, a, m, old, false)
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
	auditReport(t, a, m, next, 2)
	time.Sleep(5 * mailboxWaitPollInterval)
	auditObserve(t, a, m, next)
	require.Equal(t, next, a.State().FinalizedTurnID, "a stale decision for a previous turn must not disable the new watcher")
}
