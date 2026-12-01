package runtimeapi

import (
	"bytes"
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

func runtimeWorkflowConfig(key, name string) json.RawMessage {
	raw, err := json.Marshal(team.TeamWorkflowConfig{
		SchemaVersion: team.TeamWorkflowSchemaVersion,
		WorkflowKey:   key,
		Name:          name,
		Description:   "A bounded workflow for API tests",
		Phases: []team.TeamWorkflowPhase{{
			PhaseKey: "build",
			Name:     "Build",
			TaskTemplates: []team.TeamWorkflowTaskTemplate{{
				TaskKey:      "implement",
				Role:         "backend",
				GoalTemplate: "Implement the approved scope",
				Deliverables: []string{"code"},
				Required:     true,
			}},
		}},
		Limits: team.TeamWorkflowLimits{
			MaxFixCycles:    1,
			MaxDynamicTasks: 2,
		},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func runtimeWorkflowRequest(config json.RawMessage) string {
	return `{"config":` + string(config) + `}`
}

func TestTeamWorkflowRegistryAPIIdentityScopeAndLifecycle(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-workflow-api.db"),
	})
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

	config := runtimeWorkflowConfig("feature-delivery", "Feature Delivery")
	unauthenticated := doRequest(http.MethodGet, "/api/runtime/team-workflows", "", "")
	require.Equal(t, http.StatusUnauthorized, unauthenticated.Code, unauthenticated.Body.String())
	require.Contains(t, unauthenticated.Body.String(), "TEAM_PRODUCT_UNAUTHENTICATED")

	forged := doRequest(http.MethodPost, "/api/runtime/team-workflows", "alice-workspace-a",
		`{"config":{"schema_version":1},"owner_id":"bob","workspace_id":"workspace-b"}`)
	require.Equal(t, http.StatusBadRequest, forged.Code, forged.Body.String())
	require.Contains(t, forged.Body.String(), "TEAM_PRODUCT_INVALID")

	created := doRequest(http.MethodPost, "/api/runtime/team-workflows?owner_id=bob&workspace_id=workspace-b",
		"alice-workspace-a", runtimeWorkflowRequest(config))
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createdPayload struct {
		Workflow     team.TeamWorkflow        `json:"workflow"`
		Version      team.TeamWorkflowVersion `json:"version"`
		Capabilities map[string]string        `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createdPayload))
	require.Equal(t, "alice", createdPayload.Workflow.OwnerID)
	require.Equal(t, "workspace-a", createdPayload.Workflow.WorkspaceID)
	require.Equal(t, team.TeamWorkflowStatusDraft, createdPayload.Workflow.Status)
	require.Equal(t, int64(1), createdPayload.Workflow.LatestVersion)
	require.Equal(t, int64(1), createdPayload.Version.Version)
	require.Equal(t, "supported", createdPayload.Capabilities["workflow_create"])
	require.Equal(t, "unsupported", createdPayload.Capabilities["planner_compile"])
	require.Equal(t, "unsupported", createdPayload.Capabilities["gate_runtime"])
	workflowID := createdPayload.Workflow.ID
	workflowPath := "/api/runtime/team-workflows/" + workflowID

	duplicate := doRequest(http.MethodPost, "/api/runtime/team-workflows", "alice-workspace-a",
		runtimeWorkflowRequest(config))
	require.Equal(t, http.StatusConflict, duplicate.Code, duplicate.Body.String())
	require.Contains(t, duplicate.Body.String(), "TEAM_WORKFLOW_KEY_CONFLICT")

	bobCreated := doRequest(http.MethodPost, "/api/runtime/team-workflows", "bob-workspace-a",
		runtimeWorkflowRequest(config))
	require.Equal(t, http.StatusCreated, bobCreated.Code, bobCreated.Body.String())

	listAlice := doRequest(http.MethodGet,
		"/api/runtime/team-workflows?owner_id=bob&workspace_id=workspace-b", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, listAlice.Code, listAlice.Body.String())
	var listAlicePayload struct {
		Workflows    []team.TeamWorkflow `json:"workflows"`
		Count        int                 `json:"count"`
		Capabilities map[string]string   `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(listAlice.Body.Bytes(), &listAlicePayload))
	require.Equal(t, 1, listAlicePayload.Count)
	require.Equal(t, workflowID, listAlicePayload.Workflows[0].ID)
	require.Equal(t, "supported", listAlicePayload.Capabilities["workflow_create"])
	require.Equal(t, "supported", listAlicePayload.Capabilities["workflow_update"])
	require.Equal(t, "supported", listAlicePayload.Capabilities["workflow_publish"])
	require.Equal(t, "supported", listAlicePayload.Capabilities["workflow_archive"])
	require.Equal(t, "supported", listAlicePayload.Capabilities["workflow_clone"])

	details := doRequest(http.MethodGet, workflowPath, "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, details.Code, details.Body.String())
	var detailsPayload struct {
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(details.Body.Bytes(), &detailsPayload))
	require.Equal(t, "supported", detailsPayload.Capabilities["workflow_create"])
	require.Equal(t, "supported", detailsPayload.Capabilities["workflow_update"])
	require.Equal(t, "supported", detailsPayload.Capabilities["workflow_publish"])
	require.Equal(t, "supported", detailsPayload.Capabilities["workflow_archive"])
	require.Equal(t, "supported", detailsPayload.Capabilities["workflow_clone"])

	foreignGet := doRequest(http.MethodGet, workflowPath, "alice-workspace-b", "")
	require.Equal(t, http.StatusNotFound, foreignGet.Code, foreignGet.Body.String())
	require.Contains(t, foreignGet.Body.String(), "TEAM_WORKFLOW_NOT_FOUND")
	foreignVersions := doRequest(http.MethodGet, workflowPath+"/versions", "bob-workspace-a", "")
	require.Equal(t, http.StatusNotFound, foreignVersions.Code, foreignVersions.Body.String())

	unknownRequestField := doRequest(http.MethodPost, "/api/runtime/team-workflows", "alice-workspace-a",
		`{"config":{},"unexpected":true}`)
	require.Equal(t, http.StatusBadRequest, unknownRequestField.Code, unknownRequestField.Body.String())
	require.Contains(t, unknownRequestField.Body.String(), "TEAM_PRODUCT_INVALID")

	invalidConfig := doRequest(http.MethodPost, "/api/runtime/team-workflows", "alice-workspace-a",
		`{"config":{"schema_version":1,"workflow_key":"invalid","name":"Invalid","phases":[],"limits":{"max_fix_cycles":0,"max_dynamic_tasks":0},"unexpected":true}}`)
	require.Equal(t, http.StatusBadRequest, invalidConfig.Code, invalidConfig.Body.String())
	require.Contains(t, invalidConfig.Body.String(), "TEAM_WORKFLOW_INVALID")
	require.Contains(t, invalidConfig.Body.String(), "findings")

	conflict := doRequest(http.MethodPatch, workflowPath, "alice-workspace-a",
		`{"expected_version":9,"config":{"schema_version":1,"workflow_key":"feature-delivery","name":"Feature Delivery v2","phases":[{"phase_key":"build","name":"Build","task_templates":[{"task_key":"implement","role":"backend","goal_template":"Implement","deliverables":["code"],"required":true}]}],"limits":{"max_fix_cycles":1,"max_dynamic_tasks":2}}}`)
	require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
	require.Contains(t, conflict.Body.String(), "TEAM_WORKFLOW_VERSION_CONFLICT")

	updated := doRequest(http.MethodPut, workflowPath, "alice-workspace-a",
		runtimeWorkflowRequest(runtimeWorkflowConfig("feature-delivery", "Feature Delivery v2")))
	// The update request also needs the compare-and-swap field; send the same
	// canonical body with its expected version in a second request below.
	require.Equal(t, http.StatusBadRequest, updated.Code, updated.Body.String())

	updateBody := `{"expected_version":1,"config":{"schema_version":1,"workflow_key":"feature-delivery","name":"Feature Delivery v2","description":"Updated","phases":[{"phase_key":"build","name":"Build","task_templates":[{"task_key":"implement","role":"backend","goal_template":"Implement","deliverables":["code"],"required":true}]}],"limits":{"max_fix_cycles":1,"max_dynamic_tasks":2}}}`
	updated = doRequest(http.MethodPatch, workflowPath, "alice-workspace-a", updateBody)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	var updatedPayload struct {
		Workflow team.TeamWorkflow        `json:"workflow"`
		Version  team.TeamWorkflowVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(updated.Body.Bytes(), &updatedPayload))
	require.Equal(t, int64(2), updatedPayload.Workflow.LatestVersion)
	require.Equal(t, int64(2), updatedPayload.Version.Version)

	versions := doRequest(http.MethodGet, workflowPath+"/versions?owner_id=bob&workspace_id=workspace-b",
		"alice-workspace-a", "")
	require.Equal(t, http.StatusOK, versions.Code, versions.Body.String())
	var versionsPayload struct {
		Versions []team.TeamWorkflowVersion `json:"versions"`
		Count    int                        `json:"count"`
	}
	require.NoError(t, json.Unmarshal(versions.Body.Bytes(), &versionsPayload))
	require.Equal(t, 2, versionsPayload.Count)
	require.Equal(t, int64(2), versionsPayload.Versions[0].Version)
	require.Equal(t, int64(1), versionsPayload.Versions[1].Version)

	versionRead := doRequest(http.MethodGet, workflowPath+"/versions/1", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, versionRead.Code, versionRead.Body.String())
	var versionPayload struct {
		Version team.TeamWorkflowVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(versionRead.Body.Bytes(), &versionPayload))
	require.Equal(t, int64(1), versionPayload.Version.Version)

	published := doRequest(http.MethodPost, workflowPath+"/publish", "alice-workspace-a",
		`{"expected_version":2}`)
	require.Equal(t, http.StatusOK, published.Code, published.Body.String())
	var publishedPayload struct {
		Workflow team.TeamWorkflow        `json:"workflow"`
		Version  team.TeamWorkflowVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(published.Body.Bytes(), &publishedPayload))
	require.Equal(t, team.TeamWorkflowStatusPublished, publishedPayload.Workflow.Status)
	require.Equal(t, int64(2), publishedPayload.Workflow.PublishedVersion)
	require.True(t, publishedPayload.Version.Published)

	clone := doRequest(http.MethodPost, workflowPath+"/clone", "alice-workspace-a",
		`{"workflow_key":"feature-delivery-copy","name":"Feature Delivery Copy","source_version":2}`)
	require.Equal(t, http.StatusCreated, clone.Code, clone.Body.String())
	var clonePayload struct {
		Workflow team.TeamWorkflow        `json:"workflow"`
		Version  team.TeamWorkflowVersion `json:"version"`
	}
	require.NoError(t, json.Unmarshal(clone.Body.Bytes(), &clonePayload))
	require.Equal(t, "feature-delivery-copy", clonePayload.Workflow.WorkflowKey)
	require.Equal(t, "Feature Delivery Copy", clonePayload.Workflow.Name)
	require.Equal(t, int64(1), clonePayload.Version.Version)
	cloneID := clonePayload.Workflow.ID

	foreignArchive := doRequest(http.MethodPost, workflowPath+"/archive", "bob-workspace-a", "")
	require.Equal(t, http.StatusNotFound, foreignArchive.Code, foreignArchive.Body.String())
	archived := doRequest(http.MethodPost, workflowPath+"/archive", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, archived.Code, archived.Body.String())
	require.Contains(t, archived.Body.String(), `"archived":true`)

	archivedUpdate := doRequest(http.MethodPatch, workflowPath, "alice-workspace-a", updateBody)
	require.Equal(t, http.StatusConflict, archivedUpdate.Code, archivedUpdate.Body.String())
	require.Contains(t, archivedUpdate.Body.String(), "TEAM_WORKFLOW_ARCHIVED")

	defaultList := doRequest(http.MethodGet, "/api/runtime/team-workflows", "alice-workspace-a", "")
	require.Equal(t, http.StatusOK, defaultList.Code, defaultList.Body.String())
	var defaultListPayload struct {
		Workflows []team.TeamWorkflow `json:"workflows"`
	}
	require.NoError(t, json.Unmarshal(defaultList.Body.Bytes(), &defaultListPayload))
	require.Len(t, defaultListPayload.Workflows, 1)
	require.Equal(t, cloneID, defaultListPayload.Workflows[0].ID)

	archivedList := doRequest(http.MethodGet, "/api/runtime/team-workflows?status=archived",
		"alice-workspace-a", "")
	require.Equal(t, http.StatusOK, archivedList.Code, archivedList.Body.String())
	var archivedListPayload struct {
		Workflows []team.TeamWorkflow `json:"workflows"`
	}
	require.NoError(t, json.Unmarshal(archivedList.Body.Bytes(), &archivedListPayload))
	require.Len(t, archivedListPayload.Workflows, 1)
	require.Equal(t, workflowID, archivedListPayload.Workflows[0].ID)
}
