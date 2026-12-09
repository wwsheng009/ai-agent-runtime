package runtimeapi

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// apiTeamObligationResolver is the API host's durable reader for team runs
// parked as `team:` obligations (team_run_start). It mirrors the
// CLI host's localTeamObligationResolver: a team may only settle a parked turn
// once the team store reports a terminal state; a missing durable row is never
// evidence of completion.
type apiTeamObligationResolver struct {
	store team.Store
}

// TeamObligationView maps the durable team row into the documented view.
func (r apiTeamObligationResolver) TeamObligationView(ctx context.Context, teamID string) (subagentbatch.ObligationView, bool, error) {
	if r.store == nil {
		return subagentbatch.ObligationView{}, false, nil
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return subagentbatch.ObligationView{}, false, nil
	}
	record, err := r.store.GetTeam(ctx, teamID)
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
	return view, true, nil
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

// TeamTerminal is the terminal-only projection of TeamObligationView.
func (r apiTeamObligationResolver) TeamTerminal(ctx context.Context, teamID string) (bool, bool, error) {
	view, found, err := r.TeamObligationView(ctx, teamID)
	if err != nil || !found {
		return false, found, err
	}
	return view.Terminal, true, nil
}

// teamObligationResolver returns the durable team reader for this handler, or
// nil when the team store is not wired (in which case team obligations never
// settle — conservative, never clear on a guess).
func (h *Handler) teamObligationResolver() subagentbatch.TeamObligationViewResolver {
	if h == nil {
		return nil
	}
	store := h.getTeamStore()
	if store == nil {
		return nil
	}
	return apiTeamObligationResolver{store: store}
}

// maybeResumeTeamParkedTurn is the API-side §6.12 team-join closure: a terminal
// team event is the resume edge for a parent turn parked on team: obligations.
// The settlement wake is scheduled only when the durable ledger is fully
// terminal (never on a guess) and drained through the normal wake path; the
// parked record itself is cleared by the settle predicate, not here.
func (h *Handler) maybeResumeTeamParkedTurn(ctx context.Context, event team.TeamEvent) {
	if h == nil {
		return
	}
	switch strings.TrimSpace(event.Type) {
	case "team.completed", "team.summary":
	default:
		return
	}
	batches := h.getSubagentBatchStore()
	if batches == nil {
		return
	}
	store := h.getTeamStore()
	if store == nil {
		return
	}
	teamID := strings.TrimSpace(event.TeamID)
	if teamID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	record, err := store.GetTeam(ctx, teamID)
	if err != nil || record == nil {
		return
	}
	parentSessionID := strings.TrimSpace(record.LeadSessionID)
	if parentSessionID == "" {
		return
	}
	rootScopeID := parentSessionID
	// Nested leads (a subagent session running its own team) park under their
	// own session id, but the supervision scope is the root session tree.
	if h.sessionManager != nil {
		if session, loadErr := h.sessionManager.Get(ctx, parentSessionID); loadErr == nil && session != nil {
			rootScopeID = apiAgentRootSessionID(session, parentSessionID)
		}
	}
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	settleCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, _ = supervision.NudgeSession(settleCtx, supervision.TurnResumeHost{
		Batches:     batches,
		Resolvers:   h.obligationResolvers(),
		RootScopeID: rootScopeID,
		Runnable:    h.turnResumeRunnable(),
	}, parentSessionID)
	// Team lifecycle events may be published while a lead actor is still
	// unwinding its terminal stack. Enqueue the durable edge; the independent
	// wake dispatcher owns parent admission.
	h.requestSupervisedWakeDrain(rootScopeID, parentSessionID)
}
