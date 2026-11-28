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

func TestTeamPlanRegistryAPICompileReadAndScope(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-plan-api.db"),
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
	_, err = store.PublishTeamWorkflow(ctx, team.TeamWorkflowPublishRequest{
		ID: workflow.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: runtimeBlueprintConfigWithWorkflow("engineering", "feature-delivery", 1),
	})
	require.NoError(t, err)
	_, blueprintRevision, err := store.PublishTeamDefinition(ctx, team.TeamDefinitionBlueprintRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "alice",
	})
	require.NoError(t, err)

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice":                 {UserID: "alice", WorkspaceID: "workspace-a"},
			"alice-other-workspace": {UserID: "alice", WorkspaceID: "workspace-b"},
			"bob":                   {UserID: "bob", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	doRequest := func(method, path, apiKey, idempotencyKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			request.Header.Set("X-API-Key", apiKey)
		}
		if idempotencyKey != "" {
			request.Header.Set("Idempotency-Key", idempotencyKey)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	unauthenticated := doRequest(http.MethodGet, "/api/runtime/team-plans", "", "", "")
	require.Equal(t, http.StatusUnauthorized, unauthenticated.Code, unauthenticated.Body.String())

	compileBody := `{"blueprint_id":"` + definition.ID + `","blueprint_version":1,"goal":"Ship the API plan"}`
	missingIdempotency := doRequest(http.MethodPost, "/api/runtime/team-plans", "alice", "", compileBody)
	require.Equal(t, http.StatusBadRequest, missingIdempotency.Code, missingIdempotency.Body.String())
	require.Contains(t, missingIdempotency.Body.String(), "Idempotency-Key")

	created := doRequest(http.MethodPost, "/api/runtime/team-plans", "alice", "plan-api-1", compileBody)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createdPayload struct {
		Plan         team.TeamPlan         `json:"plan"`
		Revision     team.TeamPlanRevision `json:"revision"`
		Capabilities map[string]string     `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createdPayload))
	require.Equal(t, "alice", createdPayload.Plan.OwnerID)
	require.Equal(t, "workspace-a", createdPayload.Plan.WorkspaceID)
	require.Equal(t, definition.ID, createdPayload.Plan.BlueprintDefinitionID)
	require.Equal(t, int64(1), createdPayload.Plan.LatestRevision)
	require.Equal(t, createdPayload.Plan.ID, createdPayload.Revision.PlanID)
	require.Equal(t, int64(1), createdPayload.Revision.Revision)
	require.True(t, createdPayload.Revision.Compiled)
	require.Equal(t, blueprintRevision.ID, createdPayload.Revision.BlueprintRevisionID)
	require.Equal(t, "supported", createdPayload.Capabilities["plan_compile"])
	require.Equal(t, "supported", createdPayload.Capabilities["plan_run_binding"])
	require.Equal(t, "unsupported", createdPayload.Capabilities["gate_runtime"])
	planID := createdPayload.Plan.ID

	runDraft := doRequest(http.MethodPost, "/api/runtime/team-runs", "alice", "run-from-plan-api-1",
		`{"plan_id":"`+planID+`","plan_revision":1,"goal":"Ship the API plan","config":{"members":[{"id":"backend","name":"Backend","session_id":"backend-session","state":"idle"}]}}`)
	require.Equal(t, http.StatusCreated, runDraft.Code, runDraft.Body.String())
	var runPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(runDraft.Body.Bytes(), &runPayload))
	require.Equal(t, planID, runPayload.Run.PlanID)
	require.Equal(t, int64(1), runPayload.Run.PlanRevision)
	require.Equal(t, createdPayload.Revision.ID, runPayload.Run.PlanRevisionID)
	require.Equal(t, createdPayload.Revision.ContentHash, runPayload.Run.PlanContentHash)

	replayed := doRequest(http.MethodPost, "/api/runtime/team-plans", "alice", "plan-api-1", compileBody)
	require.Equal(t, http.StatusCreated, replayed.Code, replayed.Body.String())
	var replayPayload struct {
		Plan     team.TeamPlan         `json:"plan"`
		Revision team.TeamPlanRevision `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(replayed.Body.Bytes(), &replayPayload))
	require.Equal(t, planID, replayPayload.Plan.ID)
	require.Equal(t, createdPayload.Revision.ID, replayPayload.Revision.ID)

	idempotencyConflict := doRequest(
		http.MethodPost, "/api/runtime/team-plans", "alice", "plan-api-1",
		`{"blueprint_id":"`+definition.ID+`","blueprint_version":1,"goal":"Different goal"}`,
	)
	require.Equal(t, http.StatusConflict, idempotencyConflict.Code, idempotencyConflict.Body.String())
	require.Contains(t, idempotencyConflict.Body.String(), "TEAM_PLAN_IDEMPOTENCY_CONFLICT")

	getPath := "/api/runtime/team-plans/" + planID
	get := doRequest(http.MethodGet, getPath, "alice", "", "")
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	var getPayload struct {
		Plan     team.TeamPlan         `json:"plan"`
		Revision team.TeamPlanRevision `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(get.Body.Bytes(), &getPayload))
	require.Equal(t, planID, getPayload.Plan.ID)
	require.Equal(t, int64(1), getPayload.Revision.Revision)

	list := doRequest(http.MethodGet, "/api/runtime/team-plans?owner_id=bob&workspace_id=workspace-b", "alice", "", "")
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	var listPayload struct {
		Plans []team.TeamPlan `json:"plans"`
		Count int             `json:"count"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &listPayload))
	require.Equal(t, 1, listPayload.Count)
	require.Equal(t, planID, listPayload.Plans[0].ID)

	revisions := doRequest(http.MethodGet, getPath+"/revisions", "alice", "", "")
	require.Equal(t, http.StatusOK, revisions.Code, revisions.Body.String())
	var revisionsPayload struct {
		PlanID    string                  `json:"plan_id"`
		Revisions []team.TeamPlanRevision `json:"revisions"`
		Count     int                     `json:"count"`
	}
	require.NoError(t, json.Unmarshal(revisions.Body.Bytes(), &revisionsPayload))
	require.Equal(t, planID, revisionsPayload.PlanID)
	require.Equal(t, 1, revisionsPayload.Count)
	require.Equal(t, int64(1), revisionsPayload.Revisions[0].Revision)

	revisionRead := doRequest(http.MethodGet, getPath+"/revisions/1", "alice", "", "")
	require.Equal(t, http.StatusOK, revisionRead.Code, revisionRead.Body.String())
	var revisionPayload struct {
		Revision team.TeamPlanRevision `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(revisionRead.Body.Bytes(), &revisionPayload))
	require.Equal(t, createdPayload.Revision.ID, revisionPayload.Revision.ID)

	appendBody := `{"blueprint_id":"` + definition.ID + `","blueprint_version":1,"plan_id":"` +
		planID + `","expected_revision":1,"goal":"Ship the second API plan"}`
	appended := doRequest(http.MethodPost, "/api/runtime/team-plans", "alice", "plan-api-2", appendBody)
	require.Equal(t, http.StatusCreated, appended.Code, appended.Body.String())
	var appendedPayload struct {
		Plan     team.TeamPlan         `json:"plan"`
		Revision team.TeamPlanRevision `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(appended.Body.Bytes(), &appendedPayload))
	require.Equal(t, planID, appendedPayload.Plan.ID)
	require.Equal(t, int64(2), appendedPayload.Plan.LatestRevision)
	require.Equal(t, int64(2), appendedPayload.Revision.Revision)

	staleAppend := doRequest(http.MethodPost, "/api/runtime/team-plans", "alice", "plan-api-stale",
		appendBody)
	require.Equal(t, http.StatusConflict, staleAppend.Code, staleAppend.Body.String())
	require.Contains(t, staleAppend.Body.String(), "TEAM_PLAN_VERSION_CONFLICT")

	allRevisions := doRequest(http.MethodGet, getPath+"/revisions", "alice", "", "")
	require.Equal(t, http.StatusOK, allRevisions.Code, allRevisions.Body.String())
	require.Contains(t, allRevisions.Body.String(), `"revision":2`)
	require.Contains(t, allRevisions.Body.String(), `"revision":1`)

	foreignGet := doRequest(http.MethodGet, getPath, "alice-other-workspace", "", "")
	require.Equal(t, http.StatusNotFound, foreignGet.Code, foreignGet.Body.String())
	require.Contains(t, foreignGet.Body.String(), "TEAM_PLAN_NOT_FOUND")
	foreignRevision := doRequest(http.MethodGet, getPath+"/revisions/1", "bob", "", "")
	require.Equal(t, http.StatusNotFound, foreignRevision.Code, foreignRevision.Body.String())

	unknownField := doRequest(http.MethodPost, "/api/runtime/team-plans", "alice", "plan-api-invalid",
		`{"blueprint_id":"`+definition.ID+`","blueprint_version":1,"goal":"bad","unexpected":true}`)
	require.Equal(t, http.StatusBadRequest, unknownField.Code, unknownField.Body.String())

	invalidRevision := doRequest(http.MethodGet, getPath+"/revisions/0", "alice", "", "")
	require.Equal(t, http.StatusBadRequest, invalidRevision.Code, invalidRevision.Body.String())

	missingBlueprint := doRequest(http.MethodPost, "/api/runtime/team-plans", "alice", "plan-api-missing",
		`{"blueprint_id":"missing-blueprint","blueprint_version":1,"goal":"bad"}`)
	require.Equal(t, http.StatusNotFound, missingBlueprint.Code, missingBlueprint.Body.String())
	require.Contains(t, missingBlueprint.Body.String(), "TEAM_PLAN_BLUEPRINT_NOT_FOUND")
}
