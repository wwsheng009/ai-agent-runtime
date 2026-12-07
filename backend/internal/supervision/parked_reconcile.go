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
	parentSessionID := strings.TrimSpace(record.SessionID)
	if parentSessionID == "" {
		return false, nil
	}
	rootScopeID := strings.TrimSpace(host.RootScopeID)
	if rootScopeID == "" {
		rootScopeID = strings.TrimSpace(record.RootScopeID)
	}
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if host.Observe != nil {
		host.Observe(record)
	}
	projection, hasProjection := host.Batches.(subagentbatch.TurnStateStore)
	var scheduled bool
	if hasProjection {
		settled, settleErr := subagentbatch.TurnObligationsAllTerminalWithResolvers(
			ctx, host.Batches, record, host.Resolvers,
		)
		if settleErr != nil {
			return false, settleErr
		}
		if !settled {
			// Edge path: a terminal child arrived while siblings are still
			// running. Deliver one bounded progress report (or nothing when the
			// gate says the delta was already reported).
			if reportErr := host.reportPartial(ctx, record); reportErr != nil {
				return false, reportErr
			}
			return false, nil
		}
		armed, armErr := projection.MarkTurnWakeReady(ctx, parentSessionID, record.TurnID)
		if armErr != nil {
			return false, armErr
		}
		scheduled = armed
		if !scheduled {
			// A previous sweep already armed this row; the drain still needs to
			// run so the consumer can synthesize and deliver it.
			if current, found, getErr := host.Batches.GetTurnSuspension(ctx, parentSessionID, record.TurnID); getErr == nil &&
				found && current != nil && (current.State == subagentbatch.TurnStateWakeReady ||
				current.State == subagentbatch.TurnStateConsumed) {
				scheduled = true
			}
		}
	}
	// A non-terminal record (or a record without turn/park identity) schedules
	// nothing; draining then would ask the host to deliver a wake that does not
	// exist.
	if scheduled && host.Drain != nil {
		host.Drain(rootScopeID, parentSessionID)
	}
	return scheduled, nil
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
