package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ageNotification moves the retention clock backwards without changing the
// row's ordering fields. UpsertNotification always stamps created_at/updated_at
// with the current clock, so the test seeds the row first and then ages it.
func ageNotification(t *testing.T, store *SQLiteSupervisionStore, notificationID string, at time.Time) {
	t.Helper()
	_, err := store.db.ExecContext(context.Background(), `
		UPDATE supervision_lifecycle_notifications
		SET created_at = ?, updated_at = ?
		WHERE notification_id = ?
	`, formatSupervisionTime(at), formatSupervisionTime(at), notificationID)
	require.NoError(t, err)
}

func TestPruneNotificationsKeepsLatestCompletionAndUnresolvedCriticalRows(t *testing.T) {
	store := newTestStore(t, "notification-retention")
	ctx := context.Background()
	root := "root-retention"
	parent := "parent-retention"
	old := time.Now().UTC().Add(-DefaultNotificationRetention - time.Hour)

	// child-a: running marker followed by a newer closed success row. The
	// running marker is superseded and eligible; the success row is the latest
	// completion-family row and must survive even though it is old.
	running, err := ProjectAgentSessionRunning(ctx, store, root, parent, "child-a", AgentCompletionIdentity{
		ParentTurnID: "turn-a", ParentEpisodeID: "ep-a", TerminalEventID: "run-a-start",
	})
	require.NoError(t, err)
	ageNotification(t, store, running.NotificationID, old)
	_, err = ProjectAgentCompletionWithIdentity(ctx, store, root, parent, "child-a", "completed", "session_end", AgentCompletionIdentity{
		ParentTurnID: "turn-a", ParentEpisodeID: "ep-a", TerminalEventID: "run-a-done",
	})
	require.NoError(t, err)

	// child-b: unresolved failure row must never be pruned.
	_, err = ProjectAgentCompletionWithIdentity(ctx, store, root, parent, "child-b", "failed", "session_end", AgentCompletionIdentity{
		ParentTurnID: "turn-b", ParentEpisodeID: "ep-b", TerminalEventID: "run-b-failed",
	})
	require.NoError(t, err)

	// Background-job backlog: the old warning is the common unbounded row; it
	// must drain. A critical unresolved row is audit evidence and must stay.
	oldWarning, err := store.UpsertNotification(ctx, Notification{
		RootScopeID:           root,
		TargetParentSessionID: parent,
		SubjectKind:           SubjectJob,
		SubjectID:             "job-old-warning",
		EventType:             "background_job_completed",
		Severity:              SeverityWarning,
		SupervisionState:      SupervisionTerminated,
	})
	require.NoError(t, err)
	ageNotification(t, store, oldWarning.NotificationID, old)

	oldCritical, err := store.UpsertNotification(ctx, Notification{
		RootScopeID:           root,
		TargetParentSessionID: parent,
		SubjectKind:           SubjectJob,
		SubjectID:             "job-old-critical",
		EventType:             "background_job_failed",
		Severity:              SeverityCritical,
		SupervisionState:      SupervisionTerminated,
	})
	require.NoError(t, err)
	ageNotification(t, store, oldCritical.NotificationID, old)

	// A resolved critical row is no longer actionable and may be pruned after
	// the retention window; an unresolved one above may not.
	oldResolvedCritical, err := store.UpsertNotification(ctx, Notification{
		RootScopeID:           root,
		TargetParentSessionID: parent,
		SubjectKind:           SubjectAgentRun,
		SubjectID:             "run-old-resolved",
		EventType:             "run_failed",
		Severity:              SeverityCritical,
		SupervisionState:      SupervisionTerminated,
		ResolutionState:       ResolutionClosed,
	})
	require.NoError(t, err)
	ageNotification(t, store, oldResolvedCritical.NotificationID, old)

	// A recent warning is inside the window and must stay.
	freshWarning, err := store.UpsertNotification(ctx, Notification{
		RootScopeID:           root,
		TargetParentSessionID: parent,
		SubjectKind:           SubjectJob,
		SubjectID:             "job-fresh-warning",
		EventType:             "background_job_completed",
		Severity:              SeverityWarning,
		SupervisionState:      SupervisionTerminated,
	})
	require.NoError(t, err)

	pruner, ok := interface{}(store).(NotificationPruner)
	require.True(t, ok)
	removed, err := pruner.PruneNotifications(ctx, NotificationPrunePolicy{
		Before: time.Now().UTC().Add(-time.Hour),
		Limit:  100,
	})
	require.NoError(t, err)
	require.EqualValues(t, 3, removed, "running marker + old warning + old resolved critical")

	// The latest completion-family row per child remains the resolver's
	// authority, even when older than the retention window.
	rows, err := store.ListNotifications(ctx, NotificationFilter{
		SubjectKind:     SubjectAgentSession,
		SubjectID:       "child-a",
		IncludeResolved: true,
		NewestFirst:     true,
		Limit:           1,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "agent_completed", rows[0].EventType)

	rows, err = store.ListNotifications(ctx, NotificationFilter{
		SubjectKind:     SubjectAgentSession,
		SubjectID:       "child-b",
		IncludeResolved: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1, "unresolved failure evidence must survive retention")
	require.Equal(t, ResolutionUnresolved, rows[0].ResolutionState)

	gone, err := store.GetNotification(ctx, oldWarning.NotificationID)
	require.NoError(t, err)
	require.Nil(t, gone, "old warning backlog must drain")

	kept, err := store.GetNotification(ctx, oldCritical.NotificationID)
	require.NoError(t, err)
	require.NotNil(t, kept, "unresolved critical evidence must not be physically deleted")

	kept, err = store.GetNotification(ctx, freshWarning.NotificationID)
	require.NoError(t, err)
	require.NotNil(t, kept, "rows inside the retention window must stay")

	gone, err = store.GetNotification(ctx, oldResolvedCritical.NotificationID)
	require.NoError(t, err)
	require.Nil(t, gone, "resolved critical rows become eligible after retention")
}

func TestPruneNotificationsHonorsBatchLimit(t *testing.T) {
	store := newTestStore(t, "notification-retention-limit")
	ctx := context.Background()
	old := time.Now().UTC().Add(-DefaultNotificationRetention - time.Hour)
	root := "root-retention-limit"

	for i := 0; i < 5; i++ {
		n, err := store.UpsertNotification(ctx, Notification{
			RootScopeID:      root,
			SubjectKind:      SubjectJob,
			SubjectID:        "job-limit-" + string(rune('a'+i)),
			EventType:        "background_job_completed",
			Severity:         SeverityWarning,
			SupervisionState: SupervisionTerminated,
		})
		require.NoError(t, err)
		ageNotification(t, store, n.NotificationID, old)
	}

	pruner, ok := interface{}(store).(NotificationPruner)
	require.True(t, ok)
	removed, err := pruner.PruneNotifications(ctx, NotificationPrunePolicy{
		Before: time.Now().UTC().Add(-time.Hour),
		Limit:  2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, removed, "one pass must be bounded")

	removed, err = pruner.PruneNotifications(ctx, NotificationPrunePolicy{
		Before: time.Now().UTC().Add(-time.Hour),
		Limit:  10,
	})
	require.NoError(t, err)
	require.EqualValues(t, 3, removed, "the next pass drains the remainder")

	removed, err = pruner.PruneNotifications(ctx, NotificationPrunePolicy{
		Before: time.Now().UTC().Add(-time.Hour),
		Limit:  10,
	})
	require.NoError(t, err)
	require.Zero(t, removed)
}
