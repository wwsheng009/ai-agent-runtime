package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMetricsSnapshotWakeConsumption(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, "resume-admission-metrics")
	now := time.Now().UTC()

	for _, consumption := range []string{"model_turn", "notification_only", "stale", "observed"} {
		require.NoError(t, store.MarkWakeDelivered(ctx, WakeDelivered{
			NotifyKey:   "nk-" + consumption,
			RootScopeID: "root-1",
			DeliveredAt: now,
			Consumption: consumption,
		}))
	}

	snapshot, err := CollectMetricsSnapshot(ctx, store, MetricsSnapshotOptions{})
	require.NoError(t, err)
	metrics := snapshot.ResumeAdmission
	require.Equal(t, 1, metrics.ModelTurns)
	require.Equal(t, 1, metrics.NotificationOnly)
	require.Equal(t, 1, metrics.Stale)
	require.Equal(t, 1, metrics.Observed)
}
