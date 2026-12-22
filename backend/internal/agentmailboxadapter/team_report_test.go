package agentmailboxadapter

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func TestTeamReportMapsTerminalStatuses(t *testing.T) {
	cases := []struct {
		status     string
		want       agentmailbox.Status
		partial    bool
		errorClass string
	}{
		{status: "done", want: agentmailbox.StatusCompleted},
		{status: "failed", want: agentmailbox.StatusFailed, errorClass: "team_failed"},
		{status: "partially_completed", want: agentmailbox.StatusFailed, partial: true, errorClass: "team_partially_completed"},
		{status: "canceled", want: agentmailbox.StatusCanceled, errorClass: "canceled"},
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			msg, ok, err := TeamReport(TeamReportInput{
				RunID:           "run-1",
				TeamID:          "team-1",
				ParentSessionID: "parent-1",
				OriginTurnID:    "turn-1",
				Status:          tc.status,
				Summary:         "team finished",
			})
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, agentmailbox.KindTerminal, msg.Kind)
			assert.Equal(t, tc.want, msg.Status)
			assert.Equal(t, tc.partial, msg.Partial)
			assert.Equal(t, tc.errorClass, msg.ErrorClass)
			assert.Equal(t, "team:run-1", msg.TaskID)
			assert.Equal(t, "parent-1", msg.ParentSessionID)
			assert.Equal(t, "turn-1", msg.OriginTurnID)
			assert.Equal(t, "team_run:run-1", msg.ResultRef)
			assert.Contains(t, msg.Summary, "team_status: "+tc.status)
		})
	}
}

func TestTeamReportIgnoresNonTerminalStatuses(t *testing.T) {
	for _, status := range []string{"active", "paused", "draft", "running", ""} {
		msg, ok, err := TeamReport(TeamReportInput{
			RunID:           "run-1",
			ParentSessionID: "parent-1",
			Status:          status,
		})
		require.NoError(t, err)
		assert.False(t, ok, "status %q must not produce a terminal report", status)
		assert.Empty(t, msg.MessageID)
	}
}

func TestTeamReportMessageIDIsStable(t *testing.T) {
	input := TeamReportInput{
		RunID:           "run-1",
		TeamID:          "team-1",
		ParentSessionID: "parent-1",
		Status:          "done",
		Summary:         "first render",
		Version:         3,
		TerminalAt:      time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC),
	}
	first, ok, err := TeamReport(input)
	require.NoError(t, err)
	require.True(t, ok)

	// A later reconciliation re-renders the same durable outcome with a
	// different clock and wording: the id must not move, or the parent would
	// see the same Team twice.
	input.Summary = "second render"
	input.TerminalAt = time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	second, ok, err := TeamReport(input)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, first.MessageID, second.MessageID)

	input.Version = 4
	third, ok, err := TeamReport(input)
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotEqual(t, first.MessageID, third.MessageID, "a retried attempt is a new terminal outcome")

	input.OutcomeSeq = input.Version
	committed, ok, err := TeamReport(input)
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotEqual(t, third.MessageID, committed.MessageID, "event and legacy CAS revisions have distinct namespaces")
	input.Version++
	replay, ok, err := TeamReport(input)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, committed.MessageID, replay.MessageID)
	input.OutcomeSeq++
	updated, ok, err := TeamReport(input)
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotEqual(t, committed.MessageID, updated.MessageID)
}

func TestTeamReportRequiresParentSession(t *testing.T) {
	_, ok, err := TeamReport(TeamReportInput{RunID: "run-1", Status: "done"})
	require.Error(t, err)
	assert.False(t, ok)
}

func TestTeamReportSummarizesGoalAndSource(t *testing.T) {
	msg, ok, err := TeamReport(TeamReportInput{
		RunID:           "run-1",
		ParentSessionID: "parent-1",
		Status:          "done",
		Goal:            "audit the\n mailbox path",
		Summary:         "all tasks passed.",
		SummarySource:   "lead",
	})
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "audit the mailbox path", msg.DisplayName)
	assert.Equal(t, "goal: audit the mailbox path; team_status: done; all tasks passed", msg.Summary)
	assert.NotContains(t, msg.Summary, "\n")
}

func TestTeamTaskIDIsNamespacedAndIdempotent(t *testing.T) {
	assert.Equal(t, "team:run-1", TeamTaskID("run-1"))
	assert.Equal(t, "team:run-1", TeamTaskID(" team:run-1 "))
	assert.Empty(t, TeamTaskID("  "))
	assert.True(t, IsTeamTaskID("team:run-1"))
	assert.False(t, IsTeamTaskID("task-1"))
}

func TestTeamReportFallsBackToTeamIDTask(t *testing.T) {
	msg, ok, err := TeamReport(TeamReportInput{
		ParentSessionID: "parent-1",
		TeamID:          "team-legacy",
		Status:          "failed",
	})
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "team:team-legacy", msg.TaskID)
	assert.Equal(t, "team:team-legacy", msg.ResultRef)
	assert.True(t, strings.HasPrefix(msg.MessageID, "msg_"))
}
