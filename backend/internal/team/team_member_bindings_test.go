package team

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSQLiteTeamMemberBindingCRUDIsWorkspaceScopedAndVersioned(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	binding, err := store.CreateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		WorkspaceID: "workspace-a",
		UserID:      "user-a",
		ProfileKey:  "backend",
		DisplayName: "Backend owner",
		Capacity:    1,
		Enabled:     true,
	})
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, int64(1), binding.Version)
	require.True(t, binding.Enabled)

	duplicate, err := store.CreateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		WorkspaceID: "workspace-a",
		UserID:      "user-a",
		ProfileKey:  "backend",
		DisplayName: "Duplicate",
		Capacity:    1,
		Enabled:     true,
	})
	require.Nil(t, duplicate)
	require.ErrorIs(t, err, ErrTeamMemberBindingConflict)

	hidden, err := store.GetTeamMemberBinding(ctx, "workspace-b", binding.ID)
	require.NoError(t, err)
	require.Nil(t, hidden)

	listed, err := store.ListTeamMemberBindings(ctx, "workspace-a", "backend", 10)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, binding.ID, listed[0].ID)

	updated, err := store.UpdateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		ID:              binding.ID,
		WorkspaceID:     "workspace-a",
		UserID:          "user-a",
		ProfileKey:      "backend",
		DisplayName:     "Updated owner",
		Capacity:        2,
		Enabled:         false,
		ExpectedVersion: binding.Version,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), updated.Version)
	require.False(t, updated.Enabled)

	_, err = store.UpdateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		ID:              binding.ID,
		WorkspaceID:     "workspace-a",
		UserID:          "user-a",
		ProfileKey:      "backend",
		DisplayName:     "Stale",
		Capacity:        1,
		Enabled:         true,
		ExpectedVersion: binding.Version,
	})
	require.ErrorIs(t, err, ErrTeamMemberBindingVersionConflict)

	require.NoError(t, store.DeleteTeamMemberBinding(ctx, "workspace-a", binding.ID, updated.Version))
	deleted, err := store.GetTeamMemberBinding(ctx, "workspace-a", binding.ID)
	require.NoError(t, err)
	require.Nil(t, deleted)
}

func TestSQLiteTeamBlueprintBindingIsValidatedAndSnapshottedForRun(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	lead, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("team-lead", "Team Lead"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: lead.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a", ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	worker, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("backend-engineer", "Backend Engineer"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: worker.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a", ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	binding, err := store.CreateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		WorkspaceID: "workspace-a",
		UserID:      "bound-user",
		ProfileKey:  "backend-engineer",
		DisplayName: "Bound engineer",
		Capacity:    1,
		Enabled:     true,
	})
	require.NoError(t, err)

	config := validTeamBlueprintConfig("team-lead", "backend-engineer", 1, 1)
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(config, &object))
	var members []map[string]interface{}
	require.NoError(t, json.Unmarshal(object["members"], &members))
	members[0]["binding_id"] = binding.ID
	object["members"], err = json.Marshal(members)
	require.NoError(t, err)
	config, err = json.Marshal(object)
	require.NoError(t, err)

	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Bound Engineering", Config: config,
	})
	require.NoError(t, err)
	published, revision, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, published)
	require.NotNil(t, revision)

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedDefinitionVersion: published.Version, Goal: "run with a bound member",
		IdempotencyKey: "bound-member-run",
	})
	require.NoError(t, err)
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	require.Len(t, envelope.ResolvedMemberBindings, 1)
	require.Equal(t, "bound-user", envelope.ResolvedMemberBindings[0].UserID)
	require.Equal(t, binding.ID, envelope.ResolvedMemberBindings[0].BindingID)
}

func TestSQLiteTeamBlueprintBindingProfileMismatchBlocksPublish(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	lead, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("team-lead", "Team Lead"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: lead.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a", ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)
	worker, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("backend-engineer", "Backend Engineer"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: worker.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a", ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)
	binding, err := store.CreateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		WorkspaceID: "workspace-a", UserID: "bound-user", ProfileKey: "team-lead",
		DisplayName: "Wrong role", Capacity: 1, Enabled: true,
	})
	require.NoError(t, err)
	config := validTeamBlueprintConfig("team-lead", "backend-engineer", 1, 1)
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(config, &object))
	var members []map[string]interface{}
	require.NoError(t, json.Unmarshal(object["members"], &members))
	members[0]["binding_id"] = binding.ID
	object["members"], err = json.Marshal(members)
	require.NoError(t, err)
	config, err = json.Marshal(object)
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Mismatch", Config: config,
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrTeamMemberBindingProfileMismatch))
}
