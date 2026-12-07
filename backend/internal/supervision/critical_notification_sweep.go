package supervision

import (
	"context"
	"time"
)

// CriticalNotificationStore is the durable source for the direct-delivery scan.
type CriticalNotificationStore interface {
	ListUndeliveredCriticalNotifications(ctx context.Context, limit int) ([]Notification, error)
	MarkNotificationNotified(ctx context.Context, notificationID string, eventSeq int64, at time.Time) (bool, error)
}

// CriticalNotificationDelivery delivers one critical notification's resume.
type CriticalNotificationDelivery func(ctx context.Context, notification Notification) (bool, error)

// SweepCriticalNotifications retries direct delivery for critical notices that
// were never delivered (crash, busy parent, transient host error). Delivery is
// idempotent: the current event_seq is marked after one successful attempt.
func SweepCriticalNotifications(
	ctx context.Context,
	store Store,
	runnable func(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) bool,
	deliver CriticalNotificationDelivery,
	limit int,
) (int, error) {
	source, ok := store.(CriticalNotificationStore)
	if !ok || deliver == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	notifications, err := source.ListUndeliveredCriticalNotifications(ctx, limit)
	if err != nil {
		return 0, err
	}
	delivered := 0
	for _, notification := range notifications {
		if runnable != nil && !runnable(ctx, notification.RootScopeID, notification.TargetParentSessionID, notification.TargetParentTeamID) {
			continue
		}
		okDelivered, deliverErr := deliver(ctx, notification)
		if deliverErr != nil {
			return delivered, deliverErr
		}
		if !okDelivered {
			continue
		}
		if _, err := source.MarkNotificationNotified(ctx, notification.NotificationID, notification.EventSeq, time.Now().UTC()); err != nil {
			return delivered, err
		}
		delivered++
	}
	return delivered, nil
}
