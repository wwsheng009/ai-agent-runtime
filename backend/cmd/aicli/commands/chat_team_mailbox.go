package commands

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// localTeamMailboxReportTimeout bounds the durable Team report write so a slow
// mailbox store can never delay the Team's own terminal bookkeeping.
const localTeamMailboxReportTimeout = 5 * time.Second
const localTeamReportReplayWindow = 48 * time.Hour

// reportTerminalTeamMailbox projects one terminal Team outcome into the parent
// mailbox. The mailbox message is the only durable parent-facing result channel
// for a finished Team: the parent model never reads the Team task graph.
func (h *localChatRuntimeHost) reportTerminalTeamMailbox(ctx context.Context, teamID string, result team.TerminalTeamResult) {
	if h == nil || h.AgentMailbox == nil || h.TeamStore == nil {
		return
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" || !result.Terminal {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// The Team terminal write must not be cancelled by the caller's request
	// deadline: the outcome is already durable and the report has to follow it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), localTeamMailboxReportTimeout)
	defer cancel()

	ref, err := team.ReadTeamRunTerminalRef(ctx, h.TeamStore, teamID)
	if err != nil {
		logpkg.Warnf("team mailbox report skipped: team=%s: %v", teamID, err)
		return
	}
	if ref == nil {
		return
	}
	message, ok, err := agentmailboxadapter.TeamReport(agentmailboxadapter.TeamReportInput{
		ParentSessionID: ref.SourceSessionID,
		TeamID:          teamID,
		RunID:           ref.RunID,
		Status:          string(result.Status),
		Summary:         result.Summary,
		SummarySource:   result.SummarySource,
		Goal:            ref.Goal,
		Version:         ref.Version,
		TerminalAt:      teamReportTerminalTime(ref),
	})
	if err != nil || !ok {
		return
	}
	if err := agentmailbox.EnqueueOrAppend(ctx, h.AgentMailbox, message); err != nil {
		logpkg.Warnf("team mailbox delivery failed: team=%s session=%s: %v", teamID, message.ParentSessionID, err)
	}
}

// replayLocalTerminalTeamReports closes the crash window between a Team
// reaching terminal state and its parent mailbox report being enqueued.
func (h *localChatRuntimeHost) replayLocalTerminalTeamReports(ctx context.Context) {
	if h == nil || h.AgentMailbox == nil || h.TeamStore == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := time.Now().Add(-localTeamReportReplayWindow)
	for _, status := range []team.TeamStatus{
		team.TeamStatusDone,
		team.TeamStatusFailed,
		team.TeamStatusPartiallyCompleted,
		team.TeamStatusCanceled,
	} {
		teams, err := h.TeamStore.ListTeams(ctx, team.TeamFilter{Status: status, Limit: 1000})
		if err != nil {
			continue
		}
		for _, record := range teams {
			ref, refErr := team.ReadTeamRunTerminalRef(ctx, h.TeamStore, record.ID)
			if refErr != nil || ref == nil || ref.TerminalAt == nil || ref.TerminalAt.Before(cutoff) {
				continue
			}
			message, ok, reportErr := agentmailboxadapter.TeamReport(agentmailboxadapter.TeamReportInput{
				ParentSessionID: ref.SourceSessionID,
				TeamID:          record.ID,
				RunID:           ref.RunID,
				Status:          string(status),
				Goal:            ref.Goal,
				Version:         ref.Version,
				TerminalAt:      teamReportTerminalTime(ref),
			})
			if reportErr != nil || !ok {
				continue
			}
			if err := agentmailbox.EnqueueOrAppend(ctx, h.AgentMailbox, message); err != nil {
				logpkg.Warnf("team mailbox replay failed: team=%s session=%s: %v", record.ID, message.ParentSessionID, err)
			}
		}
	}
}

func teamReportTerminalTime(ref *team.TeamRunTerminalRef) time.Time {
	if ref == nil || ref.TerminalAt == nil {
		return time.Time{}
	}
	return *ref.TerminalAt
}
