package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSweepCriticalNotificationsDeliversOnce(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, "critical-notification-sweep")
	_, err := ProjectLifecycle(ctx, store, nil, LifecycleProjection{
		RootScopeID:           "root-sweep",
		TargetParentSessionID: "parent-sweep",
		SubjectKind:           SubjectAgentRun,
		SubjectID:             "run-sweep",
		EventType:             "agent_failed",
		Severity:              SeverityCritical,
		SupervisionState:      SupervisionTerminated,
		RecommendedAction:     string(ActionCancel),
		ResolutionState:       ResolutionUnresolved,
	})
	require.NoError(t, err)

	calls := 0
	deliver := func(context.Context, Notification) (bool, error) { calls++; return true, nil }
	scheduled, err := SweepCriticalNotifications(ctx, store, nil, deliver, 10)
	require.NoError(t, err)
	require.Equal(t, 1, scheduled)
	require.Equal(t, 1, calls)

	scheduled, err = SweepCriticalNotifications(ctx, store, nil, deliver, 10)
	require.NoError(t, err)
	require.Zero(t, scheduled, "a delivered event_seq must not redeliver")
	require.Equal(t, 1, calls)
}

func TestSweepCriticalNotificationsHonorsRunnable(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, "critical-notification-runnable")
	_, err := ProjectLifecycle(ctx, store, nil, LifecycleProjection{
		RootScopeID:           "root-runnable",
		TargetParentSessionID: "parent-runnable",
		SubjectKind:           SubjectAgentRun,
		SubjectID:             "run-runnable",
		EventType:             "agent_failed",
		Severity:              SeverityCritical,
		SupervisionState:      SupervisionTerminated,
		RecommendedAction:     string(ActionCancel),
		ResolutionState:       ResolutionUnresolved,
	})
	require.NoError(t, err)

	calls := 0
	deliver := func(context.Context, Notification) (bool, error) { calls++; return true, nil }
	scheduled, err := SweepCriticalNotifications(ctx, store, func(context.Context, string, string, string) bool { return false }, deliver, 10)
	require.NoError(t, err)
	require.Zero(t, scheduled)
	require.Zero(t, calls)
}
