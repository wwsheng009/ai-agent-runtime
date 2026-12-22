package runtimehost

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// ReportTerminalTeamMailbox handles OnTerminal after the summary commit. Do
// not tie delivery to the lifetime of the loop that just stopped.
func ReportTerminalTeamMailbox(ctx context.Context, store team.Store, mailbox agentmailbox.Store, teamID string, result team.TerminalTeamResult) {
	teamID = strings.TrimSpace(teamID)
	if store == nil || mailbox == nil || teamID == "" || !result.Terminal {
		return
	}
	ctx, cancel := context.WithTimeout(team.DetachedTaskExecutionContext(ctx), 5*time.Second)
	defer cancel()
	if err := deliverTerminalTeamReport(ctx, store, mailbox, teamID, result, time.Time{}); err != nil {
		logger.Warnf("team mailbox delivery failed: team=%s: %v", teamID, err)
	}
}

// ReplayTerminalTeamReports only replays durable evidence. It never submits a
// prompt, starts a Team or races the original writer to synthesize a fallback.
func ReplayTerminalTeamReports(ctx context.Context, store team.Store, mailbox agentmailbox.Store) {
	if store == nil || mailbox == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := time.Now().Add(-48 * time.Hour)
	for _, status := range []team.TeamStatus{
		team.TeamStatusDone, team.TeamStatusFailed, team.TeamStatusPartiallyCompleted, team.TeamStatusCanceled,
	} {
		records, err := store.ListTeams(ctx, team.TeamFilter{Status: status, Limit: 1000})
		if err != nil {
			continue
		}
		for _, record := range records {
			if ctx.Err() != nil {
				return
			}
			result := team.TerminalTeamResult{Terminal: true, Status: status}
			if err := deliverTerminalTeamReport(ctx, store, mailbox, record.ID, result, cutoff); err != nil {
				logger.Warnf("team mailbox replay failed: team=%s: %v", record.ID, err)
			}
		}
	}
}

func deliverTerminalTeamReport(ctx context.Context, store team.Store, mailbox agentmailbox.Store, teamID string, result team.TerminalTeamResult, cutoff time.Time) error {
	ref, err := team.ReadTeamRunTerminalRef(ctx, store, teamID)
	if err != nil || ref == nil || ref.SourceSessionID == "" {
		return err
	}
	if !cutoff.IsZero() && (ref.RunID == "" || (ref.TerminalAt != nil && ref.TerminalAt.Before(cutoff))) {
		return nil
	}
	var outcomeSeq int64
	if ref.RunID != "" {
		// Only the evidence event identifies this outcome. The Run CAS version
		// and event high-water mark can both move during teammate cleanup.
		summary, err := ref.ReadSummary(ctx, store, result.Status)
		event := summary.Event
		if err != nil || event == nil || event.Seq <= 0 {
			return err
		}
		// A failure diagnostic isn't a final report. Only the committed
		// product cancellation can stand on its own without summary text.
		if summary.Text == "" && !summary.ExplicitCancellation() {
			return nil
		}
		outcomeSeq = event.Seq
		result.Summary = summary.Text
		result.SummarySource, _ = event.Payload["summary_source"].(string)
		if fallback, _ := event.Payload["used_fallback"].(bool); fallback && result.SummarySource == "" {
			result.SummarySource = team.FinalSummarySourceFallback
		}
		// A crash between the event commit and synchronous projection leaves
		// the Run behind. Repair it without changing the report's identity.
		if ref.TerminalAt == nil || ref.EventSeq < event.Seq {
			if synchronizer, ok := store.(team.TeamRunLifecycleSynchronizer); ok {
				if err := synchronizer.SyncTeamRunTerminalState(ctx, teamID); err != nil {
					return err
				}
				projected, err := team.ReadTeamRunTerminalRef(ctx, store, teamID)
				if err != nil || projected == nil || projected.RunID != ref.RunID || projected.SourceSessionID != ref.SourceSessionID {
					return err
				}
				ref = projected
			}
		}
		if ref.EventSeq < event.Seq || ref.Status != string(result.Status) || ref.TerminalAt == nil || ref.TerminalAt.Before(cutoff) {
			return nil
		}
	}
	var terminalAt time.Time
	if ref.TerminalAt != nil {
		terminalAt = *ref.TerminalAt
	}
	message, ok, err := agentmailboxadapter.TeamReport(agentmailboxadapter.TeamReportInput{
		ParentSessionID: ref.SourceSessionID, TeamID: teamID, RunID: ref.RunID,
		Status: string(result.Status), Summary: result.Summary, SummarySource: result.SummarySource,
		Goal: ref.Goal, OutcomeSeq: outcomeSeq, TerminalAt: terminalAt,
	})
	if err != nil || !ok {
		return err
	}
	return agentmailbox.EnqueueOrAppend(ctx, mailbox, message)
}
