package commands

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestReportTerminalTeamMailboxFeedsParentMailboxAndTurnGate(t *testing.T) {
	ctx := context.Background()
	mailbox := agentmailbox.NewMemoryStore()
	// Parent routing comes from the trusted Run source, not a legacy Team's
	// lead session. Exercise the same durable Run used by runtime delivery.
	teamStore, run := startLocalProjectionTestRun(t)
	teamID := run.ID
	parentID := run.SourceSessionID
	tasks, err := teamStore.ListTasks(ctx, team.TaskFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.NoError(t, teamStore.UpdateTaskStatus(ctx, tasks[0].ID, team.TaskStatusDone, "finished"))

	host := &localChatRuntimeHost{TeamStore: teamStore, AgentMailbox: mailbox}
	services := team.TerminalRunServices{Store: teamStore, OnTerminal: host.reportTerminalTeamMailbox}
	taskID := agentmailboxadapter.TeamTaskID(teamID)
	require.NoError(t, mailbox.RegisterRequiredTask(ctx, parentID, "turn", taskID))
	coordinator := agentcoord.NewParentCoordinator(mailbox)
	coordinator.Required = localMailboxRequiredTasks(mailbox, nil, nil)

	// Before the Team finishes, a required Team task keeps the parent turn open.
	before, err := coordinator.TurnDecision(ctx, parentID, "turn")
	require.NoError(t, err)
	assert.False(t, before.Finalize)
	assert.Equal(t, []string{taskID}, before.Pending)

	result, err := team.ReconcileTerminalRunState(ctx, services, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Terminal)

	page, err := mailbox.ReadAfter(ctx, parentID, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, page, 1)
	report := page[0]
	assert.Equal(t, taskID, report.TaskID)
	assert.Equal(t, parentID, report.ParentSessionID)
	assert.Equal(t, agentmailbox.KindTerminal, report.Kind)
	assert.Equal(t, agentmailbox.StatusCompleted, report.Status)
	assert.Contains(t, report.Summary, "team_status: done")

	after, err := coordinator.TurnDecision(ctx, parentID, "turn")
	require.NoError(t, err)
	assert.False(t, after.Finalize, "the report still has to enter the parent context")
	assert.Equal(t, "unconsumed_results", after.Reason)
	assert.Equal(t, []string{taskID}, after.MissingResults)

	require.NoError(t, mailbox.Ack(ctx, parentID, agentmailbox.ConsumerParent, report.Seq))
	consumed, err := coordinator.TurnDecision(ctx, parentID, "turn")
	require.NoError(t, err)
	assert.True(t, consumed.Finalize)
	assert.Equal(t, "finalized", consumed.Reason)

	// Reconciling the same terminal Team again must not append a second report.
	_, err = team.ReconcileTerminalRunState(ctx, services, teamID)
	require.NoError(t, err)
	page, err = mailbox.ReadAfter(ctx, parentID, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	assert.Len(t, page, 1)
}

func TestTerminalTeamCleanupOnlyQueuesRecipientClose(t *testing.T) {
	for _, durable := range []bool{true, false} {
		name := "durable_without_live_actor"
		if !durable {
			name = "missing_durable_store"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			teamStore, run := startLocalProjectionTestRun(t)
			require.NoError(t, teamStore.UpdateRunStatus(ctx, run.ID, team.RunStatusDone))
			storage := runtimechat.NewInMemoryStorage()
			// A Team member need not have the ordinary subagent ancestry.
			member := &runtimechat.Session{ID: "session-1", UserID: "tester", State: runtimechat.StateActive}
			require.NoError(t, storage.Save(ctx, member))
			before, err := storage.Load(ctx, member.ID)
			require.NoError(t, err)
			sessions := &mailboxSignalSessionGuard{SessionStorage: storage}
			runtime := &mailboxSignalRuntimeGuard{}
			events := runtimechat.NewInMemoryRuntimeStore(16)
			host := &localChatRuntimeHost{TeamStore: teamStore, SessionStore: sessions, RuntimeStore: runtime}
			if durable {
				host.EventStore = events
			}
			lifecycle := &localTeamLifecycleService{Host: host}
			err = lifecycle.closeTerminalWorkers(ctx, run.ID)
			if durable {
				require.NoError(t, err, "lack of a live actor must not undo durable acceptance")
			} else {
				require.Error(t, err, "a failed append must not fall back to direct session close")
			}
			require.Zero(t, sessions.writes)
			require.Zero(t, runtime.calls.Load())
			after, err := storage.Load(ctx, member.ID)
			require.NoError(t, err)
			require.Equal(t, before, after, "the recipient owns its state transition")
			messages, err := events.ListAgentControlMailbox(ctx, member.ID, 0, 16)
			require.NoError(t, err)
			if durable {
				require.Len(t, messages, 1)
				require.Equal(t, toolbroker.AgentMailboxSignalClose, messages[0].Metadata["signal"])
			} else {
				require.Empty(t, messages)
			}
		})
	}
}
