package team

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// Worker IDs are globally unique. Reusing one in another Run must surface as
// a conflict instead of silently changing ownership.
func TestUpsertRunWorkerRejectsCrossRunIDReuse(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamA, err := store.CreateRun(ctx, RunRecord{ID: "team-a"})
	require.NoError(t, err)
	teamB, err := store.CreateRun(ctx, RunRecord{ID: "team-b"})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "dup-worker", TeamID: teamA, State: RunWorkerStateIdle})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "dup-worker", TeamID: teamB, State: RunWorkerStateIdle})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrRunWorkerExists), "want ErrRunWorkerExists, got %v", err)

	var conflict *RunWorkerConflictError
	require.True(t, errors.As(err, &conflict))
	require.Equal(t, "dup-worker", conflict.RunWorkerID)
	require.Equal(t, teamA, conflict.ExistingRunID)
	require.Equal(t, teamB, conflict.RequestedRunID)

	// Ownership must be untouched: Run A still owns the worker, Run B has none.
	membersA, err := store.ListRunWorkers(ctx, teamA)
	require.NoError(t, err)
	require.Len(t, membersA, 1, "original run must keep its worker")
	require.Equal(t, teamA, membersA[0].TeamID)

	membersB, err := store.ListRunWorkers(ctx, teamB)
	require.NoError(t, err)
	require.Empty(t, membersB, "conflicting run must not gain the worker")
}

// Updating an existing worker within its own Run must keep working.
func TestUpsertRunWorkerAllowsSameRunUpdate(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{ID: "team-own"})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "worker", TeamID: teamID, Name: "first", State: RunWorkerStateIdle})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "worker", TeamID: teamID, Name: "second", State: RunWorkerStateBusy})
	require.NoError(t, err)

	got, err := store.GetRunWorker(ctx, "worker")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "second", got.Name)
	require.Equal(t, RunWorkerStateBusy, got.State)
}
