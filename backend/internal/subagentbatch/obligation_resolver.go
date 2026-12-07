package subagentbatch

import "context"

// AgentSessionObligationResolver answers the durable control-plane state of a
// child agent session referenced by an agent_session: obligation. Lightweight
// subagent_spawn children live in the agent registry (not in the batch store), so
// the settle/ledger predicates must ask the host for their state instead of
// assuming the batch table is the whole obligation universe.
//
// found=false means the control plane has no durable row for the id (never
// created, or already GC'd). The predicates treat it exactly like a missing
// batch row: skipped, and never accepted as evidence of completion — clearing a
// parked turn on a vanished obligation would drop work the parent still owes.
type AgentSessionObligationResolver interface {
	AgentSessionTerminal(ctx context.Context, sessionID string) (terminal bool, found bool, err error)
}

// TeamObligationResolver answers the durable control-plane state of a team run
// referenced by a team: obligation (team_run_start). Team runs live
// in the team store (not the batch store), so the settle/ledger predicates must
// ask the host for their state instead of assuming the batch table is the whole
// obligation universe.
//
// found=false means the control plane has no durable row for the id. Like the
// child-session rule, that keeps the turn parked: a started team always owns a
// durable team record, so a missing row is never accepted as completion.
type TeamObligationResolver interface {
	TeamTerminal(ctx context.Context, teamID string) (terminal bool, found bool, err error)
}

// BackgroundJobObligationResolver answers the durable state of a background job
// referenced by a job: obligation (job_start with finalization_policy=required).
// Jobs live in the background manager/store, not in the batch table, so the
// settle/ledger predicates must ask the host instead of assuming the batch table
// is the whole obligation universe.
//
// found=false means the host has no durable row for the id. A required job
// always owns a row while it is resumable, so a missing row is never accepted as
// evidence of completion for a resume verdict.
type BackgroundJobObligationResolver interface {
	BackgroundJobTerminal(ctx context.Context, jobID string) (terminal bool, found bool, err error)
}

// ObligationResolvers groups the host-provided readers for obligation kinds
// outside the batch store. A nil entry keeps that kind conservatively pending.
type ObligationResolvers struct {
	AgentSessions  AgentSessionObligationResolver
	Teams          TeamObligationResolver
	BackgroundJobs BackgroundJobObligationResolver
}

// TurnJoinVerdict is the single projection of what one parked turn still owes.
// Every settle / resume / progress caller reads the same verdict instead of
// re-implementing the per-kind loops (the historical source of drift between the
// strict resume gate and the non-strict settle predicate).
type TurnJoinVerdict struct {
	// Total counts every obligation id listed on the record.
	Total int
	// Known counts ids the control plane could read back.
	Known int
	// Terminal counts known ids whose durable state is terminal.
	Terminal int
	// Pending counts known ids that are still running.
	Pending int
	// MissingBatch counts batch ids with no durable row. Only the strict
	// (resume) reading treats those as blocking: a batch-GC'd id is not
	// evidence that work is still owed, but it is also not evidence of
	// completion when the caller is about to start a parent turn.
	MissingBatch int
	// Unresolved counts ids whose owning resolver is not wired or has no
	// durable row (agent_session / team / job). Both readings treat those as
	// blocking: without a row the child may simply still be starting.
	Unresolved int
}

// AllTerminal reports whether the turn may be treated as fully settled.
// strict selects the resume reading: every listed obligation must be readable
// and terminal, including batches. The non-strict reading keeps the historical
// batch-GC rule (a vanished batch is skipped) but still requires at least one
// resolved obligation so an all-unknown record never settles.
func (v TurnJoinVerdict) AllTerminal(strict bool) bool {
	if v.Known == 0 || v.Pending > 0 || v.Unresolved > 0 {
		return false
	}
	if strict && v.MissingBatch > 0 {
		return false
	}
	return true
}

