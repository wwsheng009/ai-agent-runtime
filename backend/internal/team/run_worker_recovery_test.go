package team

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRecoverRunWorkersRestoresFrozenRosterOnlyForLeaseOwner(t *testing.T) {
	ctx := context.Background()
	f := newGateRunFixture(t)
	store := f.store
	workers, err := store.ListRunWorkers(ctx, f.teamID)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(workers), 2)
	missing, kept := workers[0], workers[1]
	require.NoError(t, store.UpdateRunWorkerState(ctx, kept.ID, RunWorkerStateOffline))
	db, err := store.dbHandle()
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "DELETE FROM team_run_workers WHERE id = ?", missing.ID)
	require.NoError(t, err)

	lease, ok, err := store.AcquireOrchestratorLease(ctx, OrchestratorLease{TeamID: f.teamID, OwnerID: "host"}, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	stale := *lease
	stale.FencingToken = "old-token"
	require.ErrorIs(t, store.RecoverRunWorkers(ctx, stale), ErrOrchestratorLeaseLost)
	absent, err := store.GetRunWorker(ctx, missing.ID)
	require.NoError(t, err)
	require.Nil(t, absent)

	require.NoError(t, store.RecoverRunWorkers(ctx, *lease))
	require.NoError(t, store.RecoverRunWorkers(ctx, *lease))
	restored, err := store.GetRunWorker(ctx, missing.ID)
	require.NoError(t, err)
	require.NotNil(t, restored)
	require.Equal(t, missing.MemberKey, restored.MemberKey)
	require.Equal(t, missing.SessionID, restored.SessionID)
	require.Equal(t, missing.Capabilities, restored.Capabilities)
	existing, err := store.GetRunWorker(ctx, kept.ID)
	require.NoError(t, err)
	require.Equal(t, RunWorkerStateOffline, existing.State)
	after, err := store.ListRunWorkers(ctx, f.teamID)
	require.NoError(t, err)
	require.Len(t, after, len(workers))
}
