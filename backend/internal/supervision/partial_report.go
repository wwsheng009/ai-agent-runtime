package supervision

import (
	"context"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// WakeReasonPartialReport marks a progress-only resume: the turn stays parked
// and the parent must decide rather than finalize.
const WakeReasonPartialReport = "partial_report"

// PartialReport is one bounded progress delivery for a parked parent turn. It
// is deliberately not a settlement: the turn stays parked and the settlement
// path still owns completion.
type PartialReport struct {
	Record  *subagentbatch.TurnSuspension
	Delta   []subagentbatch.ObligationView
	Verdict subagentbatch.TurnJoinVerdict
	Reason  string
}

// PartialReportSink delivers one partial report into the parent turn. A nil
// error means the report was accepted; the watermark then advances exactly once.
type PartialReportSink func(ctx context.Context, report PartialReport) error

// PartialReportConfig is the supervision-level policy; zero values take the
// documented defaults.
type PartialReportConfig = subagentbatch.PartialReportConfig

// DefaultPartialReportConfig returns the documented defaults.
func DefaultPartialReportConfig() PartialReportConfig {
	return subagentbatch.DefaultPartialReportConfig()
}

// ReportParkedTurn is the single partial-completion step shared by the edge
// trigger and the fallback sweep:
//
//  1. read the obligation views once;
//  2. stop when every obligation is terminal (settlement wins);
//  3. compute the terminal delta not yet reported;
//  4. apply the delivery gate (failure immediate, success coalesced, budget);
//  5. deliver through the sink;
//  6. on success advance the durable watermark with one CAS write.
//
// A delivery failure leaves the watermark untouched so the 5-minute sweep can
// retry the same delta. A stale CAS returns false without delivering again.
func ReportParkedTurn(
	ctx context.Context,
	store subagentbatch.BatchStore,
	record *subagentbatch.TurnSuspension,
	resolvers subagentbatch.ObligationResolvers,
	now time.Time,
	cfg PartialReportConfig,
	sink PartialReportSink,
) (bool, error) {
	if record == nil || store == nil || sink == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Re-read the aggregate so a stale caller record cannot replay an already
	// reported delta; the row is the authority for watermark and version.
	fresh, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	if err != nil {
		return false, err
	}
	if !found || fresh == nil {
		return false, nil
	}
	record = fresh
	views, err := subagentbatch.JoinObligationViews(ctx, store, record, resolvers)
	if err != nil {
		return false, err
	}
	verdict := subagentbatch.VerdictFromObligationViews(views)
	if verdict.AllTerminal(false) {
		return false, nil
	}
	delta := subagentbatch.NewlyTerminalObligations(views, record.ReportedObligationIDs)
	due, reason := subagentbatch.PartialReportDue(record, delta, now, cfg)
	if !due {
		return false, nil
	}
	if err := sink(ctx, PartialReport{Record: record, Delta: delta, Verdict: verdict, Reason: reason}); err != nil {
		return false, err
	}
	stateStore, ok := store.(subagentbatch.TurnStateStore)
	if !ok {
		return false, nil
	}
	ids := make([]string, 0, len(delta))
	for _, view := range delta {
		ids = append(ids, view.ID)
	}
	written, err := stateStore.MarkPartialReportDelivered(ctx, record.SessionID, record.TurnID, record.Version, ids, now)
	if err != nil {
		return false, err
	}
	return written, nil
}
