package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func ageQueuedRun(t *testing.T, store *SQLiteSupervisionStore, runID string, at time.Time) {
	t.Helper()
	_, err := store.db.ExecContext(context.Background(), `
		UPDATE supervision_execution_runs
		SET created_at = ?, updated_at = ?
		WHERE run_id = ?
	`, formatRunTime(at), formatRunTime(at), runID)
	require.NoError(t, err)
}

func TestExecutionSupervisor_QueueExpiryForcesAbandonedRun(t *testing.T) {
	supervisor, store := newTestExecutionSupervisor(t, "sup-queue-expiry", ExecutionSupervisorConfig{
		Mode:                    "enforce",
		QueuedRunStaleAfter:     time.Hour,
		DefaultExecutionTimeout: 30 * time.Minute,
		DefaultProgressTimeout:  5 * time.Minute,
		DefaultApprovalTimeout:  time.Hour,
		DefaultCancelGrace:      15 * time.Second,
	}, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	supervisor.Now = func() time.Time { return now }

	run, err := supervisor.StartRun(ctx, RunSpec{
		RootSessionID:   "root-queue",
		ParentSessionID: "parent-queue",
		SessionID:       "child-queue",
	})
	require.NoError(t, err)
	require.Equal(t, RunStatusQueued, run.Status)
	ageQueuedRun(t, store, run.RunID, now.Add(-2*time.Hour))

	decisions, err := supervisor.ScanOnce(ctx)
	require.NoError(t, err)
	require.Len(t, decisions, 1)
	require.Equal(t, "queue_expired", decisions[0].Decision)
	require.Equal(t, "forced_terminal", decisions[0].ActionTaken)

	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, RunStatusAbandoned, got.Status)
	require.True(t, got.Terminal())
	require.Equal(t, CancelSourceQueueExpired, got.CancelSource)
	require.NotNil(t, got.FinishedAt)
	require.Equal(t, int64(2), got.FencingToken)

	notifications, err := store.ListNotifications(ctx, NotificationFilter{RootScopeID: "root-queue"})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	require.Equal(t, "queue_expired", notifications[0].EventType)
	require.Equal(t, SeverityCritical, notifications[0].Severity)
	require.True(t, notifications[0].ActionRequired())

	// The terminal row is no longer active, so a second scan cannot re-judge it.
	decisions, err = supervisor.ScanOnce(ctx)
	require.NoError(t, err)
	require.Empty(t, decisions)
}

func TestExecutionSupervisor_QueueExpiryObserveModeDoesNotMutate(t *testing.T) {
	supervisor, store := newTestExecutionSupervisor(t, "sup-queue-expiry-observe", ExecutionSupervisorConfig{
		Mode:                    "observe",
		QueuedRunStaleAfter:     time.Hour,
		DefaultExecutionTimeout: 30 * time.Minute,
		DefaultProgressTimeout:  5 * time.Minute,
		DefaultApprovalTimeout:  time.Hour,
		DefaultCancelGrace:      15 * time.Second,
	}, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	supervisor.Now = func() time.Time { return now }

	run, err := supervisor.StartRun(ctx, RunSpec{
		RootSessionID:   "root-queue-observe",
		ParentSessionID: "parent-queue-observe",
		SessionID:       "child-queue-observe",
	})
	require.NoError(t, err)
	ageQueuedRun(t, store, run.RunID, now.Add(-2*time.Hour))

	decisions, err := supervisor.ScanOnce(ctx)
	require.NoError(t, err)
	require.Len(t, decisions, 1)
	require.Equal(t, "queue_expired", decisions[0].Decision)
	require.Equal(t, "none_observe", decisions[0].ActionTaken)

	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, RunStatusQueued, got.Status, "observe mode must not terminate the run")
	require.Nil(t, got.FinishedAt)

	notifications, err := store.ListNotifications(ctx, NotificationFilter{RootScopeID: "root-queue-observe"})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	require.Equal(t, "queue_expired", notifications[0].EventType)
	firstVersion := notifications[0].Version

	// Observe mode never terminalizes the run, so it will judge it again on the
	// next scan. The projection itself must be deduped: refreshing the same
	// notification every 5s would only bump the version/WAL.
	decisions, err = supervisor.ScanOnce(ctx)
	require.NoError(t, err)
	require.Len(t, decisions, 1)
	replayed, err := store.GetNotification(ctx, notifications[0].NotificationID)
	require.NoError(t, err)
	require.NotNil(t, replayed)
	require.Equal(t, firstVersion, replayed.Version,
		"observe-mode queue expiry must not rewrite the same notification every scan")
}
