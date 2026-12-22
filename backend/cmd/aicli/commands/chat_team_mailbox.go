package commands

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func (h *localChatRuntimeHost) reportTerminalTeamMailbox(ctx context.Context, teamID string, result team.TerminalTeamResult) {
	if h != nil {
		runtimehost.ReportTerminalTeamMailbox(ctx, h.TeamStore, h.AgentMailbox, teamID, result)
	}
}

func (h *localChatRuntimeHost) replayLocalTerminalTeamReports(ctx context.Context) {
	if h != nil {
		runtimehost.ReplayTerminalTeamReports(ctx, h.TeamStore, h.AgentMailbox)
	}
}
