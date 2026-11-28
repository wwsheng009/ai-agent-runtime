package runtimeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestTeamProfileRegistryAPIIdentityScopeAndLifecycle(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-profile-api.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-workspace-a": {UserID: "alice", WorkspaceID: "workspace-a"},
			"alice-workspace-b": {UserID: "alice", WorkspaceID: "workspace-b"},
			"bob-workspace-a":   {UserID: "bob", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	doRequest := func(method, path, apiKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			request.Header.Set("X-API-Key", apiKey)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	profileBody := func(config string) string {
		return `{"config":` + config + `}`
	}

	unauthenticated := doRequest(http.MethodGet,
		"/api/runtime/team-profiles?owner_id=alice&workspace_id=workspace-a", "", "")
	require.Equal(t, http.StatusUnauthorized, unauthenticated.Code, unauthenticated.Body.String())
	require.Contains(t, unauthenticated.Body.String(), "TEAM_PRODUCT_UNAUTHENTICATED")

	forgedJSON := doRequest(http.MethodPost, "/api/runtime/team-profiles", "alice-workspace-a",
		`{"config":{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer"},"owner_id":"bob","workspace_id":"workspace-b"}`)
	require.Equal(t, http.StatusBadRequest, forgedJSON.Code, forgedJSON.Body.String())
	require.Contains(t, forgedJSON.Body.String(), "TEAM_PRODUCT_INVALID")

	created := doRequest(http.MethodPost,
		"/api/runtime/team-profiles?owner_id=bob&workspace_id=workspace-b",
		"alice-workspace-a",
		profileBody(`{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer","description":"Backend services"}`))
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Profile team.TeamProfile        `json:"profile"`
		Version team.TeamProfileVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, "alice", createPayload.Profile.OwnerID)
	require.Equal(t, "workspace-a", createPayload.Profile.WorkspaceID)
	require.Equal(t, team.TeamProfileStatusDraft, createPayload.Profile.Status)
	require.Equal(t, int64(1), createPayload.Profile.LatestVersion)
	require.Equal(t, createPayload.Profile.ID, createPayload.Version.ProfileID)
	require.Equal(t, int64(1), createPayload.Version.Version)
	profileID := createPayload.Profile.ID
	profilePath := "/api/runtime/team-profiles/" + profileID

	bobCreated := doRequest(http.MethodPost, "/api/runtime/team-profiles?workspace_id=workspace-b", "bob-workspace-a",
		profileBody(`{"schema_version":1,"profile_key":"bob-engineer","name":"Bob Engineer"}`))
	require.Equal(t, http.StatusCreated, bobCreated.Code, bobCreated.Body.String())
	var bobPayload struct {
		Profile team.TeamProfile `json:"profile"`
	}
	require.NoError(t, json.Unmarshal(bobCreated.Body.Bytes(), &bobPayload))
	require.Equal(t, "bob", bobPayload.Profile.OwnerID)
	require.Equal(t, "workspace-a", bobPayload.Profile.WorkspaceID)

	listAlice := doRequest(http.MethodGet,
		"/api/runtime/team-profiles?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, listAlice.Code, listAlice.Body.String())
	var listAlicePayload struct {
		Profiles []team.TeamProfile `json:"profiles"`
		Count    int                `json:"count"`
	}
	require.NoError(t, json.Unmarshal(listAlice.Body.Bytes(), &listAlicePayload))
	require.Equal(t, 1, listAlicePayload.Count)
	require.Len(t, listAlicePayload.Profiles, 1)
	require.Equal(t, profileID, listAlicePayload.Profiles[0].ID)

	listWorkspaceB := doRequest(http.MethodGet,
		"/api/runtime/team-profiles?workspace_id=workspace-a", "alice-workspace-b", "")
	require.Equal(t, http.StatusOK, listWorkspaceB.Code, listWorkspaceB.Body.String())
	var listWorkspaceBPayload struct {
		Profiles []team.TeamProfile `json:"profiles"`
		Count    int                `json:"count"`
	}
	require.NoError(t, json.Unmarshal(listWorkspaceB.Body.Bytes(), &listWorkspaceBPayload))
	require.Equal(t, 0, listWorkspaceBPayload.Count)
	require.Empty(t, listWorkspaceBPayload.Profiles)

	listBob := doRequest(http.MethodGet, "/api/runtime/team-profiles?owner_id=alice&workspace_id=workspace-b", "bob-workspace-a", "")
	require.Equal(t, http.StatusOK, listBob.Code, listBob.Body.String())
	var listBobPayload struct {
		Profiles []team.TeamProfile `json:"profiles"`
	}
	require.NoError(t, json.Unmarshal(listBob.Body.Bytes(), &listBobPayload))
	require.Len(t, listBobPayload.Profiles, 1)
	require.Equal(t, bobPayload.Profile.ID, listBobPayload.Profiles[0].ID)

	ownGet := doRequest(http.MethodGet, profilePath+"?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, ownGet.Code, ownGet.Body.String())
	var ownGetPayload struct {
		Profile team.TeamProfile        `json:"profile"`
		Version team.TeamProfileVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(ownGet.Body.Bytes(), &ownGetPayload))
	require.Equal(t, profileID, ownGetPayload.Profile.ID)
	require.Equal(t, "alice", ownGetPayload.Profile.OwnerID)
	require.Equal(t, "workspace-a", ownGetPayload.Profile.WorkspaceID)
	require.Equal(t, int64(1), ownGetPayload.Version.Version)

	foreignWorkspaceGet := doRequest(http.MethodGet, profilePath, "alice-workspace-b", "")
	require.Equal(t, http.StatusNotFound, foreignWorkspaceGet.Code, foreignWorkspaceGet.Body.String())
	require.Contains(t, foreignWorkspaceGet.Body.String(), "TEAM_PROFILE_NOT_FOUND")
	foreignOwnerGet := doRequest(http.MethodGet, profilePath, "bob-workspace-a", "")
	require.Equal(t, http.StatusNotFound, foreignOwnerGet.Code, foreignOwnerGet.Body.String())

	foreignVersions := doRequest(http.MethodGet, profilePath+"/versions", "alice-workspace-b", "")
	require.Equal(t, http.StatusNotFound, foreignVersions.Code, foreignVersions.Body.String())
	foreignVersion := doRequest(http.MethodGet, profilePath+"/versions/1", "bob-workspace-a", "")
	require.Equal(t, http.StatusNotFound, foreignVersion.Code, foreignVersion.Body.String())

	versionConflict := doRequest(http.MethodPut, profilePath+"?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a",
		`{"expected_version":9,"config":{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer v2"}}`)
	require.Equal(t, http.StatusConflict, versionConflict.Code, versionConflict.Body.String())
	require.Contains(t, versionConflict.Body.String(), "TEAM_PROFILE_VERSION_CONFLICT")

	updated := doRequest(http.MethodPut, profilePath+"?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a",
		`{"expected_version":1,"config":{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer v2","description":"Updated services"}}`)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	var updatePayload struct {
		Profile team.TeamProfile        `json:"profile"`
		Version team.TeamProfileVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(updated.Body.Bytes(), &updatePayload))
	require.Equal(t, int64(2), updatePayload.Profile.LatestVersion)
	require.Equal(t, int64(2), updatePayload.Version.Version)
	require.Equal(t, "alice", updatePayload.Profile.OwnerID)
	require.Equal(t, "workspace-a", updatePayload.Profile.WorkspaceID)

	published := doRequest(http.MethodPost, profilePath+"/publish?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a",
		`{"expected_version":2}`)
	require.Equal(t, http.StatusOK, published.Code, published.Body.String())
	var publishPayload struct {
		Profile team.TeamProfile        `json:"profile"`
		Version team.TeamProfileVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(published.Body.Bytes(), &publishPayload))
	require.Equal(t, team.TeamProfileStatusPublished, publishPayload.Profile.Status)
	require.Equal(t, int64(2), publishPayload.Profile.PublishedVersion)
	require.Equal(t, int64(2), publishPayload.Version.Version)
	require.True(t, publishPayload.Version.Published)

	updatedAfterPublish := doRequest(http.MethodPut, profilePath, "alice-workspace-a",
		`{"expected_version":2,"config":{"schema_version":1,"profile_key":"backend-engineer","name":"Backend Engineer","description":"Draft after publish"}}`)
	require.Equal(t, http.StatusOK, updatedAfterPublish.Code, updatedAfterPublish.Body.String())
	var thirdPayload struct {
		Profile team.TeamProfile `json:"profile"`
	}
	require.NoError(t, json.Unmarshal(updatedAfterPublish.Body.Bytes(), &thirdPayload))
	require.Equal(t, int64(3), thirdPayload.Profile.LatestVersion)
	require.Equal(t, int64(2), thirdPayload.Profile.PublishedVersion)
	require.Equal(t, team.TeamProfileStatusDraft, thirdPayload.Profile.Status)

	versions := doRequest(http.MethodGet, profilePath+"/versions?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, versions.Code, versions.Body.String())
	var versionsPayload struct {
		ProfileID string                    `json:"profile_id"`
		Versions  []team.TeamProfileVersion `json:"versions"`
		Count     int                       `json:"count"`
	}
	require.NoError(t, json.Unmarshal(versions.Body.Bytes(), &versionsPayload))
	require.Equal(t, profileID, versionsPayload.ProfileID)
	require.Equal(t, 3, versionsPayload.Count)
	require.Len(t, versionsPayload.Versions, 3)
	require.Equal(t, int64(3), versionsPayload.Versions[0].Version)
	require.Equal(t, int64(2), versionsPayload.Versions[1].Version)
	require.True(t, versionsPayload.Versions[1].Published)
	require.Equal(t, int64(1), versionsPayload.Versions[2].Version)

	versionRead := doRequest(http.MethodGet, profilePath+"/versions/2?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, versionRead.Code, versionRead.Body.String())
	var versionReadPayload struct {
		Version team.TeamProfileVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(versionRead.Body.Bytes(), &versionReadPayload))
	require.Equal(t, profileID, versionReadPayload.Version.ProfileID)
	require.Equal(t, int64(2), versionReadPayload.Version.Version)
	require.True(t, versionReadPayload.Version.Published)

	clone := doRequest(http.MethodPost, profilePath+"/clone?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a",
		`{"profile_key":"backend-engineer-copy","name":"Backend Engineer Copy","description":"Copied","source_version":2}`)
	require.Equal(t, http.StatusCreated, clone.Code, clone.Body.String())
	var clonePayload struct {
		Profile team.TeamProfile        `json:"profile"`
		Version team.TeamProfileVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(clone.Body.Bytes(), &clonePayload))
	require.Equal(t, "alice", clonePayload.Profile.OwnerID)
	require.Equal(t, "workspace-a", clonePayload.Profile.WorkspaceID)
	require.Equal(t, "backend-engineer-copy", clonePayload.Profile.ProfileKey)
	require.Equal(t, "Backend Engineer Copy", clonePayload.Profile.Name)
	require.Equal(t, int64(1), clonePayload.Profile.LatestVersion)
	require.Equal(t, int64(1), clonePayload.Version.Version)
	cloneID := clonePayload.Profile.ID

	foreignArchive := doRequest(http.MethodPost, profilePath+"/archive", "bob-workspace-a", "")
	require.Equal(t, http.StatusNotFound, foreignArchive.Code, foreignArchive.Body.String())

	archived := doRequest(http.MethodPost, profilePath+"/archive?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, archived.Code, archived.Body.String())
	require.Contains(t, archived.Body.String(), `"archived":true`)

	defaultListAfterArchive := doRequest(http.MethodGet,
		"/api/runtime/team-profiles?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, defaultListAfterArchive.Code, defaultListAfterArchive.Body.String())
	var defaultListAfterArchivePayload struct {
		Profiles []team.TeamProfile `json:"profiles"`
	}
	require.NoError(t, json.Unmarshal(defaultListAfterArchive.Body.Bytes(), &defaultListAfterArchivePayload))
	require.Len(t, defaultListAfterArchivePayload.Profiles, 1)
	require.Equal(t, cloneID, defaultListAfterArchivePayload.Profiles[0].ID)

	archivedList := doRequest(http.MethodGet,
		"/api/runtime/team-profiles?status=archived&owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, archivedList.Code, archivedList.Body.String())
	var archivedListPayload struct {
		Profiles []team.TeamProfile `json:"profiles"`
	}
	require.NoError(t, json.Unmarshal(archivedList.Body.Bytes(), &archivedListPayload))
	require.Len(t, archivedListPayload.Profiles, 1)
	require.Equal(t, profileID, archivedListPayload.Profiles[0].ID)
	require.Equal(t, team.TeamProfileStatusArchived, archivedListPayload.Profiles[0].Status)

	archivedGet := doRequest(http.MethodGet, profilePath, "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, archivedGet.Code, archivedGet.Body.String())
	var archivedGetPayload struct {
		Profile team.TeamProfile `json:"profile"`
	}
	require.NoError(t, json.Unmarshal(archivedGet.Body.Bytes(), &archivedGetPayload))
	require.Equal(t, team.TeamProfileStatusArchived, archivedGetPayload.Profile.Status)

	foreignCloneGet := doRequest(http.MethodGet, "/api/runtime/team-profiles/"+cloneID, "alice-workspace-b", "")
	require.Equal(t, http.StatusNotFound, foreignCloneGet.Code, foreignCloneGet.Body.String())
}

func TestTeamProfileRegistryAPIUnavailableWithoutRegistry(t *testing.T) {
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(teamProductNonStarterStore{})
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-workspace-a": {UserID: "alice", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	request := httptest.NewRequest(http.MethodGet, "/api/runtime/team-profiles", strings.NewReader(""))
	request.Header.Set("X-API-Key", "alice-workspace-a")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "TEAM_PROFILE_REGISTRY_UNAVAILABLE")
}

func TestTeamProfileBuiltInsAreListedAndCloneIntoVerifiedWorkspace(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-profile-builtins-api.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-workspace-a": {UserID: "alice", WorkspaceID: "workspace-a"},
			"alice-workspace-b": {UserID: "alice", WorkspaceID: "workspace-b"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	doRequest := func(method, path, apiKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-API-Key", apiKey)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	listed := doRequest(http.MethodGet, "/api/runtime/team-profiles", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	var listedPayload struct {
		Profiles        []team.TeamProfile        `json:"profiles"`
		BuiltInProfiles []team.TeamBuiltInProfile `json:"built_in_profiles"`
	}
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &listedPayload))
	require.Empty(t, listedPayload.Profiles)
	require.Len(t, listedPayload.BuiltInProfiles, 9)
	for _, builtIn := range listedPayload.BuiltInProfiles {
		require.True(t, builtIn.BuiltIn)
		require.Equal(t, int64(1), builtIn.Version)
	}

	invalidCloneOption := doRequest(http.MethodPost,
		"/api/runtime/team-profiles/builtins/backend-engineer/clone",
		"alice-workspace-a",
		`{"source_version":2}`)
	require.Equal(t, http.StatusBadRequest, invalidCloneOption.Code, invalidCloneOption.Body.String())

	cloned := doRequest(http.MethodPost,
		"/api/runtime/team-profiles/builtins/backend-engineer/clone",
		"alice-workspace-a",
		`{"profile_key":"backend-engineer-custom","name":"My Backend Engineer"}`)
	require.Equal(t, http.StatusCreated, cloned.Code, cloned.Body.String())
	var clonedPayload struct {
		Profile              team.TeamProfile        `json:"profile"`
		Version              team.TeamProfileVersion `json:"version"`
		SourceProfileKey     string                  `json:"source_profile_key"`
		SourceProfileVersion int64                   `json:"source_profile_version"`
	}
	require.NoError(t, json.Unmarshal(cloned.Body.Bytes(), &clonedPayload))
	require.Equal(t, "alice", clonedPayload.Profile.OwnerID)
	require.Equal(t, "workspace-a", clonedPayload.Profile.WorkspaceID)
	require.Equal(t, "backend-engineer-custom", clonedPayload.Profile.ProfileKey)
	require.Equal(t, team.TeamProfileStatusDraft, clonedPayload.Profile.Status)
	require.Equal(t, int64(1), clonedPayload.Version.Version)
	require.Equal(t, "backend-engineer", clonedPayload.SourceProfileKey)
	require.Equal(t, int64(1), clonedPayload.SourceProfileVersion)
	var clonedConfig team.TeammateProfile
	require.NoError(t, json.Unmarshal(clonedPayload.Version.Config, &clonedConfig))
	require.Contains(t, clonedConfig.RolePrompt, "assigned backend change")
	require.Empty(t, clonedConfig.ToolPolicy.Allowlist)
	require.True(t, clonedConfig.ToolPolicy.InheritTeamPolicy)

	clonedConfig.Name = "My Backend Engineer v2"
	clonedConfig.Description = "Customized in this workspace"
	updatedConfig, err := json.Marshal(clonedConfig)
	require.NoError(t, err)
	updateBody, err := json.Marshal(map[string]interface{}{
		"expected_version": 1,
		"config":           json.RawMessage(updatedConfig),
	})
	require.NoError(t, err)
	updated := doRequest(http.MethodPut,
		"/api/runtime/team-profiles/"+clonedPayload.Profile.ID,
		"alice-workspace-a", string(updateBody))
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	var updatedPayload struct {
		Profile team.TeamProfile `json:"profile"`
	}
	require.NoError(t, json.Unmarshal(updated.Body.Bytes(), &updatedPayload))
	require.Equal(t, int64(2), updatedPayload.Profile.LatestVersion)
	require.Equal(t, "My Backend Engineer v2", updatedPayload.Profile.Name)

	foreignGet := doRequest(http.MethodGet,
		"/api/runtime/team-profiles/"+clonedPayload.Profile.ID,
		"alice-workspace-b", "")
	require.Equal(t, http.StatusNotFound, foreignGet.Code, foreignGet.Body.String())

	unknown := doRequest(http.MethodPost,
		"/api/runtime/team-profiles/builtins/not-a-role/clone",
		"alice-workspace-a", `{}`)
	require.Equal(t, http.StatusNotFound, unknown.Code, unknown.Body.String())
	require.Contains(t, unknown.Body.String(), "TEAM_PROFILE_BUILTIN_NOT_FOUND")
}
