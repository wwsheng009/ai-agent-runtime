package runtimeapi

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// Bind the store that owns the event. A reload must not resolve an old
// callback's Team ID against a different database. The mailbox can arrive later.
func (h *Handler) teamTerminalReporter(store team.Store) team.TerminalRunReportFunc {
	return func(ctx context.Context, teamID string, result team.TerminalRunResult) {
		runtimehost.ReportTerminalTeamMailbox(ctx, store, h.AgentMailboxStore(), teamID, result)
	}
}

func (h *Handler) replayTerminalTeamReports(ctx context.Context, store team.Store) {
	if h != nil {
		runtimehost.ReplayTerminalTeamReports(ctx, store, h.AgentMailboxStore())
	}
}
