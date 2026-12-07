package supervision

import (
	"context"
	"errors"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// SettledSweepOutcome is the provider-neutral count of one parked-turn sweep.
// Hosts map it onto their own diagnostic type; the policy lives here.
type SettledSweepOutcome struct {
	Supported      bool
	Scanned        int
	WakesScheduled int
	Retained       int
	Failed         int
}

// SettledSweepHost supplies the host-specific I/O for one sweep pass. Every
// field except Batches is optional; a nil Drain only skips the immediate drain
// request.
type SettledSweepHost struct {
	Batches   subagentbatch.BatchStore
	Resolvers subagentbatch.ObligationResolvers
	Scheduler *WakeScheduler

	// RootScopeID optionally overrides the record's own root scope. Nested
	// leads park under their session id but supervise under the root session
	// tree, so a session-level caller must be able to carry its scope in.
	RootScopeID string
	// Drain asks the host dispatcher to deliver the wake just scheduled.
	Drain func(rootScopeID, sessionID string)
	// Observe is an optional read-only projection hook (for example, repairing
	// the host's parked-state cache). It must never settle or clear the record.
	Observe func(*subagentbatch.TurnSuspension)
	// PartialReport optionally delivers a progress-only resume when the turn is
	// not fully terminal. A nil hook keeps the pre-partial behavior.
	PartialReport func(ctx context.Context, report PartialReport) error
	// PartialReportConfig configures the delta gate; its zero value uses the
	// package defaults.
	PartialReportConfig PartialReportConfig
	// InjectResume optionally delivers Nudge decisions directly, without a
	// durable wake row. Nil keeps the legacy arm+drain path.
	InjectResume ResumeInjector
}

// reportPartial runs the partial-completion step for one non-settled record.
func (h SettledSweepHost) reportPartial(ctx context.Context, record *subagentbatch.TurnSuspension) error {
	if h.PartialReport == nil || record == nil {
		return nil
	}
	cfg := h.PartialReportConfig
	if cfg.Debounce == 0 && cfg.MinGap == 0 && cfg.MaxPerEpoch == 0 && cfg.FallbackInterval == 0 {
		cfg = DefaultPartialReportConfig()
	}
	_, err := ReportParkedTurn(ctx, h.Batches, record, h.Resolvers, time.Now().UTC(), cfg, h.PartialReport)
	return err
}

// SweepSettledParkedTurns is the single third-layer self-heal loop: scan the
// durable ledger, schedule a wake for every fully terminal parked turn, and ask
// the host to drain it. It never clears a suspension: only parent run-end
// settlement or an explicit abandon may do that.
func SweepSettledParkedTurns(ctx context.Context, host SettledSweepHost) (SettledSweepOutcome, error) {
	outcome := SettledSweepOutcome{}
	var sweepErr error
	if host.Batches == nil {
		return outcome, nil
	}
	outcome.Supported = true
	if ctx == nil {
		ctx = context.Background()
	}
	sweepCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	records, err := sweepParkedTurnRecords(sweepCtx, host.Batches)
	if err != nil {
		return outcome, err
	}
	service := TurnResumeService{Host: TurnResumeHost{
		Batches:             host.Batches,
		Resolvers:           host.Resolvers,
		RootScopeID:         host.RootScopeID,
		Observe:             host.Observe,
		Drain:               host.Drain,
		PartialReport:       host.PartialReport,
		PartialReportConfig: host.PartialReportConfig,
	}}
	for _, record := range records {
		if record == nil {
			continue
		}
		outcome.Scanned++
		result, err := service.NudgeRecord(sweepCtx, record)
		if err != nil {
			outcome.Failed++
			sweepErr = errors.Join(sweepErr, err)
			continue
		}
		if result.Armed {
			outcome.WakesScheduled++
		}
		if result.Settled {
			outcome.Retained++
		}
	}
	return outcome, sweepErr
}

// sweepParkedTurnRecords prefers the S8 projection as the work-set index. It
// loads each record by identity so the settlement verdict still reads the
// durable obligation ledger. The legacy store-wide scan remains the fallback
// for stores that do not implement the projection.
func sweepParkedTurnRecords(ctx context.Context, batches subagentbatch.BatchStore) ([]*subagentbatch.TurnSuspension, error) {
	projection, ok := batches.(subagentbatch.TurnStateStore)
	if !ok {
		return batches.ListAllTurnSuspensions(ctx)
	}
	rows, err := projection.ListTurns(ctx, 0)
	if err != nil {
		return nil, err
	}
	records := make([]*subagentbatch.TurnSuspension, 0, len(rows))
	for _, row := range rows {
		record, found, getErr := batches.GetTurnSuspension(ctx, row.SessionID, row.TurnID)
		if getErr != nil {
			return nil, getErr
		}
		if !found || record == nil {
			// A projection row without a suspension is stale; the settle/clear
			// path removes it and the legacy scan never saw it either.
			continue
		}
		records = append(records, record)
	}
	return records, nil
}
