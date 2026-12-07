package supervision

import (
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
