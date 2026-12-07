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
// resumeHost projects the sweep host onto the single Nudge host shape.
func (h SettledSweepHost) resumeHost() TurnResumeHost {
	return TurnResumeHost{
		Batches:             h.Batches,
		Resolvers:           h.Resolvers,
		RootScopeID:         h.RootScopeID,
		Observe:             h.Observe,
		Drain:               h.Drain,
		PartialReport:       h.PartialReport,
		PartialReportConfig: h.PartialReportConfig,
		InjectResume:        h.InjectResume,
		Runnable:            h.Runnable,
	}
}

func ReconcileParkedTurn(
	ctx context.Context,
	host SettledSweepHost,
	record *subagentbatch.TurnSuspension,
) (bool, error) {
	if record == nil {
		return false, nil
	}
	service := TurnResumeService{Host: host.resumeHost()}
	result, err := service.NudgeRecord(ctx, record)
	return result.Armed, err
}

// ReconcileParkedSession is the session-level entry: it scans every durable
// suspension for one parent session and reconciles each record. Terminal
// projectors, the post-park repair, and the periodic sweep therefore share one
// action; only the trigger differs.
func NudgeParkedSession(
	ctx context.Context,
	host SettledSweepHost,
	parentSessionID, rootScopeID string,
) (int, error) {
	if host.Batches == nil {
		return 0, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	host.RootScopeID = strings.TrimSpace(rootScopeID)
	return NudgeSession(ctx, host.resumeHost(), parentSessionID)
}
