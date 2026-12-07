package supervision

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// WakeReasonObligationSettled is the wake reason for a parked turn whose
// obligations all reached a terminal state without any of them being critical.
//
// The lifecycle projection only schedules a wake for critical + action-required
// rows (projection.go), so an all-success cohort — the happy path of the
// subagent_spawn contract ("ending the turn is safe: the host parks the turn and
// auto-resumes it on the child's terminal event") — would otherwise leave the
// turn parked forever: the settle predicate runs at run end, and by then the
// run is already gone. This reason carries that missing edge. It deliberately
// contains no failure/approval keyword, so WakeBudgetClassOf lands it in the
// bounded "other" class and it shares the existing admission/budget machinery.
const WakeReasonObligationSettled = "obligation_settled"

// LifecycleWakeScheduled reports whether ProjectLifecycle scheduled an
// auto-wake for this notification (critical severity that still needs a parent
// decision). Callers use it to avoid scheduling a second, redundant settlement
// wake when the critical path already covers the same terminal event.
func LifecycleWakeScheduled(notification Notification) bool {
	return notification.Severity == SeverityCritical && notification.ActionRequired()
}

func settlementIdentity(record *subagentbatch.TurnSuspension, parkEpoch int64) string {
	if record == nil {
		return ""
	}
	turnID := strings.TrimSpace(record.TurnID)
	episodeID := strings.TrimSpace(record.EpisodeID)
	if turnID == "" || episodeID == "" || parkEpoch <= 0 {
		return ""
	}
	identity := turnID + ":" + episodeID + ":" + strconv.FormatInt(parkEpoch, 10)
	if record.SettlementEpoch > 0 {
		identity += ":e" + strconv.Itoa(record.SettlementEpoch)
	}
	return identity
}

// settlementNotifyKey preserves the historical key for the first settlement of
// a park episode and adds a suffix only for explicit retry epochs. Existing
// delivered-ledger rows therefore keep suppressing true replays without also
// suppressing a bounded results-consumption retry.
// BuildProjectionSettlementWakes materializes wake_ready projection rows as
// transient wakes. They are never persisted: the consumer merges them into the
// drain set so settlement no longer needs a wake_pending row.
func BuildProjectionSettlementWakes(
	ctx context.Context,
	batches subagentbatch.BatchStore,
	rootScopeID string,
) ([]WakePending, error) {
	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	if !ok {
		return nil, nil
	}
	rows, err := projection.ListParkedTurns(ctx, 0)
	if err != nil {
		return nil, err
	}
	rootScopeID = strings.TrimSpace(rootScopeID)
	wakes := make([]WakePending, 0, len(rows))
	for _, row := range rows {
		if row.State != subagentbatch.ParkedTurnStateWakeReady &&
			row.State != subagentbatch.ParkedTurnStateConsumed {
			continue
		}
		record, found, getErr := batches.GetTurnSuspension(ctx, row.SessionID, row.TurnID)
		if getErr != nil {
			return nil, getErr
		}
		if !found || record == nil {
			continue
		}
		parkEpoch := record.ParkedAt.UTC().UnixNano()
		settlementID := settlementIdentity(record, parkEpoch)
		notifyKey := settlementNotifyKey(record, parkEpoch)
		if notifyKey == "" {
			continue
		}
		scope := strings.TrimSpace(row.RootScopeID)
		if scope == "" {
			scope = rootScopeID
		}
		wakes = append(wakes, WakePending{
			WakeID:                "projection:" + notifyKey,
			Transient:             true,
			RootScopeID:           scope,
			TargetParentSessionID: row.SessionID,
			ParentTurnID:          row.TurnID,
			ParentEpisodeID:       row.EpisodeID,
			TurnID:                row.TurnID,
			FinalizationPolicy:    string(subagentbatch.FinalizationPolicyRequired),
			SettlementID:          settlementID,
			SettlementCohortID:    settlementID,
			WakeReason:            WakeReasonObligationSettled,
			EventKind:             WakeEventLifecycle,
			EventSeq:              parkEpoch,
			NotifyKey:             notifyKey,
			CreatedAt:             record.ParkedAt,
		})
	}
	return wakes, nil
}

func settlementNotifyKey(record *subagentbatch.TurnSuspension, parkEpoch int64) string {
	if record == nil || parkEpoch <= 0 {
		return ""
	}
	base := DeriveNotifyKey(strings.TrimSpace(record.TurnID), "", WakeEventLifecycle, parkEpoch)
	if strings.TrimSpace(record.EpisodeID) == "" {
		return base
	}
	if record.SettlementEpoch <= 0 {
		return base
	}
	return fmt.Sprintf("%s-e%d", base, record.SettlementEpoch)
}
