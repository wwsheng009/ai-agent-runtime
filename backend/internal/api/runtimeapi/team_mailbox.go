package runtimeapi

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// teamMailboxReportTimeout bounds the durable Team report write so a slow
// mailbox store can never delay the Team's own terminal bookkeeping.
const teamMailboxReportTimeout = 5 * time.Second
const teamMailboxReportReplayWindow = 48 * time.Hour

// reportTerminalTeamMailbox projects one terminal Team outcome into the parent
// mailbox. The mailbox message is the only durable parent-facing result channel
// for a finished Team: the parent model never reads the Team task graph.
func (h *Handler) reportTerminalTeamMailbox(ctx context.Context, teamID string, result team.TerminalTeamResult) {
	if h == nil || !result.Terminal {
		return
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return
	}
	mailbox := h.AgentMailboxStore()
	store := h.getTeamStore()
	if mailbox == nil || store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// The Team terminal write must not be cancelled by the caller's request
	// deadline: the outcome is already durable and the report has to follow it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teamMailboxReportTimeout)
	defer cancel()

	ref, err := team.ReadTeamRunTerminalRef(ctx, store, teamID)
	if err != nil || ref == nil {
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
		TerminalAt:      teamReportTerminalAt(ref),
	})
	if err != nil || !ok {
		return
	}
	_ = agentmailbox.EnqueueOrAppend(ctx, mailbox, message)
}

// replayTerminalTeamReports closes the crash window between a Team terminal
// row and its parent mailbox report being enqueued.
func (h *Handler) replayTerminalTeamReports(ctx context.Context, store team.Store) {
	if h == nil || store == nil || h.AgentMailboxStore() == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := time.Now().Add(-teamMailboxReportReplayWindow)
	for _, status := range []team.TeamStatus{
		team.TeamStatusDone,
		team.TeamStatusFailed,
		team.TeamStatusPartiallyCompleted,
		team.TeamStatusCanceled,
	} {
		teams, err := store.ListTeams(ctx, team.TeamFilter{Status: status, Limit: 1000})
		if err != nil {
			continue
		}
		for _, record := range teams {
			ref, refErr := team.ReadTeamRunTerminalRef(ctx, store, record.ID)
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
				TerminalAt:      teamReportTerminalAt(ref),
			})
			if reportErr != nil || !ok {
				continue
			}
			_ = agentmailbox.EnqueueOrAppend(ctx, h.AgentMailboxStore(), message)
		}
	}
}

func teamReportTerminalAt(ref *team.TeamRunTerminalRef) time.Time {
	if ref == nil || ref.TerminalAt == nil {
		return time.Time{}
	}
	return *ref.TerminalAt
}