// JoinTurnObligations is the one obligation join. It reads every kind once and
// returns a verdict; callers choose the strict or non-strict reading. This is
// the only place allowed to translate a TurnSuspension into terminality.
func JoinTurnObligations(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	resolvers ObligationResolvers,
) (TurnJoinVerdict, error) {
	var verdict TurnJoinVerdict
	if record == nil {
		return verdict, nil
	}
	batchIDs := record.ObligationBatchIDs()
	agentSessionIDs := record.ObligationAgentSessionIDs()
	teamIDs := record.ObligationTeamIDs()
	jobIDs := record.ObligationBackgroundJobIDs()
	verdict.Total = len(batchIDs) + len(agentSessionIDs) + len(teamIDs) + len(jobIDs)

	for _, batchID := range batchIDs {
		if store == nil {
			verdict.MissingBatch++
			continue
		}
		batch, err := store.GetBatch(ctx, batchID)
		if err != nil {
			return verdict, err
		}
		if batch == nil {
			verdict.MissingBatch++
			continue
		}
		verdict.Known++
		if batch.Status.Terminal() {
			verdict.Terminal++
		} else {
			verdict.Pending++
		}
	}

	for _, sessionID := range agentSessionIDs {
		if resolvers.AgentSessions == nil {
			verdict.Unresolved++
			continue
		}
		terminal, found, err := resolvers.AgentSessions.AgentSessionTerminal(ctx, sessionID)
		if err != nil {
			return verdict, err
		}
		if !found {
			verdict.Unresolved++
			continue
		}
		verdict.Known++
		if terminal {
			verdict.Terminal++
		} else {
			verdict.Pending++
		}
	}

	for _, teamID := range teamIDs {
		if resolvers.Teams == nil {
			verdict.Unresolved++
			continue
		}
		terminal, found, err := resolvers.Teams.TeamTerminal(ctx, teamID)
		if err != nil {
			return verdict, err
		}
		if !found {
			verdict.Unresolved++
			continue
		}
		verdict.Known++
		if terminal {
			verdict.Terminal++
		} else {
			verdict.Pending++
		}
	}

	for _, jobID := range jobIDs {
		if resolvers.BackgroundJobs == nil {
			verdict.Unresolved++
			continue
		}
		terminal, found, err := resolvers.BackgroundJobs.BackgroundJobTerminal(ctx, jobID)
		if err != nil {
			return verdict, err
		}
		if !found {
			verdict.Unresolved++
			continue
		}
		verdict.Known++
		if terminal {
			verdict.Terminal++
		} else {
			verdict.Pending++
		}
	}

	return verdict, nil
}

// TurnObligationsSettledWith is the child-session-only form of
// TurnObligationsSettledWithResolvers.
//
// 它只保留给"确定没有 team 义务"的调用方。新增义务族时**不得**再加
// TurnObligationsSettledWithXxx —— 那种"每加一维就加一个函数"的扩张方式
// 曾把这里变成 7 个同名变体，调用方无法判断该用哪个。新义务一律填进
// ObligationResolvers。
func TurnObligationsSettledWith(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	resolver AgentSessionObligationResolver,
) (bool, error) {
	return TurnObligationsSettledWithResolvers(ctx, store, record, ObligationResolvers{
		AgentSessions: resolver,
	})
}

// TurnObligationsSettledWithResolvers is the non-strict (settle / sweep) reading:
// a vanished batch is skipped, every other obligation kind must be readable and
// terminal, and at least one obligation must resolve.
func TurnObligationsSettledWithResolvers(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	resolvers ObligationResolvers,
) (bool, error) {
	verdict, err := JoinTurnObligations(ctx, store, record, resolvers)
	if err != nil {
		return false, err
	}
	return verdict.AllTerminal(false), nil
}

// TurnObligationsAllTerminalWithResolvers is the strict resume-gate reading:
// every listed obligation must have a readable durable row and that row must be
// terminal. Missing job/team/child rows and missing batches block the resume.
//
// 这是唯一的严格入口。此前还有 TurnObligationsAllTerminal 与
// TurnObligationsAllTerminalWithTeams 两层包装，它们只做参数搬运，
// 却让"严格/宽松"与"有没有 team resolver"变成两个正交维度共 7 个名字。
func TurnObligationsAllTerminalWithResolvers(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	resolvers ObligationResolvers,
) (bool, error) {
	verdict, err := JoinTurnObligations(ctx, store, record, resolvers)
	if err != nil {
		return false, err
	}
	return verdict.AllTerminal(true), nil
}

// ObligationProgress summarizes how many obligations of one parked record are
// known terminal. It powers the wait-feedback sweep (progress deltas and the
// single long-silence escalation) without settling or resuming anything.
type ObligationProgress struct {
	Total    int
	Terminal int
}

// AllTerminal reports whether at least one obligation exists and every listed
// obligation is known terminal.
func (p ObligationProgress) AllTerminal() bool {
	return p.Total > 0 && p.Terminal >= p.Total
}

// CountObligationProgress counts obligations with the strict AllTerminal
// reading: a missing row, an unreadable row, or an unwired resolver counts as
// pending (never as completion), so a feedback sweep can only under-report
// progress — it must never tell the parent that more finished than really did.
func CountObligationProgress(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	resolver AgentSessionObligationResolver,
	teamResolver TeamObligationResolver,
) (ObligationProgress, error) {
	return CountObligationProgressWithResolvers(ctx, store, record, ObligationResolvers{
		AgentSessions: resolver,
		Teams:         teamResolver,
	})
}

// CountObligationProgressWithResolvers extends CountObligationProgress to
// background-job obligations. Missing/unreadable rows stay pending, so feedback
// can only under-report progress.
func CountObligationProgressWithResolvers(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	resolvers ObligationResolvers,
) (ObligationProgress, error) {
	verdict, err := JoinTurnObligations(ctx, store, record, resolvers)
	if err != nil {
		return ObligationProgress{}, err
	}
	return ObligationProgress{Total: verdict.Total, Terminal: verdict.Terminal}, nil
}
