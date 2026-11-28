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

// ScheduleSettledTurnWake schedules one durable settlement wake when the parent
// session owns a parked turn whose obligations are all *known* terminal
// (TurnObligationsAllTerminal: a child without a lifecycle row still counts as
// running). It is called right after a child-completion projection that did not
// itself schedule a lifecycle wake; the caller then drains the wake through the
// normal MaybeWakeParent path.
//
// Best-effort and read-only: an unwired batch store, a missing resolver or an
// unreadable row simply leaves the turn parked (the previous behavior). The
// notify key is scoped to the park episode (turn id + parked_at), so repeated
// calls for the same episode collapse into one delivered wake even when several
// children finish in sequence, while a later park episode of the same managed
// turn keeps its own deliverable identity (2026-10-13 field regression: a
// shared per-turn key made the second settlement look like a replay of the
// already-delivered first one, so the parent never resumed and the session
// stayed on "Waiting for subagents" until a manual prompt).
func ScheduleSettledTurnWake(
	ctx context.Context,
	batches subagentbatch.BatchStore,
	resolver subagentbatch.AgentSessionObligationResolver,
	scheduler *WakeScheduler,
	parentSessionID, rootScopeID string,
) (bool, error) {
	return ScheduleSettledTurnWakeWithTeams(ctx, batches, resolver, nil, scheduler, parentSessionID, rootScopeID)
}

// ScheduleSettledTurnWakeWithTeams is ScheduleSettledTurnWake extended to
// team-run obligations (team:): a parked turn may also be waiting on
// team_spawn runs, so the terminal verdict must consult the team control plane.
// A nil team resolver keeps the previous conservative behavior (a record
// carrying team obligations never settles).
func ScheduleSettledTurnWakeWithTeams(
	ctx context.Context,
	batches subagentbatch.BatchStore,
	resolver subagentbatch.AgentSessionObligationResolver,
	teamResolver subagentbatch.TeamObligationResolver,
	scheduler *WakeScheduler,
	parentSessionID, rootScopeID string,
) (bool, error) {
	return ScheduleSettledTurnWakeWithResolvers(ctx, batches, subagentbatch.ObligationResolvers{
		AgentSessions: resolver,
		Teams:         teamResolver,
	}, scheduler, parentSessionID, rootScopeID)
}

// ScheduleSettledTurnWakeWithResolvers is the full-obligation-kind form of
// ScheduleSettledTurnWakeWithTeams. Required background-job settlements use the
// same park-episode identity as batches/teams.
func ScheduleSettledTurnWakeWithResolvers(
	ctx context.Context,
	batches subagentbatch.BatchStore,
	resolvers subagentbatch.ObligationResolvers,
	scheduler *WakeScheduler,
	parentSessionID, rootScopeID string,
) (bool, error) {
	if batches == nil || scheduler == nil {
		return false, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return false, nil
	}
	rootScopeID = strings.TrimSpace(rootScopeID)
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	records, err := batches.ListTurnSuspensions(ctx, parentSessionID)
	if err != nil {
		return false, err
	}
	legacyScheduled := false
	for _, record := range records {
		scheduled, scheduleErr := scheduleSettledTurnWakeRecord(
			ctx, batches, resolvers, scheduler, record, parentSessionID, rootScopeID,
		)
		if scheduleErr != nil {
			return false, scheduleErr
		}
		if scheduled && record != nil && strings.TrimSpace(record.EpisodeID) != "" {
			return true, nil
		}
		if scheduled {
			// Legacy record without an episode can only become a durable
			// notification (admission rejects automatic resume). Keep scanning
			// so a valid parked record is not starved by it.
			legacyScheduled = true
		}
	}
	return legacyScheduled, nil
}

// ScheduleSettledTurnWakeForRecord schedules one settlement wake for the exact
// parked record the caller just observed. Unlike the session-wide scanner this
// cannot pick a different (older/orphan) suspension row after a retry epoch was
// advanced on the record at hand.
func ScheduleSettledTurnWakeForRecord(
	ctx context.Context,
	batches subagentbatch.BatchStore,
	resolvers subagentbatch.ObligationResolvers,
	scheduler *WakeScheduler,
	record *subagentbatch.TurnSuspension,
	parentSessionID, rootScopeID string,
) (bool, error) {
	return scheduleSettledTurnWakeRecord(
		ctx, batches, resolvers, scheduler, record, parentSessionID, rootScopeID,
	)
}

func scheduleSettledTurnWakeRecord(
	ctx context.Context,
	batches subagentbatch.BatchStore,
	resolvers subagentbatch.ObligationResolvers,
	scheduler *WakeScheduler,
	record *subagentbatch.TurnSuspension,
	parentSessionID, rootScopeID string,
) (bool, error) {
	if batches == nil || scheduler == nil || record == nil {
		return false, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	rootScopeID = strings.TrimSpace(rootScopeID)
	if parentSessionID == "" {
		return false, nil
	}
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// A record without turn/park identity cannot target a wake at all. An empty
	// episode is kept as a legacy notification-only wake (the scanner continues
	// past it), matching the pre-identity compatibility contract.
	if strings.TrimSpace(record.TurnID) == "" ||
		record.ParkedAt.IsZero() {
		return false, nil
	}
	settled, err := subagentbatch.TurnObligationsAllTerminalWithResolvers(ctx, batches, record, resolvers)
	if err != nil || !settled {
		return false, err
	}
	parkEpoch := record.ParkedAt.UTC().UnixNano()
	settlementID := settlementIdentity(record, parkEpoch)
	notifyKey := settlementNotifyKey(record, parkEpoch)
	result, err := scheduler.ScheduleWake(ctx, WakeRequest{
		RootScopeID:           rootScopeID,
		TargetParentSessionID: parentSessionID,
		WakeReason:            WakeReasonObligationSettled,
		TurnID:                record.TurnID,
		ParentEpisodeID:       strings.TrimSpace(record.EpisodeID),
		FinalizationPolicy:    string(subagentbatch.FinalizationPolicyRequired),
		SettlementID:          settlementID,
		SettlementCohortID:    settlementID,
		EventKind:             WakeEventLifecycle,
		EventSeq:              parkEpoch,
		NotifyKey:             notifyKey,
	})
	if err != nil {
		return false, err
	}
	if result.Suppressed || strings.TrimSpace(result.WakeID) == "" {
		return false, nil
	}
	return true, nil
}

// settlementIdentity is stable across replays of the same parked episode and
// changes when the same turn parks again under a new episode/epoch.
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
