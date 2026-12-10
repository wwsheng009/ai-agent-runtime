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

// TeamExecution maps the durable team row onto the unified execution record; a
// terminal status whose in-process loop still winds down stays running.
func (r localTeamObligationResolver) TeamExecution(ctx context.Context, teamID string) (subagentbatch.ExecutionRecord, bool, error) {
	host := r.host
	if host == nil || host.TeamStore == nil {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	record, err := host.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return subagentbatch.ExecutionRecord{}, false, err
	}
	if record == nil {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	execution := subagentbatch.ExecutionStatusForTeamStatus(string(record.Status))
	if lifecycle, ok := host.teamLifecycleService().(*localTeamLifecycleService); ok && lifecycle != nil && lifecycle.hasTeamLoop(teamID) {
		execution = subagentbatch.ExecutionRunning
	}
	return subagentbatch.ExecutionRecord{
		ExecutionID:    teamID,
		Kind:           subagentbatch.ExecutionKindTeam,
		Status:         execution,
		Disposition:    subagentbatch.DispositionForStatus(execution, false),
		LastProgressAt: record.UpdatedAt,
	}, true, nil
}

// teamObligationState delegates to the shared execution vocabulary so team,
// batch, agent_session and job statuses cannot map differently per host.
func teamObligationState(status team.TeamStatus) subagentbatch.ObligationState {
	execution := subagentbatch.ExecutionStatusForTeamStatus(string(status))
	if execution == "" {
		return subagentbatch.ObligationUnknown
	}
	return subagentbatch.ObligationStateFromExecution(execution)
}

// teamObligationResolver returns the durable team reader for this host, or nil
// when the team store is not wired (in which case team obligations never
// settle — conservative, never clear on a guess).
func (h *localChatRuntimeHost) teamObligationResolver() subagentbatch.TeamExecutionResolver {
	if h == nil || h.TeamStore == nil {
		return nil
	}
	return localTeamObligationResolver{host: h}
}
