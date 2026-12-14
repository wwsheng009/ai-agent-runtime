package commands

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestReportTerminalTeamMailboxFeedsParentMailboxAndTurnGate(t *testing.T) {
	ctx := context.Background()
	mailbox := agentmailbox.NewMemoryStore()
	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = teamStore.Close() })

	teamID, err := teamStore.CreateTeam(ctx, team.Team{
		Status:        team.TeamStatusActive,
		LeadSessionID: "parent-1",
	})
	require.NoError(t, err)
	_, err = teamStore.CreateTask(ctx, team.Task{
		ID:      "task-1",
		TeamID:  teamID,
		Title:   "finished task",
		Status:  team.TaskStatusDone,
		Summary: "finished",
	})
	require.NoError(t, err)

	host := &localChatRuntimeHost{TeamStore: teamStore, AgentMailbox: mailbox}
	services := team.TerminalTeamServices{Store: teamStore, OnTerminal: host.reportTerminalTeamMailbox}
	taskID := agentmailboxadapter.TeamTaskID(teamID)

	// Before the Team finishes, a required Team task keeps the parent turn open.
	gate := &agentcoord.Gate{Mailbox: mailbox}
	before, err := gate.Decide(ctx, "parent-1", []string{taskID}, 0)
	require.NoError(t, err)
	assert.False(t, before.Finalize)
	assert.Equal(t, []string{taskID}, before.Pending)

	result, err := team.ReconcileTerminalTeamState(ctx, services, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Terminal)

	page, err := mailbox.ReadAfter(ctx, "parent-1", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, page, 1)
	report := page[0]
	assert.Equal(t, taskID, report.TaskID)
	assert.Equal(t, "parent-1", report.ParentSessionID)
	assert.Equal(t, agentmailbox.KindTerminal, report.Kind)
	assert.Equal(t, agentmailbox.StatusCompleted, report.Status)
	assert.Contains(t, report.Summary, "team_status: done")

	after, err := gate.Decide(ctx, "parent-1", []string{taskID}, 0)
	require.NoError(t, err)
	assert.False(t, after.Finalize, "the report still has to enter the parent context")
	assert.Equal(t, "unconsumed_results", after.Reason)
	assert.Equal(t, []string{taskID}, after.MissingResults)

	require.NoError(t, mailbox.Ack(ctx, "parent-1", agentmailbox.ConsumerParent, report.Seq))
	consumed, err := gate.Decide(ctx, "parent-1", []string{taskID}, report.Seq)
	require.NoError(t, err)
	assert.True(t, consumed.Finalize)
	assert.Equal(t, "finalized", consumed.Reason)

	// Reconciling the same terminal Team again must not append a second report.
	_, err = team.ReconcileTerminalTeamState(ctx, services, teamID)
	require.NoError(t, err)
	page, err = mailbox.ReadAfter(ctx, "parent-1", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	assert.Len(t, page, 1)
}
