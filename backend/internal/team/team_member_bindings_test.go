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
		MemberKey:   "backend",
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
		MemberKey:   "backend",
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
		MemberKey:       "backend",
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
		MemberKey:       "backend",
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

func TestSQLiteTeamTemplateConfigBindingIsValidatedAndSnapshottedForRun(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	binding, err := store.CreateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		WorkspaceID: "workspace-a",
		UserID:      "bound-user",
		MemberKey:   "backend",
		DisplayName: "Bound engineer",
		Capacity:    1,
		Enabled:     true,
	})
	require.NoError(t, err)

	config := validTeamTemplateConfigConfig()
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(config, &object))
	var members []map[string]interface{}
	require.NoError(t, json.Unmarshal(object["members"], &members))
	members[0]["binding_id"] = binding.ID
	object["members"], err = json.Marshal(members)
	require.NoError(t, err)
	config, err = json.Marshal(object)
	require.NoError(t, err)

	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Bound Engineering", Config: config,
	})
	require.NoError(t, err)
	published, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, published)
	require.NotNil(t, revision)

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedTemplateVersion: published.Version, Goal: "run with a bound member",
		IdempotencyKey: "bound-member-run",
	})
	require.NoError(t, err)
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	require.Len(t, envelope.ResolvedMemberBindings, 1)
	require.Equal(t, "bound-user", envelope.ResolvedMemberBindings[0].UserID)
	require.Equal(t, binding.ID, envelope.ResolvedMemberBindings[0].BindingID)
}

func TestSQLiteTeamTemplateConfigBindingMemberMismatchBlocksPublish(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	binding, err := store.CreateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		WorkspaceID: "workspace-a", UserID: "bound-user", MemberKey: "other-member",
		DisplayName: "Wrong role", Capacity: 1, Enabled: true,
	})
	require.NoError(t, err)
	config := validTeamTemplateConfigConfig()
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(config, &object))
	var members []map[string]interface{}
	require.NoError(t, json.Unmarshal(object["members"], &members))
	members[0]["binding_id"] = binding.ID
	object["members"], err = json.Marshal(members)
	require.NoError(t, err)
	config, err = json.Marshal(object)
	require.NoError(t, err)
	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Mismatch", Config: config,
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrTeamMemberBindingRoleMismatch))
}
