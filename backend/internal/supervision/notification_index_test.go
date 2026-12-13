package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNotificationSubjectAndRetentionIndexesExist(t *testing.T) {
	store := newTestStore(t, "notification-indexes")
	rows, err := store.db.QueryContext(context.Background(), `
		SELECT name FROM sqlite_master
		WHERE type = 'index' AND tbl_name = 'supervision_lifecycle_notifications'
	`)
	require.NoError(t, err)
	defer rows.Close()
	names := map[string]bool{}
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names[name] = true
	}
	require.NoError(t, rows.Err())
	require.True(t, names["idx_supervision_notifications_subject"],
		"subject lookup index is required for the obligation resolver")
	require.True(t, names["idx_supervision_notifications_retention"],
		"retention index is required for the bounded notification GC")
}

func TestListNotificationsNewestFirstHonorsEventTypeFilter(t *testing.T) {
	store := newTestStore(t, "notification-latest-filter")
	ctx := context.Background()
	root := "root-latest"
	parent := "parent-latest"
	child := "child-latest"

	_, err := store.UpsertNotification(ctx, Notification{
		RootScopeID: root, TargetParentSessionID: parent,
		SubjectKind: SubjectAgentSession, SubjectID: child,
		EventType: "agent_running", Severity: SeverityInfo,
		SupervisionState: SupervisionRunning,
	})
	require.NoError(t, err)
	_, err = store.UpsertNotification(ctx, Notification{
		RootScopeID: root, TargetParentSessionID: parent,
		SubjectKind: SubjectAgentSession, SubjectID: child,
		EventType: "progress_stalled", Severity: SeverityWarning,
		SupervisionState: SupervisionStalled,
	})
	require.NoError(t, err)
	_, err = store.UpsertNotification(ctx, Notification{
		RootScopeID: root, TargetParentSessionID: parent,
		SubjectKind: SubjectAgentSession, SubjectID: child,
		EventType: "agent_completed", Severity: SeverityInfo,
		SupervisionState: SupervisionTerminated,
	})
	require.NoError(t, err)

	latest, err := store.ListNotifications(ctx, NotificationFilter{
		SubjectKind:     SubjectAgentSession,
		SubjectID:       child,
		IncludeResolved: true,
		EventTypes:      agentSessionCompletionLifecycleEventTypesForTest,
		NewestFirst:     true,
		Limit:           1,
	})
	require.NoError(t, err)
	require.Len(t, latest, 1)
	require.Equal(t, "agent_completed", latest[0].EventType,
		"the latest completion-family event must win over a newer non-completion row")

	oldest, err := store.ListNotifications(ctx, NotificationFilter{
		SubjectKind:     SubjectAgentSession,
		SubjectID:       child,
		IncludeResolved: true,
		EventTypes:      agentSessionCompletionLifecycleEventTypesForTest,
		Limit:           1,
	})
	require.NoError(t, err)
	require.Len(t, oldest, 1)
	require.Equal(t, "agent_running", oldest[0].EventType)

	anyLatest, err := store.ListNotifications(ctx, NotificationFilter{
		SubjectKind:     SubjectAgentSession,
		SubjectID:       child,
		IncludeResolved: true,
		NewestFirst:     true,
		Limit:           1,
	})
	require.NoError(t, err)
	require.Len(t, anyLatest, 1)
	require.Equal(t, "agent_completed", anyLatest[0].EventType)
}

// Kept local to the supervision package so this test does not depend on the CLI
// resolver's command-package helper.
var agentSessionCompletionLifecycleEventTypesForTest = []string{
	"agent_running", "agent_completed", "agent_failed", "agent_interrupted",
}
