package supervision

import (
	"context"
	"errors"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// RecoverStalledTurns repairs parked turns whose resume was marked running but
// whose parent run never happened (process death between the running marker and
// the actor run, ESC during the injected turn, crash, provider 404 storm).
//
// These rows hold no lease, so neither RecoverExpired (delivering only) nor
// Sweep (parked only) can ever visit them again: the session keeps rendering
// "Waiting for subagents" with every child already finished.
//
// The parent-runnable gate is what makes this safe: a turn whose parent is
// still executing is genuinely in flight and is skipped, so a legitimately long
// parent run is never re-injected.
func (s *TurnResumeService) RecoverStalledTurns(ctx context.Context, before time.Time, limit int) (int, error) {
	if s == nil || s.Host.Batches == nil {
		return 0, nil
	}
	store, ok := s.Host.Batches.(subagentbatch.TurnStallRecoveryStore)
	if !ok || store == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 64
	}
	rows, err := store.ListStalledRunningTurns(ctx, before, limit)
	if err != nil {
		return 0, err
	}
	recovered := 0
	var recoverErr error
	for _, row := range rows {
		if row == nil {
			continue
		}
		if s.Host.Runnable != nil && !s.Host.Runnable(ctx, resumeRootScopeID(row, s.Host.RootScopeID), row.SessionID, "") {
			continue
		}
		reopened, reopenErr := store.ReopenRunningTurn(ctx, row.SessionID, row.TurnID, row.Version, time.Now().UTC())
		if reopenErr != nil {
			recoverErr = errors.Join(recoverErr, reopenErr)
			continue
		}
		if !reopened {
			continue
		}
		recovered++
		if _, nudgeErr := s.Nudge(ctx, row.SessionID, row.TurnID); nudgeErr != nil {
			recoverErr = errors.Join(recoverErr, nudgeErr)
		}
	}
	return recovered, recoverErr
}

// RecoverExhaustedTurns repairs legacy budgets spent by run-end accounting
// rather than accepted deliveries. It does not reset a modern delivery budget.
//
// CLI and API use the same store capability: a version/epoch CAS and durable
// one-shot receipt commit together. The cutoff only narrows eligibility; later
// ticks and new processes must not grant another reset to the same episode (or
// anonymous legacy park). Strict join and unread results remain prerequisites.
func (s *TurnResumeService) RecoverExhaustedTurns(ctx context.Context, parkedBefore time.Time, limit int) (int, error) {
	if s == nil || s.Host.Batches == nil {
		return 0, nil
	}
	repairStore, ok := s.Host.Batches.(subagentbatch.TurnLegacyRepairStore)
	if !ok || repairStore == nil {
		// Never substitute the repeatable, explicit operator reset here.
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 64
	}
	records, err := s.Host.Batches.ListAllTurnSuspensions(ctx)
	if err != nil {
		return 0, err
	}
	recovered := 0
	var recoverErr error
	for _, record := range records {
		if recovered >= limit {
			break
		}
		if record == nil || record.Status != subagentbatch.TurnStatusParked {
			continue
		}
		if !record.ResultsRetryExhausted() {
			continue
		}
		if !parkedBefore.IsZero() && !record.ParkedAt.Before(parkedBefore) {
			continue
		}
		verdict, joinErr := subagentbatch.JoinTurnObligations(ctx, s.Host.Batches, record, s.Host.Resolvers)
		if joinErr != nil {
			recoverErr = errors.Join(recoverErr, joinErr)
			continue
		}
		// Only a fully settled segment is worth another delivery; a turn with
		// running obligations is waiting for work, not for a receipt.
		if !verdict.AllTerminal(true) {
			continue
		}
		repaired, repairErr := repairStore.RepairLegacyTurnAttempt(
			ctx, record,
			subagentbatch.MaxUnconsumedSettlementRetries, time.Now().UTC(),
		)
		if repairErr != nil {
			recoverErr = errors.Join(recoverErr, repairErr)
			continue
		}
		if !repaired {
			continue
		}
		recovered++
		if _, nudgeErr := s.Nudge(ctx, record.SessionID, record.TurnID); nudgeErr != nil {
			recoverErr = errors.Join(recoverErr, nudgeErr)
		}
	}
	return recovered, recoverErr
}

// stalledTurnCutoff is the age after which a running row with an idle parent is
// treated as an abandoned resume. The parent-runnable gate is the primary
// safety check; this window only protects the milliseconds between the running
// marker and the actor run.
const stalledTurnCutoff = 90 * time.Second

// RecoverStalled is the convenience entry used by the periodic sweep: it
// applies the documented cutoff instead of an explicit timestamp.
func (s *TurnResumeService) RecoverStalled(ctx context.Context, now time.Time, limit int) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.RecoverStalledTurns(ctx, now.Add(-stalledTurnCutoff), limit)
}
