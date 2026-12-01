package runtimeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func runtimeBlueprintProfileConfig(key, name string) json.RawMessage {
	raw, err := json.Marshal(team.TeammateProfile{
		SchemaVersion: 1,
		ProfileKey:    key,
		Name:          name,
		RolePrompt:    "Work as a focused Team member.",
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func runtimeBlueprintConfig(key string) json.RawMessage {
	raw, err := json.Marshal(map[string]interface{}{
		"schema_version": 1,
		"blueprint_key":  "engineering-team",
		"name":           "Engineering Team",
		"goal_template":  "{{user_goal}}",
		"lead_profile_ref": map[string]interface{}{
			"profile_key": key,
			"version":     1,
		},
		"members": []interface{}{
			map[string]interface{}{
				"member_key":   "backend",
				"display_name": "Backend",
				"profile_ref":  map[string]interface{}{"profile_key": key, "version": 1},
				"capacity":     1,
				"enabled":      true,
			},
		},
		"limits": map[string]interface{}{
			"max_teammates":     1,
			"max_tasks":         10,
			"max_replan_cycles": 0,
		},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func runtimeBlueprintConfigWithWorkflow(profileKey, workflowKey string, workflowVersion int64) json.RawMessage {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(runtimeBlueprintConfig(profileKey), &object); err != nil {
		panic(err)
	}
	object["workflow_ref"], _ = json.Marshal(team.TeamBlueprintWorkflowReference{
		WorkflowKey: workflowKey,
		Version:     workflowVersion,
	})
	raw, err := json.Marshal(object)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestTeamBlueprintAPIValidatePublishAndReadVersion(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-blueprint.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	profile, err := store.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
		Config: runtimeBlueprintProfileConfig("engineering", "Engineering"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, team.TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: runtimeBlueprintConfig("engineering"),
	})
	require.NoError(t, err)

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice":       {UserID: "alice", WorkspaceID: "workspace-a"},
			"alice-other": {UserID: "alice", WorkspaceID: "workspace-b"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	do := func(method, path, key, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-API-Key", key)
		request.Header.Set("X-Request-ID", "blueprint-request")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	definitionPath := "/api/runtime/team-definitions/" + definition.ID
	validate := do(http.MethodPost, definitionPath+"/validate", "alice", `{}`)
	require.Equal(t, http.StatusOK, validate.Code, validate.Body.String())
	var validatePayload struct {
		Validation   team.TeamBlueprintValidationReport `json:"validation"`
		Capabilities map[string]string                  `json:"capabilities"`
		RequestID    string                             `json:"request_id"`
	}
	require.NoError(t, json.Unmarshal(validate.Body.Bytes(), &validatePayload))
	require.True(t, validatePayload.Validation.Valid)
	require.Equal(t, "supported", validatePayload.Capabilities["definition_create"])
	require.Equal(t, "supported", validatePayload.Capabilities["definition_update"])
	require.Equal(t, "supported", validatePayload.Capabilities["definition_archive"])
	require.Equal(t, "supported", validatePayload.Capabilities["definition_validate"])
	require.Equal(t, "supported", validatePayload.Capabilities["definition_publish"])
	require.Equal(t, "supported", validatePayload.Capabilities["definition_version_read"])
	require.Equal(t, "blueprint-request", validatePayload.RequestID)

	publish := do(http.MethodPost, definitionPath+"/publish", "alice", `{"expected_version":1}`)
	require.Equal(t, http.StatusOK, publish.Code, publish.Body.String())
	var publishPayload struct {
		Definition team.TeamDefinition        `json:"definition"`
		Revision   team.TeamDefinitionVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(publish.Body.Bytes(), &publishPayload))
	require.Equal(t, team.TeamDefinitionStatusPublished, publishPayload.Definition.Status)
	require.True(t, publishPayload.Revision.Published)
	require.Equal(t, int64(1), publishPayload.Revision.Version)

	version := do(http.MethodGet, definitionPath+"/versions/1", "alice", "")
	require.Equal(t, http.StatusOK, version.Code, version.Body.String())
	var versionPayload struct {
		Revision team.TeamDefinitionVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(version.Body.Bytes(), &versionPayload))
	require.Equal(t, publishPayload.Revision.ID, versionPayload.Revision.ID)
	require.Equal(t, "blueprint-request", version.Header().Get("X-Request-ID"))

	foreign := do(http.MethodGet, definitionPath+"/versions/1", "alice-other", "")
	require.Equal(t, http.StatusNotFound, foreign.Code)
}

func TestTeamBlueprintAPIPublishReturnsStructuredProfileError(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-blueprint-error.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	profile, err := store.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
		Config: runtimeBlueprintProfileConfig("engineering", "Engineering"),
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: runtimeBlueprintConfig(profile.ProfileKey),
	})
	require.NoError(t, err)

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled:      true,
		APIKeyScopes: map[string]UsageScope{"alice": {UserID: "alice", WorkspaceID: "workspace-a"}},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	request := httptest.NewRequest(http.MethodPost,
		"/api/runtime/team-definitions/"+definition.ID+"/publish",
		bytes.NewBufferString(`{"expected_version":1}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-API-Key", "alice")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	var payload struct {
		Code     string                      `json:"code"`
		Findings []team.TeamBlueprintFinding `json:"findings"`
		Error    struct {
			Code     string                      `json:"code"`
			Findings []team.TeamBlueprintFinding `json:"findings"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Equal(t, "TEAM_DEFINITION_PROFILE_VERSION_UNPUBLISHED", payload.Code)
	require.Equal(t, payload.Code, payload.Error.Code)
	require.NotEmpty(t, payload.Findings)
	require.Equal(t, "profile_version_unpublished", payload.Findings[0].Code)
}

func TestTeamBlueprintAPIWorkflowReferenceWarningPublishAndSnapshot(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-blueprint-workflow-api.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	profile, err := store.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
		Config: runtimeBlueprintProfileConfig("engineering", "Engineering"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, team.TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	workflow, err := store.CreateTeamWorkflow(ctx, team.TeamWorkflowCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
		Config: runtimeWorkflowConfig("feature-delivery", "Feature Delivery"),
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: runtimeBlueprintConfigWithWorkflow("engineering", workflow.WorkflowKey, 1),
	})
	require.NoError(t, err)

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled:      true,
		APIKeyScopes: map[string]UsageScope{"alice": {UserID: "alice", WorkspaceID: "workspace-a"}},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-API-Key", "alice")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	definitionPath := "/api/runtime/team-definitions/" + definition.ID
	validateDraft := do(http.MethodPost, definitionPath+"/validate", `{}`)
	require.Equal(t, http.StatusOK, validateDraft.Code, validateDraft.Body.String())
	var draftPayload struct {
		Validation team.TeamBlueprintValidationReport `json:"validation"`
	}
	require.NoError(t, json.Unmarshal(validateDraft.Body.Bytes(), &draftPayload))
	require.True(t, draftPayload.Validation.Valid)
	require.NotEmpty(t, draftPayload.Validation.Findings)
	require.Equal(t, "workflow_ref.version", draftPayload.Validation.Findings[0].Path)
	require.Equal(t, "workflow_version_unpublished", draftPayload.Validation.Findings[0].Code)
	require.Equal(t, "warning", draftPayload.Validation.Findings[0].Severity)

	publishBlocked := do(http.MethodPost, definitionPath+"/publish", `{"expected_version":1}`)
	require.Equal(t, http.StatusConflict, publishBlocked.Code, publishBlocked.Body.String())
	require.Contains(t, publishBlocked.Body.String(), "TEAM_DEFINITION_WORKFLOW_VERSION_UNPUBLISHED")

	_, err = store.PublishTeamWorkflow(ctx, team.TeamWorkflowPublishRequest{
		ID: workflow.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	validatePublished := do(http.MethodPost, definitionPath+"/validate", `{}`)
	require.Equal(t, http.StatusOK, validatePublished.Code, validatePublished.Body.String())
	var publishedValidation struct {
		Validation team.TeamBlueprintValidationReport `json:"validation"`
	}
	require.NoError(t, json.Unmarshal(validatePublished.Body.Bytes(), &publishedValidation))
	require.True(t, publishedValidation.Validation.Valid)
	require.Empty(t, publishedValidation.Validation.Findings)

	published := do(http.MethodPost, definitionPath+"/publish", `{"expected_version":1}`)
	require.Equal(t, http.StatusOK, published.Code, published.Body.String())
	var publishPayload struct {
		Revision team.TeamDefinitionVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(published.Body.Bytes(), &publishPayload))
	require.NotNil(t, publishPayload.Revision.ResolvedWorkflow)
	require.Equal(t, workflow.ID, publishPayload.Revision.ResolvedWorkflow.WorkflowID)
	require.Equal(t, int64(1), publishPayload.Revision.ResolvedWorkflow.Version)
	require.NotEmpty(t, publishPayload.Revision.ResolvedWorkflow.VersionID)
	require.NotEmpty(t, publishPayload.Revision.ResolvedWorkflow.ContentHash)
	workflowSnapshot := append(json.RawMessage(nil), publishPayload.Revision.ResolvedWorkflow.Config...)

	updatedWorkflowConfig := runtimeWorkflowConfig("feature-delivery", "Feature Delivery v2")
	updatedWorkflow, err := store.UpdateTeamWorkflow(ctx, team.TeamWorkflowUpdateRequest{
		ID: workflow.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, CreatedBy: "alice", Config: updatedWorkflowConfig,
	})
	require.NoError(t, err)
	_, err = store.PublishTeamWorkflow(ctx, team.TeamWorkflowPublishRequest{
		ID: workflow.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: updatedWorkflow.LatestVersion, Version: updatedWorkflow.LatestVersion,
	})
	require.NoError(t, err)

	versionRead := do(http.MethodGet, definitionPath+"/versions/1", ``)
	require.Equal(t, http.StatusOK, versionRead.Code, versionRead.Body.String())
	var versionPayload struct {
		Revision team.TeamDefinitionVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(versionRead.Body.Bytes(), &versionPayload))
	require.NotNil(t, versionPayload.Revision.ResolvedWorkflow)
	require.Equal(t, int64(1), versionPayload.Revision.ResolvedWorkflow.Version)
	require.Equal(t, workflowSnapshot, versionPayload.Revision.ResolvedWorkflow.Config)
}
