package supervision

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// ReconcileParkedTurn is the single per-record action for a parked turn: project
// the optional cache hook, schedule the settlement wake when the durable ledger
// is fully terminal, and ask the host to drain the wake it just scheduled. It
// deliberately does not clear the suspension; only parent run-end settlement or
// an explicit abandon may do that.
//
// The sweep and the post-park dispatch-before-park repair both call this, so the
// ordering-window and periodic paths can never disagree.
func ReconcileParkedTurn(
	ctx context.Context,
	host SettledSweepHost,
	record *subagentbatch.TurnSuspension,
) (bool, error) {
	if record == nil {
		return false, nil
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
	result, err := service.NudgeRecord(ctx, record)
	return result.Armed, err
}

// ReconcileParkedSession is the session-level entry: it scans every durable
// suspension for one parent session and reconciles each record. Terminal
// projectors, the post-park repair, and the periodic sweep therefore share one
// action; only the trigger differs.
func ReconcileParkedSession(
	ctx context.Context,
	host SettledSweepHost,
	parentSessionID, rootScopeID string,
) (bool, error) {
	if host.Batches == nil {
		return false, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	records, err := host.Batches.ListTurnSuspensions(ctx, parentSessionID)
	if err != nil {
		return false, err
	}
	host.RootScopeID = strings.TrimSpace(rootScopeID)
	scheduledAny := false
	for _, record := range records {
		if record == nil {
			continue
		}
		scheduled, reconcileErr := ReconcileParkedTurn(ctx, host, record)
		if reconcileErr != nil {
			return scheduledAny, reconcileErr
		}
		if scheduled {
			scheduledAny = true
		}
	}
	return scheduledAny, nil
}
