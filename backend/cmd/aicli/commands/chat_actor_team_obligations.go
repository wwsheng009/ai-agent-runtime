package commands

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// localTeamObligationResolver is the CLI host's durable reader for team runs
// parked as `team:` obligations (team_run_start). It mirrors the
// child-session resolver: a team may only settle a parked turn once the team
// store reports a terminal state and its in-process loop is gone; a missing
// durable row is never evidence of completion.
type localTeamObligationResolver struct {
	host *localChatRuntimeHost
}

func (r localTeamObligationResolver) TeamTerminal(ctx context.Context, teamID string) (bool, bool, error) {
	view, found, err := r.TeamObligationView(ctx, teamID)
	if err != nil {
		return false, found, err
	}
	return view.Terminal, found, nil
}

// TeamObligationView maps the durable team row into the documented view; a
// terminal status whose in-process loop still winds down stays running.
func (r localTeamObligationResolver) TeamObligationView(ctx context.Context, teamID string) (subagentbatch.ObligationView, bool, error) {
	host := r.host
	if host == nil || host.TeamStore == nil {
		return subagentbatch.ObligationView{}, false, nil
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return subagentbatch.ObligationView{}, false, nil
	}
	record, err := host.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return subagentbatch.ObligationView{}, false, err
	}
	if record == nil {
		return subagentbatch.ObligationView{}, false, nil
	}
	view := subagentbatch.ObligationView{
		State:     teamObligationState(record.Status),
		Terminal:  team.IsTerminalTeamStatus(record.Status),
		UpdatedAt: record.UpdatedAt,
	}
	if lifecycle, ok := host.teamLifecycleService().(*localTeamLifecycleService); ok && lifecycle != nil && lifecycle.hasTeamLoop(teamID) {
		view.State = subagentbatch.ObligationRunning
		view.Terminal = false
	}
	return view, true, nil
}

func teamObligationState(status team.TeamStatus) subagentbatch.ObligationState {
	switch status {
	case team.TeamStatusActive, team.TeamStatusPaused:
		return subagentbatch.ObligationRunning
	case team.TeamStatusDone, team.TeamStatusPartiallyCompleted:
		return subagentbatch.ObligationSucceeded
	case team.TeamStatusFailed:
		return subagentbatch.ObligationFailed
	case team.TeamStatusCanceled:
		return subagentbatch.ObligationCanceled
	default:
		return subagentbatch.ObligationUnknown
	}
}

// teamObligationResolver returns the durable team reader for this host, or nil
// when the team store is not wired (in which case team obligations never
// settle — conservative, never clear on a guess).
func (h *localChatRuntimeHost) teamObligationResolver() subagentbatch.TeamObligationResolver {
	if h == nil || h.TeamStore == nil {
		return nil
	}
	return localTeamObligationResolver{host: h}
}
