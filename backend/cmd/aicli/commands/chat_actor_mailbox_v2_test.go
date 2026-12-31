package commands

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/shelljob"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestLocalMailboxWaitCannotSkipUnconsumedTerminal(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	coord := agentcoord.NewParentCoordinator(store)
	registry := &localActorRegistry{Host: &localChatRuntimeHost{AgentMailbox: store, ParentCoordinator: coord}}
	broker := &toolbroker.Broker{AgentSessions: registry}
	for _, id := range []string{"first", "second"} {
		_, _, err := store.Append(ctx, agentmailbox.Message{MessageID: id, ParentSessionID: "parent", TaskID: id,
			Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted, Summary: id})
		require.NoError(t, err)
	}
	for _, peek := range []bool{true, false} {
		_, metadata, err := broker.ExecuteToolCall(ctx, "parent", types.ToolCall{ID: "wait", Name: toolbroker.ToolSubagentWait, Args: map[string]any{"after_seq": 1, "peek": peek}})
		require.NoError(t, err)
		require.Equal(t, int64(1), metadata["mailbox_ack_seq"])
	}
	require.NoError(t, coord.Ack(ctx, "parent", 1))
	page, err := registry.Wait(ctx, toolbroker.WaitAgentArgs{SessionID: "parent", AfterSeq: 1, MailboxOnly: true, Peek: true})
	require.NoError(t, err)
	require.Equal(t, int64(2), page.LatestSeq)
}

func TestResolveLocalChatAgentMailboxStorePathCreatesRuntimeDirectory(t *testing.T) {
	session := &ChatSession{SessionDir: filepath.Join(t.TempDir(), "sessions")}
	path := resolveLocalChatAgentMailboxStorePath(session, nil)
	require.Equal(t, filepath.Join(session.SessionDir, "runtime", "agent_mailbox", "default.sqlite"), path)

	store, err := agentmailbox.OpenSQLiteStore(path)
	require.NoError(t, err)
	require.NoError(t, store.Close())
}

func TestDirectChildReportIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	event := runtimeevents.Event{
		Type:      "session_end",
		TraceID:   "trace-child-1",
		SessionID: "child-1",
		Timestamp: time.Now().UTC(),
	}
	payload := map[string]interface{}{
		"summary":         "bounded work",
		"partial_summary": "partial output",
		"partial":         true,
	}
	for i := 0; i < 2; i++ {
		require.NoError(t, agentmailboxadapter.DirectChildReport(
			ctx, store, "parent-1", "child-1", "explore", "turn-1", "completed", event, payload, "mailbox-1",
			1,
		))
	}
	messages, err := store.ReadAfter(ctx, "parent-1", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, agentmailbox.KindTerminal, messages[0].Kind)
	require.Equal(t, agentmailbox.StatusCompleted, messages[0].Status)
	require.Equal(t, "bounded work", messages[0].Summary)
	require.Equal(t, "partial output", messages[0].ResultBody)
	require.True(t, messages[0].Partial)
}

func TestDirectChildReportMarksPartialSummaryAsPartial(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	event := runtimeevents.Event{
		Type:      "session_end",
		TraceID:   "trace-child-partial",
		SessionID: "child-partial",
		Timestamp: time.Now().UTC(),
	}
	payload := map[string]interface{}{
		"partial_summary": "work recovered before timeout",
	}

	require.NoError(t, agentmailboxadapter.DirectChildReport(
		ctx, store, "parent-1", "child-partial", "explore", "turn-1", "failed", event, payload, "",
		1,
	))
	messages, err := store.ReadAfter(ctx, "parent-1", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "work recovered before timeout", messages[0].ResultBody)
	require.True(t, messages[0].Partial)
}

func TestDetachedBackgroundJobDoesNotRequireParentTurn(t *testing.T) {
	require.False(t, localBackgroundJobRequiresParentTurn(backgroundJobOriginForTest("")))
	require.False(t, localBackgroundJobRequiresParentTurn(backgroundJobOriginForTest("detached")))
	require.True(t, localBackgroundJobRequiresParentTurn(backgroundJobOriginForTest("required")))
}

func TestLocalMailboxPromotedShellGatesUntilReportConsumed(t *testing.T) {
	ctx := toolctx.WithSessionID(context.Background(), "parent-1")
	ctx = toolctx.WithJobMailbox(ctx, "parent-1", "turn-1", "episode-1")
	mailbox := agentmailbox.NewMemoryStore()
	relay := &localBackgroundJobEventRelay{}
	manager := background.NewManager(background.Config{
		StorePath:    filepath.Join(t.TempDir(), "background.sqlite"),
		EventHandler: relay.handle,
	})
	t.Cleanup(func() { _ = manager.Close() })
	host := &localChatRuntimeHost{AgentMailbox: mailbox, Background: manager}
	relay.bind(host)
	coordinator := agentcoord.NewParentCoordinator(mailbox)
	agentmailboxadapter.BindRequiredTasks(coordinator, nil, func() *background.Manager { return manager })
	result, err := shelljob.Execute(ctx, shelljob.NewManagerRuntime(manager), shelljob.Request{
		SessionID: "parent-1", Command: "echo promoted-shell", WaitTimeout: time.Nanosecond,
	})
	require.NoError(t, err)
	require.True(t, result.Required)
	require.True(t, result.Promoted)
	decision, err := coordinator.TurnDecision(ctx, "parent-1", "turn-1")
	require.NoError(t, err)
	require.False(t, decision.Finalize)
	require.Eventually(t, func() bool {
		body, seq, err := coordinator.UnreadPrompt(ctx, "parent-1")
		return err == nil && seq == 1 && strings.Contains(body, "job_output job_id="+result.JobID) &&
			!strings.Contains(body, "promoted-shell") && !strings.Contains(body, "[Child mailbox]")
	}, 15*time.Second, 25*time.Millisecond)
	host.replayLocalRequiredBackgroundReports(ctx, manager)
	decision, err = coordinator.TurnDecision(ctx, "parent-1", "turn-1")
	require.NoError(t, err)
	require.Equal(t, []string{result.JobID}, decision.MissingResults)
	require.NoError(t, coordinator.Ack(ctx, "parent-1", 1))
	decision, err = coordinator.TurnDecision(ctx, "parent-1", "turn-1")
	require.NoError(t, err)
	require.True(t, decision.Finalize)
}

func TestLocalMailboxRequiredTasksIncludesRegisteredLightweightChild(t *testing.T) {
	ctx := context.Background()
	mailbox := agentmailbox.NewMemoryStore()
	require.NoError(t, mailbox.RegisterRequiredTask(ctx, "parent-1", "turn-1", "child-1"))

	coordinator := agentcoord.NewParentCoordinator(mailbox)
	agentmailboxadapter.BindRequiredTasks(coordinator, nil, nil)
	tasks, err := coordinator.Required(ctx, "parent-1", "turn-1")
	require.NoError(t, err)
	require.Equal(t, []string{"child-1"}, tasks)
}

func TestLocalMailboxWaitResultAcksProgressPage(t *testing.T) {
	result := toolbroker.NewMailboxWaitResult("parent-1", agentcoord.WaitResult{
		Progress: []agentmailbox.Message{{
			MessageID:       "progress-1",
			ParentSessionID: "parent-1",
			TaskID:          "child-1",
			Kind:            agentmailbox.KindProgress,
			Status:          agentmailbox.StatusRunning,
			Seq:             9,
		}},
	})
	require.Equal(t, int64(9), result.LatestSeq)
}

func backgroundJobOriginForTest(policy string) background.JobOrigin {
	return background.JobOrigin{FinalizationPolicy: policy}
}
