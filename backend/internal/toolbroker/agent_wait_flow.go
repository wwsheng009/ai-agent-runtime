package toolbroker

import (
	"context"
	"fmt"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// AgentWaitFlow is the host-neutral orchestration shell shared by
// subagent_wait implementations.
//
// Hosts provide four data-plane callbacks:
//   - Ledger reads the caller's durable obligation ledger + wait-budget key.
//   - TargetObligations projects explicit wait targets when no parked ledger
//     exists.
//   - Wait opens the actual mailbox/status window.
//   - TerminalResults materializes one terminal obligation cohort.
//
// Budget accounting, terminal cohort delivery, terminal_delta refresh, and
// probe/peek semantics live here so runtime-server and aicli cannot drift.
type AgentWaitFlow struct {
	Budget          *agentcontrol.WaitBudget
	BudgetLimit     int
	Ledger          func(context.Context) ([]AgentWaitObligation, []string, bool, string)
	TargetLedger    func(context.Context, WaitAgentArgs) ([]AgentWaitObligation, []string, bool)
	Wait            func(context.Context, WaitAgentArgs) (*AgentWaitResult, error)
	TerminalRead    func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error)
	TerminalJobRead AgentWaitJobLoader
}

func (f AgentWaitFlow) Run(ctx context.Context, args WaitAgentArgs) (*AgentWaitResult, error) {
	if f.Ledger == nil || f.Wait == nil {
		return nil, fmt.Errorf("agent wait flow: ledger/wait callbacks not configured")
	}
	cohortCtx := snapshotAgentWaitSettlement(ctx)
	obligations, baseline, pending, budgetKey := f.Ledger(cohortCtx)
	directOut := false
	peek := args.Peek
	if len(obligations) == 0 && f.TargetLedger != nil {
		obligations, baseline, pending = f.TargetLedger(cohortCtx, args)
		directOut = len(obligations) > 0
	}
	waitBudgetLimit := f.BudgetLimit
	if len(obligations) > 0 && !pending && !directOut {
		// No wait window is needed, but an empty result would leave the
		// durable synthesis gate closed. Deliver the whole parked cohort.
		f.Budget.Reset(budgetKey)
		result, err := BuildTerminalAgentWaitResult(cohortCtx, nil, obligations, baseline, f.TerminalRead, f.TerminalJobRead)
		if result != nil {
			result.Peek = peek
		}
		return result, err
	}
	if !peek && len(obligations) > 0 && pending && budgetKey != "" {
		// Wait budget exhausted: do not open another active window. The
		// ledger view is still returned; the turn-finalization gate remains
		// the backstop.
		if consecutive, exhausted := f.Budget.Exhausted(budgetKey, waitBudgetLimit); exhausted {
			result := FinalizeAgentWaitResult(&AgentWaitResult{}, time.Now())
			result = ApplyAgentWaitLedger(result, obligations, baseline)
			return SuspendAgentWaitResultForBudget(result, consecutive, waitBudgetLimit), nil
		}
	}
	result, err := f.Wait(ctx, args)
	if err != nil || result == nil {
		return result, err
	}
	result = ApplyAgentWaitLedger(result, obligations, baseline)
	if peek {
		if result != nil {
			result.Peek = true
		}
		return result, nil
	}
	if len(obligations) > 0 {
		// Re-read the ledger after the wait: terminal_delta means "became
		// terminal during this segment", so the pre-wait snapshot cannot
		// supply it. Re-read the source that produced the cohort: a target
		// cohort must never be replaced by the parked-turn ledger, which may
		// be absent or hold a different obligation set, or the target's
		// terminal results would never be materialized.
		cohortCtx = snapshotAgentWaitSettlement(ctx)
		refreshed, _, refreshedPending, refreshedKey := f.refreshCohort(cohortCtx, args, directOut, baseline)
		switch {
		case len(refreshed) == 0:
			// Nothing to refresh from (direct targets can vanish): keep the
			// cohort established before the window and deliver from it.
		case refreshedKey == "" && !directOut:
			// Parked-ledger read failed: fail open, this segment does not
			// consume budget.
		default:
			obligations = refreshed
			// baseline stays the pre-window snapshot: terminal_delta means
			// "became terminal during this segment", so replacing it with the
			// refreshed set would erase every delta.
			result = ApplyAgentWaitLedger(result, obligations, baseline)
			switch {
			case !refreshedPending:
				f.Budget.Reset(budgetKey)
				return BuildTerminalAgentWaitResult(cohortCtx, result, obligations, baseline, f.TerminalRead, f.TerminalJobRead)
			case result.Interrupted:
				// steer/ESC ended the window early; it is not a spent segment.
			default:
				consecutive, exhausted := f.Budget.Observe(budgetKey, len(result.TerminalDelta) > 0, waitBudgetLimit)
				result = StampAgentWaitBudget(result, consecutive, waitBudgetLimit)
				if exhausted {
					result = SuspendAgentWaitResultForBudget(result, consecutive, waitBudgetLimit)
				}
			}
		}
	}
	return result, nil
}

// refreshCohort re-reads the cohort after a wait window, using the same source
// that produced it: explicit wait targets for a direct cohort, the parked turn
// ledger otherwise. It never substitutes one source for the other.
func (f AgentWaitFlow) refreshCohort(
	ctx context.Context,
	args WaitAgentArgs,
	directOut bool,
	baseline []string,
) ([]AgentWaitObligation, []string, bool, string) {
	if !directOut {
		return f.Ledger(ctx)
	}
	if f.TargetLedger == nil {
		return nil, baseline, false, ""
	}
	obligations, refreshedBaseline, pending := f.TargetLedger(ctx, args)
	if len(obligations) == 0 {
		return nil, baseline, false, ""
	}
	return obligations, refreshedBaseline, pending, "direct"
}
