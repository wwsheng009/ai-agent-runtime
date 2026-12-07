package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newTestStore(t *testing.T, name string) *SQLiteSupervisionStore {
	t.Helper()
	store, err := NewSQLiteSupervisionStore(&StoreConfig{
		DSN: "file:" + name + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testNotification(subjectID string, seq int64) Notification {
	return Notification{
		RootScopeID:           "root-session-1",
		TargetParentSessionID: "root-session-1",
		SubjectKind:           SubjectAgentRun,
		SubjectID:             subjectID,
		SubjectVersion:        1,
		EventSeq:              seq,
		EventType:             "timeout",
		Severity:              SeverityCritical,
		SupervisionState:      SupervisionTimedOut,
		Reason:                "execution deadline exceeded",
		DecisionState:         DecisionUnacknowledged,
		ResolutionState:       ResolutionUnresolved,
	}
}

// TestSQLiteStore_UpsertNotification_IdempotentKey verifies doc 6.3 rule 2:
// the same idempotency key (root_scope + subject + version + event_type)
// refreshes the same row instead of creating a duplicate.
func TestSQLiteStore_UpsertNotification_IdempotentKey(t *testing.T) {
	store := newTestStore(t, "supervision-upsert-idem")
	ctx := context.Background()

	first, err := store.UpsertNotification(ctx, testNotification("agent-1", 10))
	require.NoError(t, err)
	require.NotEmpty(t, first.NotificationID)
	require.Equal(t, int64(1), first.Version)

	// Same subject/version/event_type with a newer seq and state.
	updated := testNotification("agent-1", 11)
	updated.Reason = "deadline exceeded again"
	updated.SupervisionState = SupervisionOrphaned
	second, err := store.UpsertNotification(ctx, updated)
	require.NoError(t, err)
	require.NoError(t, err)
	require.Equal(t, first.NotificationID, second.NotificationID, "idempotency key must reuse the same row")
	require.Equal(t, int64(2), second.Version)
	require.Equal(t, int64(11), second.EventSeq)
	require.Equal(t, SupervisionOrphaned, second.SupervisionState)

	// A different subject gets its own row.
	other, err := store.UpsertNotification(ctx, testNotification("agent-2", 10))
	require.NoError(t, err)
	require.NotEqual(t, first.NotificationID, other.NotificationID)
}

func TestSQLiteStore_UpsertNotification_ReplayDoesNotRegressAllocatedCursor(t *testing.T) {
	store := newTestStore(t, "supervision-upsert-replay-cursor")
	ctx := context.Background()

	projected := testNotification("agent-replay", 0)
	first, err := store.UpsertNotification(ctx, projected)
	require.NoError(t, err)
	require.Equal(t, int64(1), first.EventSeq)

	// Projection events use zero as the "allocate a root-scoped cursor"
	// sentinel. An at-least-once replay of the same idempotency key must retain
	// the allocated sequence instead of moving the durable row back to zero.
	replayed, err := store.UpsertNotification(ctx, projected)
	require.NoError(t, err)
	require.Equal(t, first.NotificationID, replayed.NotificationID)
	require.Equal(t, first.EventSeq, replayed.EventSeq)

	stored, err := store.GetNotification(ctx, first.NotificationID)
	require.NoError(t, err)
	require.Equal(t, first.EventSeq, stored.EventSeq)

	digest, err := BuildDigest(ctx, store, DigestRequest{
		RootScopeID:           "root-session-1",
		TargetParentSessionID: "root-session-1",
		AfterSeq:              first.EventSeq,
	})
	require.NoError(t, err)
	require.Empty(t, digest.Items, "advanced cursor must exclude an idempotent replay")
}

func TestSQLiteStore_UpsertNotification_ExplicitOlderCursorDoesNotRegress(t *testing.T) {
	store := newTestStore(t, "supervision-upsert-older-cursor")
	ctx := context.Background()

	first, err := store.UpsertNotification(ctx, testNotification("agent-older", 10))
	require.NoError(t, err)

	older := testNotification("agent-older", 9)
	replayed, err := store.UpsertNotification(ctx, older)
	require.NoError(t, err)
	require.Equal(t, first.EventSeq, replayed.EventSeq)
}

// TestSQLiteStore_Notification_SeenDeliveredAck covers the delivery and
// decision sequence: delivered -> seen -> acknowledged (CAS), and that acked
// items leave the unresolved set.
func TestSQLiteStore_Notification_SeenDeliveredAck(t *testing.T) {
	store := newTestStore(t, "supervision-ack-seq")
	ctx := context.Background()
	now := time.Now().UTC()

	n, err := store.UpsertNotification(ctx, testNotification("agent-ack", 20))
	require.NoError(t, err)

	require.NoError(t, store.MarkNotificationDelivered(ctx, n.NotificationID, now))
	seen, err := store.GetNotification(ctx, n.NotificationID)
	require.NoError(t, err)
	require.Equal(t, DeliveryDelivered, seen.DeliveryState)
	require.NotNil(t, seen.DeliveredAt)

	require.NoError(t, store.MarkNotificationSeen(ctx, n.NotificationID, now))
	seen, err = store.GetNotification(ctx, n.NotificationID)
	require.NoError(t, err)
	require.Equal(t, DeliverySeen, seen.DeliveryState)

	// Stale CAS must fail.
	ok, err := store.AcknowledgeNotification(ctx, n.NotificationID, now, 99)
	require.NoError(t, err)
	require.False(t, ok, "stale version must not ack")

	ok, err = store.AcknowledgeNotification(ctx, n.NotificationID, now, seen.Version)
	require.NoError(t, err)
	require.True(t, ok)

	acked, err := store.GetNotification(ctx, n.NotificationID)
	require.NoError(t, err)
	require.Equal(t, DecisionAcknowledged, acked.DecisionState)
	require.False(t, acked.Unresolved())

	// Ack does not delete the row: the default listing is resolution-based,
	// so an acknowledged-but-unresolved item is still visible (but never
	// action-required). Resolving removes it.
	items, err := store.ListNotifications(ctx, NotificationFilter{RootScopeID: "root-session-1"})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, DecisionAcknowledged, items[0].DecisionState)
	require.False(t, items[0].ActionRequired())

	ok, err = store.ResolveNotification(ctx, n.NotificationID, ResolutionClosed, now, acked.Version)
	require.NoError(t, err)
	require.True(t, ok)

	items, err = store.ListNotifications(ctx, NotificationFilter{RootScopeID: "root-session-1"})
	require.NoError(t, err)
	require.Len(t, items, 0, "resolved items leave the unresolved listing")
}

// TestSQLiteStore_Notification_DeferReentry verifies defer semantics: a
// deferred-not-due item stays out of the action-required set; a deferred-past
// item re-enters it (doc 6.3 rule 6 / doc 6.4 defer re-entry).
func TestSQLiteStore_Notification_DeferReentry(t *testing.T) {
	store := newTestStore(t, "supervision-defer")
	ctx := context.Background()
	now := time.Now().UTC()

	n, err := store.UpsertNotification(ctx, testNotification("agent-defer", 30))
	require.NoError(t, err)

	future := now.Add(24 * time.Hour)
	ok, err := store.DeferNotification(ctx, n.NotificationID, future, "checking manually", n.Version)
	require.NoError(t, err)
	require.True(t, ok)

	deferred, err := store.GetNotification(ctx, n.NotificationID)
	require.NoError(t, err)
	require.Equal(t, DecisionDeferred, deferred.DecisionState)
	require.True(t, deferred.Unresolved(), "defer is not acknowledgement")
	require.False(t, deferred.ActionRequired(), "not due yet")

	past := now.Add(-time.Hour)
	ok, err = store.DeferNotification(ctx, n.NotificationID, past, "re-check now", deferred.Version)
	require.NoError(t, err)
	require.True(t, ok)

	due, err := store.GetNotification(ctx, n.NotificationID)
	require.NoError(t, err)
	require.True(t, due.ActionRequired(), "deferred past due re-enters the digest")
}

// TestSQLiteStore_Notification_Resolve verifies resolution leaves the
// unresolved set and is recoverable via IncludeResolved.
func TestSQLiteStore_Notification_Resolve(t *testing.T) {
	store := newTestStore(t, "supervision-resolve")
	ctx := context.Background()
	now := time.Now().UTC()

	n, err := store.UpsertNotification(ctx, testNotification("agent-resolve", 40))
	require.NoError(t, err)

	ok, err := store.ResolveNotification(ctx, n.NotificationID, ResolutionRecovered, now, n.Version)
	require.NoError(t, err)
	require.True(t, ok)

	items, err := store.ListNotifications(ctx, NotificationFilter{RootScopeID: "root-session-1"})
	require.NoError(t, err)
	require.Len(t, items, 0, "resolved items must leave the unresolved set")

	items, err = store.ListNotifications(ctx, NotificationFilter{RootScopeID: "root-session-1", IncludeResolved: true})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, ResolutionRecovered, items[0].ResolutionState)
}

// TestSQLiteStore_LastNotificationSeq verifies the per-root-scope high-water
// mark used by preflight cursors.
func TestSQLiteStore_LastNotificationSeq(t *testing.T) {
	store := newTestStore(t, "supervision-seq")
	ctx := context.Background()

	_, err := store.UpsertNotification(ctx, testNotification("agent-seq-1", 100))
	require.NoError(t, err)
	_, err = store.UpsertNotification(ctx, testNotification("agent-seq-2", 200))
	require.NoError(t, err)

	seq, err := store.LastNotificationSeq(ctx, "root-session-1")
	require.NoError(t, err)
	require.Equal(t, int64(200), seq)

	seq, err = store.LastNotificationSeq(ctx, "other-root")
	require.NoError(t, err)
	require.Equal(t, int64(0), seq)
}

// TestSQLiteStore_WakePending_ClaimIdempotent verifies doc 6.5 rule 3:
// a wake request is claimed exactly once and resolved rows disappear.
func TestSQLiteStore_WakePending_ClaimIdempotent(t *testing.T) {
	store := newTestStore(t, "supervision-wake")
	ctx := context.Background()
	now := time.Now().UTC()

	wake := WakePending{
		WakeID:                "wake-1",
		RootScopeID:           "root-session-1",
		TargetParentSessionID: "root-session-1",
		WakeReason:            "timeout",
		DedupKey:              "root-session-1|agent-wake|timeout",
		CreatedAt:             now,
	}
	require.NoError(t, store.InsertWakePending(ctx, wake))

	items, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-session-1", UnclaimedOnly: true})
	require.NoError(t, err)
	require.Len(t, items, 1)

	ok, err := store.ClaimWakePending(ctx, "wake-1", "turn-scheduler", now)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = store.ClaimWakePending(ctx, "wake-1", "turn-scheduler-2", now)
	require.NoError(t, err)
	require.False(t, ok, "wake must be claimed exactly once")

	require.NoError(t, store.ResolveWakePending(ctx, "wake-1"))
	items, err = store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-session-1", UnclaimedOnly: true})
	require.NoError(t, err)
	require.Len(t, items, 0)
}

func TestSQLiteStore_WakePending_ClaimFenceSurvivesExpiryAndRecovery(t *testing.T) {
	store := newTestStore(t, "supervision-wake-claim-fence")
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, id := range []string{"wake-reclaim", "wake-submitting", "wake-accepted"} {
		require.NoError(t, store.InsertWakePending(ctx, WakePending{
			WakeID:      id,
			RootScopeID: "root-wake-fence",
			WakeReason:  "child.failed",
			DedupKey:    "root-wake-fence|" + id,
		}))
	}
	require.NoError(t, store.MarkWakeDeliveryAccepted(ctx, []string{"wake-accepted"}, true))

	for _, id := range []string{"wake-reclaim", "wake-submitting", "wake-accepted"} {
		won, err := store.ClaimWakePending(ctx, id, "owner-a", now)
		require.NoError(t, err)
		require.True(t, won)
	}
	expiredRenewal, err := store.RenewWakePending(
		ctx,
		[]string{"wake-reclaim"},
		"owner-a",
		now.Add(2*time.Hour),
		now.Add(time.Hour),
	)
	require.NoError(t, err)
	require.Zero(t, expiredRenewal, "an owner cannot resurrect an expired lease before stale recovery runs")
	require.NoError(t, store.MarkWakeDeliverySubmittingOwned(ctx, []string{"wake-submitting"}, "owner-a", false, now.Add(-time.Minute)))

	released, err := store.ReleaseStaleWakePending(ctx, now.Add(time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 1, released, "ordinary stale recovery must not release delivery-fenced rows")
	acceptedReleased, err := store.ReleaseStaleAcceptedWakePending(ctx, now.Add(time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 1, acceptedReleased, "accepted stale recovery is a separate control-plane operation")

	reclaimedAt := now.Add(2 * time.Hour)
	won, err := store.ClaimWakePending(ctx, "wake-reclaim", "owner-b", reclaimedAt)
	require.NoError(t, err)
	require.True(t, won)
	won, err = store.ClaimWakePending(ctx, "wake-accepted", "owner-b", reclaimedAt)
	require.NoError(t, err)
	require.True(t, won)

	renewed, err := store.RenewWakePending(ctx, []string{"wake-reclaim"}, "owner-a", reclaimedAt.Add(time.Minute), reclaimedAt)
	require.NoError(t, err)
	require.Zero(t, renewed, "a reclaimed owner cannot renew its successor's lease")
	ownerReleased, err := store.ReleaseWakePendingOwned(ctx, "wake-reclaim", "owner-a", reclaimedAt.Add(-time.Minute))
	require.NoError(t, err)
	require.False(t, ownerReleased, "a reclaimed owner cannot release its successor's claim")
	resolved, err := store.ResolveWakePendingOwned(ctx, "wake-reclaim", "owner-a", reclaimedAt.Add(-time.Minute))
	require.NoError(t, err)
	require.False(t, resolved, "a reclaimed owner cannot delete its successor's wake")
	require.ErrorIs(t, store.MarkWakeDeliverySubmittingOwned(ctx, []string{"wake-reclaim"}, "owner-a", false, reclaimedAt.Add(-time.Minute)), ErrWakeClaimFenceLost)
	require.ErrorIs(t, store.MarkWakeDeliveryAcceptedOwned(ctx, []string{"wake-reclaim"}, "owner-a", false, reclaimedAt.Add(-time.Minute)), ErrWakeClaimFenceLost)
	require.ErrorIs(t, store.MarkWakeDeliveryRejectedOwned(ctx, []string{"wake-reclaim"}, "owner-a", reclaimedAt.Add(-time.Minute)), ErrWakeClaimFenceLost)
	resolved, err = store.ResolveWakePendingOwned(ctx, "wake-accepted", "owner-a", reclaimedAt.Add(-time.Minute))
	require.NoError(t, err)
	require.False(t, resolved, "stale marker-repair owner cannot delete a successor's accepted wake")

	pending, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-wake-fence"})
	require.NoError(t, err)
	byID := make(map[string]WakePending, len(pending))
	for _, wake := range pending {
		byID[wake.WakeID] = wake
	}
	require.Equal(t, "owner-b", byID["wake-reclaim"].ClaimedBy)
	require.NotNil(t, byID["wake-reclaim"].ClaimedAt)
	require.Empty(t, byID["wake-reclaim"].DeliveryState)
	require.Equal(t, "owner-b", byID["wake-accepted"].ClaimedBy)
	require.NotNil(t, byID["wake-accepted"].ClaimedAt)
	require.Equal(t, WakeDeliveryStateAccepted, byID["wake-accepted"].DeliveryState)
	require.Equal(t, "owner-a", byID["wake-submitting"].ClaimedBy)
	require.NotNil(t, byID["wake-submitting"].ClaimedAt)
	require.Equal(t, WakeDeliveryStateSubmitting, byID["wake-submitting"].DeliveryState)

	// The current owner may complete the fenced handoff, including resolving an
	// accepted row whose lease timestamp was cleared by the acceptance CAS.
	require.NoError(t, store.MarkWakeDeliverySubmittingOwned(ctx, []string{"wake-reclaim"}, "owner-b", false, reclaimedAt.Add(-time.Minute)))
	require.NoError(t, store.MarkWakeDeliveryAcceptedOwned(ctx, []string{"wake-reclaim"}, "owner-b", false, reclaimedAt.Add(-time.Minute)))
	resolved, err = store.ResolveWakePendingOwned(ctx, "wake-reclaim", "owner-b", reclaimedAt.Add(-time.Minute))
	require.NoError(t, err)
	require.True(t, resolved)

	require.NoError(t, store.MarkWakeDeliveryAcceptedOwned(ctx, []string{"wake-submitting"}, "owner-a", false, now.Add(-time.Minute)))
	resolved, err = store.ResolveWakePendingOwned(ctx, "wake-submitting", "owner-a", now.Add(-time.Minute))
	require.NoError(t, err)
	require.True(t, resolved)
}

func TestSQLiteStore_StaleSubmittingWakeRequiresAdmissionEvidence(t *testing.T) {
	store := newTestStore(t, "supervision-wake-stale-submitting")
	ctx := context.Background()
	createdAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	before := time.Now().UTC().Add(-5 * time.Minute)
	for _, id := range []string{"wake-stale-unsubmitted", "wake-stale-submitted", "wake-stale-unknown"} {
		require.NoError(t, store.InsertWakePending(ctx, WakePending{
			WakeID:                id,
			RootScopeID:           "root-stale-submitting",
			TargetParentSessionID: "parent-stale-submitting",
			ParentTurnID:          "turn-stale-submitting",
			ParentEpisodeID:       "episode-stale-submitting",
			SettlementID:          "settlement-" + id,
			WakeReason:            "child.failed",
			DedupKey:              "root-stale-submitting|" + id,
			CreatedAt:             createdAt,
		}))
		claimed, err := store.ClaimWakePending(ctx, id, "owner-stale", createdAt)
		require.NoError(t, err)
		require.True(t, claimed)
		require.NoError(t, store.MarkWakeDeliverySubmittingOwned(
			ctx,
			[]string{id},
			"owner-stale",
			false,
			createdAt.Add(-time.Minute),
		))
	}

	released, err := store.ReleaseStaleSubmittingWakePending(ctx, before)
	require.NoError(t, err)
	require.EqualValues(t, 3, released)

	reopened, err := store.ReopenStaleSubmittingWakePending(ctx, []string{"wake-stale-unsubmitted"}, before)
	require.NoError(t, err)
	require.EqualValues(t, 1, reopened, "only evidence-proven unsubmitted work may become retryable")
	accepted, err := store.AcceptStaleSubmittingWakePending(ctx, []string{"wake-stale-submitted"}, before)
	require.NoError(t, err)
	require.EqualValues(t, 1, accepted, "accepted work must remain as marker-repair work")

	pending, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-stale-submitting"})
	require.NoError(t, err)
	require.Len(t, pending, 3, "unknown submission evidence must never silently delete the only durable wake edge")
	byID := make(map[string]WakePending, len(pending))
	for _, wake := range pending {
		byID[wake.WakeID] = wake
	}
	require.Empty(t, byID["wake-stale-unsubmitted"].DeliveryState)
	require.Equal(t, WakeDeliveryStateAccepted, byID["wake-stale-submitted"].DeliveryState)
	require.True(t, byID["wake-stale-submitted"].MarkerRepairRequired)
	require.Equal(t, WakeDeliveryStateSubmitting, byID["wake-stale-unknown"].DeliveryState)
}

func TestSQLiteStore_CommitWakeConsumptionOwnedRollsBackLedgerOnFenceLoss(t *testing.T) {
	store := newTestStore(t, "supervision-wake-consumption-rollback")
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	wakes := []WakePending{
		{
			WakeID:      "wake-atomic-a",
			RootScopeID: "root-wake-atomic",
			NotifyKey:   "notify-atomic-a",
			DedupKey:    "root-wake-atomic|wake-atomic-a",
		},
		{
			WakeID:      "wake-atomic-b",
			RootScopeID: "root-wake-atomic",
			NotifyKey:   "notify-atomic-b",
			DedupKey:    "root-wake-atomic|wake-atomic-b",
		},
	}
	for _, wake := range wakes {
		require.NoError(t, store.InsertWakePending(ctx, wake))
	}
	claimed, err := store.ClaimWakePending(ctx, wakes[0].WakeID, "owner-a", now)
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = store.ClaimWakePending(ctx, wakes[1].WakeID, "owner-b", now)
	require.NoError(t, err)
	require.True(t, claimed)

	err = store.CommitWakeConsumptionOwned(
		ctx,
		wakes,
		"owner-a",
		now.Add(-time.Minute),
		now,
		"model_turn",
		"",
	)
	require.ErrorIs(t, err, ErrWakeClaimFenceLost)

	pending, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-wake-atomic"})
	require.NoError(t, err)
	require.Len(t, pending, 2, "a failed batch must not resolve an earlier wake")
	for _, wake := range wakes {
		delivered, readErr := store.IsWakeDelivered(ctx, wake.NotifyKey)
		require.NoError(t, readErr)
		require.False(t, delivered, "a failed batch must roll back every ledger insert")
	}
}

func TestSQLiteStore_WakePending_AcceptanceFenceIsDurableAndMonotonic(t *testing.T) {
	store := newTestStore(t, "supervision-wake-acceptance-fence")
	ctx := context.Background()
	require.NoError(t, store.InsertWakePending(ctx, WakePending{
		WakeID:      "wake-fence-1",
		RootScopeID: "root-fence",
		WakeReason:  "timeout",
		DedupKey:    "root-fence|wake-fence-1",
	}))
	claimed, err := store.ClaimWakePending(ctx, "wake-fence-1", WakeClaimOwner, time.Now().UTC())
	require.NoError(t, err)
	require.True(t, claimed)

	require.NoError(t, store.MarkWakeDeliverySubmitting(ctx, []string{"wake-fence-1"}, false))
	items, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-fence"})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, WakeDeliveryStateSubmitting, items[0].DeliveryState)

	require.NoError(t, store.MarkWakeDeliveryAccepted(ctx, []string{"wake-fence-1"}, true))
	items, err = store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-fence", UnclaimedOnly: true})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, WakeDeliveryStateAccepted, items[0].DeliveryState)
	require.True(t, items[0].MarkerRepairRequired)
	require.Nil(t, items[0].ClaimedAt)

	// A replay of the fence is idempotent and must not clear an already required
	// marker repair obligation.
	require.NoError(t, store.MarkWakeDeliveryAccepted(ctx, []string{"wake-fence-1"}, false))
	items, err = store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-fence"})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, WakeDeliveryStateAccepted, items[0].DeliveryState)
	require.True(t, items[0].MarkerRepairRequired)
}

func TestSQLiteStore_WakePending_RejectedAndStaleSubmittingTransitions(t *testing.T) {
	store := newTestStore(t, "supervision-wake-rejected-stale")
	ctx := context.Background()
	now := time.Now().UTC()
	for _, wakeID := range []string{"wake-rejected", "wake-stale", "wake-fresh"} {
		require.NoError(t, store.InsertWakePending(ctx, WakePending{
			WakeID:      wakeID,
			RootScopeID: "root-fence",
			WakeReason:  "timeout",
			DedupKey:    "root-fence|" + wakeID,
		}))
	}

	for _, item := range []struct {
		id string
		at time.Time
	}{
		{id: "wake-rejected", at: now},
		{id: "wake-stale", at: now.Add(-2 * time.Hour)},
		{id: "wake-fresh", at: now},
	} {
		claimed, err := store.ClaimWakePending(ctx, item.id, WakeClaimOwner, item.at)
		require.NoError(t, err)
		require.True(t, claimed)
		require.NoError(t, store.MarkWakeDeliverySubmitting(ctx, []string{item.id}, true))
	}

	released, err := store.ReleaseStaleSubmittingWakePending(ctx, now.Add(-time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 1, released)

	items, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-fence"})
	require.NoError(t, err)
	require.Len(t, items, 3)
	byID := make(map[string]WakePending, len(items))
	for _, item := range items {
		byID[item.WakeID] = item
	}
	require.Equal(t, WakeDeliveryStateSubmitting, byID["wake-stale"].DeliveryState)
	require.Nil(t, byID["wake-stale"].ClaimedAt, "stale ambiguous claim is released for recovery")
	require.True(t, byID["wake-stale"].MarkerRepairRequired, "recovery metadata is preserved")
	require.Equal(t, WakeDeliveryStateSubmitting, byID["wake-fresh"].DeliveryState)
	require.NotNil(t, byID["wake-fresh"].ClaimedAt, "fresh claim remains owned")

	require.NoError(t, store.MarkWakeDeliveryAccepted(ctx, []string{"wake-stale"}, false))
	require.NoError(t, store.MarkWakeDeliveryRejected(ctx, []string{"wake-rejected", "wake-stale"}))
	items, err = store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-fence"})
	require.NoError(t, err)
	byID = make(map[string]WakePending, len(items))
	for _, item := range items {
		byID[item.WakeID] = item
	}
	require.Empty(t, byID["wake-rejected"].DeliveryState)
	require.False(t, byID["wake-rejected"].MarkerRepairRequired)
	require.Nil(t, byID["wake-rejected"].ClaimedAt)
	require.Equal(t, WakeDeliveryStateAccepted, byID["wake-stale"].DeliveryState, "explicit rejection cannot roll back an accepted fence")
	require.True(t, byID["wake-stale"].MarkerRepairRequired)
}

// TestSQLiteStore_TeamEdge_AncestorsAndCycle verifies the durable Team->Team
// parent edges (doc 6.1/6.7): root-first ancestor chains and cycle rejection.
func TestSQLiteStore_TeamEdge_AncestorsAndCycle(t *testing.T) {
	store := newTestStore(t, "supervision-team-edge")
	ctx := context.Background()
	now := time.Now().UTC()

	mkEdge := func(edgeID, parent, child string) TeamEdge {
		return TeamEdge{
			EdgeID:       edgeID,
			RootScopeID:  "root-team-1",
			RootTeamID:   "team-root",
			ParentTeamID: parent,
			ChildTeamID:  child,
			Relation:     "spawned",
			CreatedBy:    "lead-1",
			CreatedAt:    now,
			Status:       TeamEdgeStatusActive,
		}
	}

	_, err := store.UpsertTeamEdge(ctx, mkEdge("edge-ab", "team-root", "team-a"))
	require.NoError(t, err)
	_, err = store.UpsertTeamEdge(ctx, mkEdge("edge-bc", "team-a", "team-b"))
	require.NoError(t, err)

	children, err := store.ListChildTeams(ctx, "team-a")
	require.NoError(t, err)
	require.Len(t, children, 1)
	require.Equal(t, "team-b", children[0].ChildTeamID)

	ancestors, err := store.ListTeamAncestors(ctx, "team-b")
	require.NoError(t, err)
	require.Len(t, ancestors, 2, "root first: team-root -> team-a -> team-b")
	require.Equal(t, "team-root", ancestors[0].ParentTeamID)
	require.Equal(t, "team-b", ancestors[1].ChildTeamID)

	// Close the middle edge: team-b's chain shortens.
	require.NoError(t, store.CloseTeamEdge(ctx, "edge-ab", now))
	ancestors, err = store.ListTeamAncestors(ctx, "team-b")
	require.NoError(t, err)
	require.Len(t, ancestors, 1)
	require.Equal(t, "team-a", ancestors[0].ParentTeamID)

	// A cycle must be rejected instead of looping forever. Restore the root
	// edge first so the cycle team-root -> team-a -> team-b -> team-root is
	// complete.
	_, err = store.UpsertTeamEdge(ctx, mkEdge("edge-ab2", "team-root", "team-a"))
	require.NoError(t, err)
	_, err = store.UpsertTeamEdge(ctx, mkEdge("edge-ca", "team-b", "team-root"))
	require.NoError(t, err)
	_, err = store.ListTeamAncestors(ctx, "team-root")
	require.Error(t, err, "cycle in team edges must be rejected")
}

// TestStoreGetNotification_MissingRowIsNilNil pins the not-found contract that
// LocalControlService relies on: a missing notification is reported as
// (nil, nil), never as a driver error. Leaking sql.ErrNoRows here is what turned
// a stale/fabricated notification_id into the opaque
// "load notification <id>: no rows in result set" broker failure.
func TestStoreGetNotification_MissingRowIsNilNil(t *testing.T) {
	store := newTestStore(t, "supervision-get-notification-missing")
	ctx := context.Background()

	record, err := store.GetNotification(ctx, "agent_run:run_missing")
	require.NoError(t, err, "a missing row is a caller-level not-found, not a store error")
	require.Nil(t, record)

	seeded := seedLocalNotification(t, store, "child-present")
	found, err := store.GetNotification(ctx, seeded.NotificationID)
	require.NoError(t, err)
	require.NotNil(t, found)
	require.Equal(t, seeded.NotificationID, found.NotificationID)
}
