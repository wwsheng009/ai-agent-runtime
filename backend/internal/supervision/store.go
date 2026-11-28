package supervision

import (
	"context"
	"time"
)

// StoreConfig controls persistence settings for the supervision store.
type StoreConfig struct {
	Path string
	DSN  string
}

// Store is the durable persistence contract for the supervision control
// plane: lifecycle notifications, durable actions, wake pending rows and
// Team parent edges. All stores must be safe for concurrent access.
type Store interface {
	Close() error

	// --- Notifications (doc 6.3) ---

	// UpsertNotification inserts or refreshes a notification keyed by its
	// idempotency key (root_scope+subject+subject_version+event_type).
	// A refresh keeps the original notification_id and timestamps but updates
	// state/reason/severity and bumps version.
	UpsertNotification(ctx context.Context, n Notification) (Notification, error)
	// GetNotification returns (nil, nil) when the row does not exist. A missing
	// row is a caller-level not-found, never a store failure: callers decide
	// between ErrActionNotFound (stale id) and a real load error, so the store
	// must not leak sql.ErrNoRows / driver-level "no rows" text upward.
	GetNotification(ctx context.Context, notificationID string) (*Notification, error)
	ListNotifications(ctx context.Context, filter NotificationFilter) ([]Notification, error)
	// LastNotificationSeq returns the highest event_seq observed for a root scope.
	LastNotificationSeq(ctx context.Context, rootScopeID string) (int64, error)

	MarkNotificationDelivered(ctx context.Context, notificationID string, at time.Time) error
	MarkNotificationSeen(ctx context.Context, notificationID string, at time.Time) error
	// AcknowledgeNotification CAS-guards the decision transition.
	AcknowledgeNotification(ctx context.Context, notificationID string, at time.Time, expectedVersion int64) (bool, error)
	// DeferNotification CAS-guards the defer transition.
	DeferNotification(ctx context.Context, notificationID string, until time.Time, reason string, expectedVersion int64) (bool, error)
	// ResolveNotification transitions the resolution state (CAS).
	ResolveNotification(ctx context.Context, notificationID string, resolution ResolutionState, at time.Time, expectedVersion int64) (bool, error)

	// --- Actions (doc 6.6) ---

	CreateAction(ctx context.Context, a ActionRecord) (ActionRecord, error)
	GetAction(ctx context.Context, actionID string) (*ActionRecord, error)
	ListActions(ctx context.Context, filter ActionFilter) ([]ActionRecord, error)
	// UpdateActionStatus CAS-guards action state transitions.
	UpdateActionStatus(ctx context.Context, a ActionRecord, expectedVersion int64) (bool, error)

	// --- Wake pending (doc 6.5 rule 3) ---

	InsertWakePending(ctx context.Context, w WakePending) error
	ListWakePending(ctx context.Context, filter WakeFilter) ([]WakePending, error)
	ClaimWakePending(ctx context.Context, wakeID, claimedBy string, at time.Time) (bool, error)
	// RenewWakePending advances the lease timestamp only for the current
	// owner. It may keep an ordinary delivery or an accepted control-plane
	// marker-repair claim alive; submitting/accepted rows are never eligible for
	// ordinary prompt replay.
	RenewWakePending(ctx context.Context, wakeIDs []string, claimedBy string, at, validAfter time.Time) (int64, error)
	// ReleaseStaleWakePending returns expired ordinary claims and accepted
	// returns ordinary claims to the pending queue. Delivery-fenced rows are
	// deliberately excluded and require control-plane recovery rather than
	// prompt replay.
	ReleaseStaleWakePending(ctx context.Context, claimedBefore time.Time) (int64, error)
	// ReleaseStaleAcceptedWakePending exposes expired accepted claims to the
	// marker-repair path without clearing their no-replay fence. It must never
	// make an accepted row eligible for model prompt delivery.
	ReleaseStaleAcceptedWakePending(ctx context.Context, claimedBefore time.Time) (int64, error)
	// ReleaseWakePending returns a claimed-but-not-delivered wake to the
	// pending queue (plan C2-5 / A6): a resume deferred by the capacity gate
	// must stay durable and keep its FIFO position instead of being dropped.
	// Only the claim owner may release; a concurrent drainer's claim is left
	// untouched. Ordinary wakes return to pending; accepted wakes may be
	// released for marker-repair retry while their no-replay fence remains.
	// Submitting rows are never released by this method. Reports whether a row
	// was actually made available to the pending/control-plane queue.
	ReleaseWakePending(ctx context.Context, wakeID, claimedBy string) (bool, error)
	// ReleaseWakePendingOwned is the fenced form used by live workers. The
	// claim must still be newer than validAfter; an expired owner cannot
	// unclaim a successor's wake.
	ReleaseWakePendingOwned(ctx context.Context, wakeID, claimedBy string, validAfter time.Time) (bool, error)
	ResolveWakePending(ctx context.Context, wakeID string) error
	// ResolveWakePendingOwned deletes only a claim held by claimedBy. A late
	// worker that lost or expired its lease cannot delete a wake.
	ResolveWakePendingOwned(ctx context.Context, wakeID, claimedBy string, validAfter time.Time) (bool, error)
	// MarkWakeDeliverySubmitting creates a durable no-replay fence before the
	// host acceptance boundary. A crash while submitting is ambiguous and may
	// only be handled by control-plane recovery.
	MarkWakeDeliverySubmitting(ctx context.Context, wakeIDs []string, retryMarker bool) error
	MarkWakeDeliverySubmittingOwned(ctx context.Context, wakeIDs []string, claimedBy string, retryMarker bool, validAfter time.Time) error
	// MarkWakeDeliveryRejected removes only a submitting fence after the host
	// has explicitly reported that no prompt was accepted.
	MarkWakeDeliveryRejected(ctx context.Context, wakeIDs []string) error
	MarkWakeDeliveryRejectedOwned(ctx context.Context, wakeIDs []string, claimedBy string, validAfter time.Time) error
	// MarkWakeDeliveryAccepted records the receipt boundary and releases the
	// wake rows for idempotent marker/ledger recovery.
	MarkWakeDeliveryAccepted(ctx context.Context, wakeIDs []string, retryMarker bool) error
	MarkWakeDeliveryAcceptedOwned(ctx context.Context, wakeIDs []string, claimedBy string, retryMarker bool, validAfter time.Time) error
	// ReleaseStaleSubmittingWakePending makes ambiguous submission rows
	// available for control-plane recovery without clearing their no-replay
	// fence.
	ReleaseStaleSubmittingWakePending(ctx context.Context, claimedBefore time.Time) (int64, error)
	// IsWakeDelivered reports whether a notify_key was already delivered
	// (C2-4 #15 / B4). An empty key reports false: legacy wakes without an
	// idempotency key keep the coalescing-only behavior.
	IsWakeDelivered(ctx context.Context, notifyKey string) (bool, error)
	// MarkWakeDelivered records a successful delivery. Recording the same key
	// twice must not error (the first delivery wins).
	MarkWakeDelivered(ctx context.Context, d WakeDelivered) error
	// CommitWakeConsumptionOwned atomically records delivery-ledger entries and
	// deletes the corresponding wake rows while the caller's lease is valid.
	// This prevents a stale owner from suppressing a successor via the ledger.
	CommitWakeConsumptionOwned(ctx context.Context, wakes []WakePending, claimedBy string, validAfter time.Time, consumedAt time.Time, consumption, reason string) error
	// PruneWakeDelivered deletes delivery-ledger rows older than the cutoff
	// and reports how many were removed (retention, plan C4-2). A no-op is
	// acceptable for stores without retention pressure.
	PruneWakeDelivered(ctx context.Context, before time.Time) (int64, error)

	// --- Resume claims (exactly-once automatic resume) ---

	// ClaimResume inserts the claim when absent and reports whether this caller
	// won it. A replay of an already-submitted claim returns claimed=false.
	ClaimResume(ctx context.Context, claim ResumeClaim) (ResumeClaim, bool, error)
	// GetResumeClaim returns (nil, nil) when the claim does not exist.
	GetResumeClaim(ctx context.Context, claimKey string) (*ResumeClaim, error)
	// MarkResumeSubmitted CAS-transitions claimed -> submitted.
	MarkResumeSubmitted(ctx context.Context, claimKey, modelTurnID string, at time.Time, expectedVersion int64) (bool, error)
	// RenewResumeClaim refreshes the lease timestamp of a live `claimed` row and
	// advances its fencing version. The returned claim carries the only token
	// that may perform the next state transition; an old holder can no longer
	// submit or release after a successful renewal. A row already
	// submitted/released reports false.
	RenewResumeClaim(ctx context.Context, claimKey string, at time.Time, expectedVersion int64) (ResumeClaim, bool, error)
	// ReleaseResumeClaim CAS-transitions claimed -> released. A released claim
	// may be reclaimed by a later settlement attempt.
	ReleaseResumeClaim(ctx context.Context, claimKey string, expectedVersion int64) (bool, error)
	// RecoverStaleResumeClaims is the legacy bulk fallback for hosts without a
	// parent-state evidence resolver. It converges claims left in `claimed`
	// past the cutoff to `submitted` with an unknown/recovered model-turn id:
	// never start a second model turn for the same claim.
	RecoverStaleResumeClaims(ctx context.Context, claimedBefore time.Time) (int64, error)
	// PruneResumeClaims removes terminal claims older than the cutoff. A claim
	// still in `claimed` is never pruned: it may be the only evidence preventing
	// a duplicate model turn.
	PruneResumeClaims(ctx context.Context, before time.Time) (int64, error)

	// --- Wake budget claims (doc 6.5 rule 4, plan P1-6) ---

	// RecordWakeClaim appends one delivered auto-wake for budget accounting.
	// ClaimID is the idempotency key: recording the same claim twice must
	// not double count.
	RecordWakeClaim(ctx context.Context, claim WakeClaim) error
	// CountWakeClaims returns how many claims a root scope recorded for one
	// budget class since the given instant (inclusive).
	CountWakeClaims(ctx context.Context, rootScopeID string, class WakeBudgetClass, since time.Time) (int, error)
	// PruneWakeClaims deletes claims older than the cutoff and reports how
	// many rows were removed. Schedulers call it opportunistically after a
	// durable claim write; a no-op implementation is acceptable for stores
	// without retention pressure.
	PruneWakeClaims(ctx context.Context, before time.Time) (int64, error)

	// --- Team parent edges (doc 6.1/6.7) ---

	UpsertTeamEdge(ctx context.Context, edge TeamEdge) (TeamEdge, error)
	GetTeamEdge(ctx context.Context, edgeID string) (*TeamEdge, error)
	// ListChildTeams returns active child team edges for a parent team.
	ListChildTeams(ctx context.Context, parentTeamID string) ([]TeamEdge, error)
	// ListTeamAncestors returns the chain from the root team down to the child
	// team (root first), rejecting cycles.
	ListTeamAncestors(ctx context.Context, childTeamID string) ([]TeamEdge, error)
	// CloseTeamEdge marks a child edge terminal.
	CloseTeamEdge(ctx context.Context, edgeID string, at time.Time) error
}

// NotificationPruner is the optional lifecycle-notification retention
// capability. It must only remove age-expired, resolved rows that are already
// superseded by a newer completion-family row for the same child session, so
// the latest terminal/running evidence remains available to obligation
// resolvers.
type NotificationPruner interface {
	PruneNotifications(ctx context.Context, before time.Time) (int64, error)
}
