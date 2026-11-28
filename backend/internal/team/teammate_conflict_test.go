package team

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// Teammate ids are stored in a table keyed by id alone. Reusing an id in a
// second team used to silently re-parent the row, so the first team lost its
// member while the second POST still returned success. That cross-team data
// loss must now surface as a conflict instead.
func TestUpsertTeammateRejectsCrossTeamIDReuse(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamA, err := store.CreateTeam(ctx, Team{ID: "team-a"})
	require.NoError(t, err)
	teamB, err := store.CreateTeam(ctx, Team{ID: "team-b"})
	require.NoError(t, err)

	_, err = store.UpsertTeammate(ctx, Teammate{ID: "dup-worker", TeamID: teamA, State: TeammateStateIdle})
	require.NoError(t, err)

	_, err = store.UpsertTeammate(ctx, Teammate{ID: "dup-worker", TeamID: teamB, State: TeammateStateIdle})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrTeammateExists), "want ErrTeammateExists, got %v", err)

	var conflict *TeammateConflictError
	require.True(t, errors.As(err, &conflict))
	require.Equal(t, "dup-worker", conflict.TeammateID)
	require.Equal(t, teamA, conflict.ExistingTeamID)
	require.Equal(t, teamB, conflict.RequestedTeamID)

	// Ownership must be untouched: team A still owns the member, team B has none.
	membersA, err := store.ListTeammates(ctx, teamA)
	require.NoError(t, err)
	require.Len(t, membersA, 1, "original team must keep its teammate")
	require.Equal(t, teamA, membersA[0].TeamID)

	membersB, err := store.ListTeammates(ctx, teamB)
	require.NoError(t, err)
	require.Empty(t, membersB, "conflicting team must not gain the teammate")
}

// Updating an existing teammate within its own team must keep working.
func TestUpsertTeammateAllowsSameTeamUpdate(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateTeam(ctx, Team{ID: "team-own"})
	require.NoError(t, err)

	_, err = store.UpsertTeammate(ctx, Teammate{ID: "worker", TeamID: teamID, Name: "first", State: TeammateStateIdle})
	require.NoError(t, err)

	_, err = store.UpsertTeammate(ctx, Teammate{ID: "worker", TeamID: teamID, Name: "second", State: TeammateStateBusy})
	require.NoError(t, err)

	got, err := store.GetTeammate(ctx, "worker")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "second", got.Name)
	require.Equal(t, TeammateStateBusy, got.State)
}
