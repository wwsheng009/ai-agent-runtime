package memorystore

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStatusReportsReadUsageWriteFailures(t *testing.T) {
	ctx := context.Background()
	store, err := New(Config{ProjectRoot: t.TempDir(), Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	status, err := store.Status(ctx)
	require.NoError(t, err)
	require.Zero(t, status.ReadUsageWriteFailures)

	require.NoError(t, store.IncrementRuntimeMetric(ctx, MetricReadUsageWriteFailures, 2))
	status, err = store.Status(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, status.ReadUsageWriteFailures)
}
