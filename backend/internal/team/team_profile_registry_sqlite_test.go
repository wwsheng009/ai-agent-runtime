package team

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLiteTeamProfileRegistryVersionsScopePublishCloneArchiveAndReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "team-profile-registry.db")
	store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	created, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
		Config: json.RawMessage(`{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer","description":"Backend services"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, TeamProfileStatusDraft, created.Status)
	assert.Equal(t, int64(1), created.LatestVersion)
	assert.Equal(t, int64(0), created.PublishedVersion)

	_, err = store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a",
		Config: json.RawMessage(`{"schema_version":1,"profile_key":"backend-engineer","name":"Duplicate"}`),
	})
	require.ErrorIs(t, err, ErrTeamProfileKeyConflict)

	own, err := store.GetTeamProfile(ctx, "alice", "workspace-a", created.ID)
	require.NoError(t, err)
	require.NotNil(t, own)
	assert.Equal(t, created.ID, own.ID)
	foreignOwner, err := store.GetTeamProfile(ctx, "bob", "workspace-a", created.ID)
	require.NoError(t, err)
	assert.Nil(t, foreignOwner)
	foreignWorkspace, err := store.GetTeamProfile(ctx, "alice", "workspace-b", created.ID)
	require.NoError(t, err)
	assert.Nil(t, foreignWorkspace)
	foreignVersion, err := store.GetTeamProfileVersion(ctx, "bob", "workspace-a", created.ID, 1)
	require.ErrorIs(t, err, ErrTeamProfileNotFound)
	assert.Nil(t, foreignVersion)
	foreignHistory, err := store.ListTeamProfileVersions(ctx, "alice", "workspace-b", created.ID)
	require.ErrorIs(t, err, ErrTeamProfileNotFound)
	assert.Nil(t, foreignHistory)

	updatedConfig := json.RawMessage(`{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer","description":"Updated services","role_prompt":"Implement bounded backend work."}`)
	updated, err := store.UpdateTeamProfile(ctx, TeamProfileUpdateRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, CreatedBy: "alice", Config: updatedConfig,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), updated.LatestVersion)
	assert.Equal(t, TeamProfileStatusDraft, updated.Status)

	_, err = store.UpdateTeamProfile(ctx, TeamProfileUpdateRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, CreatedBy: "alice", Config: updatedConfig,
	})
	require.ErrorIs(t, err, ErrTeamProfileVersionConflict)

	_, err = store.UpdateTeamProfile(ctx, TeamProfileUpdateRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 2, CreatedBy: "alice",
		Config: json.RawMessage(`{"schema_version":1,"profile_key":"renamed-key","name":"Backend Engineer"}`),
	})
	require.ErrorIs(t, err, ErrTeamProfileInvalid, "profile_key is a stable identifier")

	published, err := store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 2, Version: 2,
	})
	require.NoError(t, err)
	assert.Equal(t, TeamProfileStatusPublished, published.Status)
	assert.Equal(t, int64(2), published.PublishedVersion)

	thirdConfig := json.RawMessage(`{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer","description":"Draft after publish"}`)
	third, err := store.UpdateTeamProfile(ctx, TeamProfileUpdateRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 2, CreatedBy: "alice", Config: thirdConfig,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(3), third.LatestVersion)
	assert.Equal(t, int64(2), third.PublishedVersion, "editing must not move the published revision")
	assert.Equal(t, TeamProfileStatusDraft, third.Status)

	versions, err := store.ListTeamProfileVersions(ctx, "alice", "workspace-a", created.ID)
	require.NoError(t, err)
	require.Len(t, versions, 3)
	assert.Equal(t, int64(3), versions[0].Version)
	assert.False(t, versions[0].Published)
	assert.Equal(t, int64(2), versions[1].Version)
	assert.True(t, versions[1].Published)
	assert.Equal(t, int64(1), versions[2].Version)
	assert.False(t, versions[2].Published)

	_, err = store.db.ExecContext(ctx, `UPDATE team_profiles SET published_version = 4 WHERE id = ?`, created.ID)
	require.Error(t, err, "SQLite check must keep published_version within latest_version")

	_, err = store.db.ExecContext(ctx, `UPDATE team_profile_versions SET config_json = '{}' WHERE profile_id = ? AND version = 2`, created.ID)
	require.Error(t, err, "SQLite guard must prevent overwriting immutable version rows")
	_, err = store.db.ExecContext(ctx, `DELETE FROM team_profile_versions WHERE profile_id = ? AND version = 2`, created.ID)
	require.Error(t, err, "SQLite guard must prevent deleting immutable version rows")
	_, err = store.db.ExecContext(ctx, `DELETE FROM team_profiles WHERE id = ?`, created.ID)
	require.Error(t, err, "foreign keys must prevent hard-deleting a profile with revisions")

	clone, err := store.CloneTeamProfile(ctx, TeamProfileCloneRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
	})
	require.NoError(t, err)
	require.NotNil(t, clone)
	assert.Equal(t, "backend-engineer-copy", clone.ProfileKey)
	assert.Equal(t, "Backend Engineer Copy", clone.Name)
	cloneVersion, err := store.GetTeamProfileVersion(ctx, "alice", "workspace-a", clone.ID, 1)
	require.NoError(t, err)
	require.NotNil(t, cloneVersion)
	var expectedClone, actualClone TeammateProfile
	require.NoError(t, json.Unmarshal(updatedConfig, &expectedClone))
	require.NoError(t, json.Unmarshal(cloneVersion.Config, &actualClone))
	expectedClone.ProfileKey = actualClone.ProfileKey
	expectedClone.Name = actualClone.Name
	assert.Equal(t, expectedClone, actualClone, "clone preserves the published revision content while rewriting its default key/name")
	assert.NotEqual(t, "Draft after publish", actualClone.Description, "clone must not use the newer unpublished draft")

	require.NoError(t, store.ArchiveTeamProfile(ctx, TeamProfileArchiveRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
	}))
	require.NoError(t, store.ArchiveTeamProfile(ctx, TeamProfileArchiveRequest{
		ID: created.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
	}), "archive should be idempotent")
	archived, err := store.GetTeamProfile(ctx, "alice", "workspace-a", created.ID)
	require.NoError(t, err)
	require.NotNil(t, archived)
	assert.Equal(t, TeamProfileStatusArchived, archived.Status)
	assert.NotNil(t, archived.ArchivedAt)
	visible, err := store.ListTeamProfiles(ctx, "alice", "workspace-a", "", 0)
	require.NoError(t, err)
	assert.Len(t, visible, 1, "default listing hides archived profiles and retains the clone")
	archiveList, err := store.ListTeamProfiles(ctx, "alice", "workspace-a", TeamProfileStatusArchived, 0)
	require.NoError(t, err)
	require.Len(t, archiveList, 1)

	require.NoError(t, store.Close())
	reopened, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	restored, err := reopened.GetTeamProfile(ctx, "alice", "workspace-a", created.ID)
	require.NoError(t, err)
	require.NotNil(t, restored)
	assert.Equal(t, int64(3), restored.LatestVersion)
	assert.Equal(t, int64(2), restored.PublishedVersion)
	restoredPublished, err := reopened.GetTeamProfileVersion(ctx, "alice", "workspace-a", created.ID, 2)
	require.NoError(t, err)
	require.NotNil(t, restoredPublished)
	assert.True(t, restoredPublished.Published)
}

func TestSQLiteTeamProfileRegistryRejectsInvalidVersionAndArchivedWrites(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "team-profile-invalid.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	_, err = store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a",
		Config: json.RawMessage(`{"schema_version":1,"profile_key":"not valid","name":"Invalid"}`),
	})
	require.ErrorIs(t, err, ErrTeamProfileInvalid)

	profile, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a",
		Config: json.RawMessage(`{"schema_version":1,"profile_key":"qa-engineer","name":"QA Engineer"}`),
	})
	require.NoError(t, err)
	require.NoError(t, store.ArchiveTeamProfile(ctx, TeamProfileArchiveRequest{
		ID: profile.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
	}))
	_, err = store.UpdateTeamProfile(ctx, TeamProfileUpdateRequest{
		ID: profile.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Config: json.RawMessage(`{"schema_version":1,"profile_key":"qa-engineer","name":"QA Engineer v2"}`),
	})
	require.ErrorIs(t, err, ErrTeamProfileArchived)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.ErrorIs(t, err, ErrTeamProfileArchived)
}

func TestSQLiteTeamProfileCloneKeepsDefaultMetadataWithinSchemaLimits(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "team-profile-clone-limits.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	config, err := json.Marshal(TeammateProfile{
		SchemaVersion: TeammateProfileSchemaVersion,
		ProfileKey:    strings.Repeat("a", 64),
		Name:          strings.Repeat("N", 128),
	})
	require.NoError(t, err)
	source, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Config: config,
	})
	require.NoError(t, err)

	clone, err := store.CloneTeamProfile(ctx, TeamProfileCloneRequest{
		ID: source.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
	})
	require.NoError(t, err)
	require.NotNil(t, clone)
	assert.LessOrEqual(t, len(clone.ProfileKey), 64)
	assert.True(t, strings.HasSuffix(clone.ProfileKey, "-copy"))
	assert.LessOrEqual(t, len([]rune(clone.Name)), 128)
	assert.True(t, strings.HasSuffix(clone.Name, " Copy"))
}
