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
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func runtimeEmbeddedRole(name string) agentdef.RoleSpec {
	return agentdef.RoleSpec{
		SchemaVersion: agentdef.RoleSpecSchemaVersion,
		Name:          name,
		RolePrompt:    "Work as a focused Team member.",
	}
}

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

func runtimeTemplateConfig() json.RawMessage {
	raw, err := json.Marshal(map[string]interface{}{
		"schema_version": 1,
		"template_key":   "engineering-team",
		"name":           "Engineering Team",
		"goal_template":  "{{user_goal}}",
		"lead":           runtimeEmbeddedRole("Engineering Lead"),
		"members": []interface{}{
			map[string]interface{}{
				"member_key":   "backend",
				"display_name": "Backend",
				"role":         runtimeEmbeddedRole("Backend Engineer"),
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

func runtimeTemplateConfigWithWorkflowConfig(workflow team.TeamWorkflowConfig) json.RawMessage {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(runtimeTemplateConfig(), &object); err != nil {
		panic(err)
	}
	object["workflow"], _ = json.Marshal(workflow)
	raw, err := json.Marshal(object)
	if err != nil {
		panic(err)
	}
	return raw
}

func runtimeTemplateConfigWithWorkflow(workflowKey string) json.RawMessage {
	var workflow team.TeamWorkflowConfig
	if err := json.Unmarshal(runtimeWorkflowConfig(workflowKey, workflowKey), &workflow); err != nil {
		panic(err)
	}
	return runtimeTemplateConfigWithWorkflowConfig(workflow)
}

func TestTeamTemplateConfigAPIValidatePublishAndReadVersion(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-blueprint.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: runtimeTemplateConfig(),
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

	definitionPath := "/api/runtime/team-templates/" + definition.ID
	validate := do(http.MethodPost, definitionPath+"/validate", "alice", `{}`)
	require.Equal(t, http.StatusOK, validate.Code, validate.Body.String())
	var validatePayload struct {
		Validation   team.TeamTemplateValidationReport `json:"validation"`
		Capabilities map[string]string                 `json:"capabilities"`
		RequestID    string                            `json:"request_id"`
	}
	require.NoError(t, json.Unmarshal(validate.Body.Bytes(), &validatePayload))
	require.True(t, validatePayload.Validation.Valid)
	require.Equal(t, "supported", validatePayload.Capabilities["template_create"])
	require.Equal(t, "supported", validatePayload.Capabilities["template_update"])
	require.Equal(t, "supported", validatePayload.Capabilities["template_archive"])
	require.Equal(t, "supported", validatePayload.Capabilities["template_validate"])
	require.Equal(t, "supported", validatePayload.Capabilities["template_publish"])
	require.Equal(t, "supported", validatePayload.Capabilities["template_version_read"])
	require.Equal(t, "blueprint-request", validatePayload.RequestID)

	publish := do(http.MethodPost, definitionPath+"/publish", "alice", `{"expected_version":1}`)
	require.Equal(t, http.StatusOK, publish.Code, publish.Body.String())
	var publishPayload struct {
		Template team.TeamTemplate        `json:"template"`
		Revision team.TeamTemplateVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(publish.Body.Bytes(), &publishPayload))
	require.Equal(t, team.TeamTemplateStatusPublished, publishPayload.Template.Status)
	require.True(t, publishPayload.Revision.Published)
	require.Equal(t, int64(1), publishPayload.Revision.Version)

	version := do(http.MethodGet, definitionPath+"/versions/1", "alice", "")
	require.Equal(t, http.StatusOK, version.Code, version.Body.String())
	var versionPayload struct {
		Revision team.TeamTemplateVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(version.Body.Bytes(), &versionPayload))
	require.Equal(t, publishPayload.Revision.ID, versionPayload.Revision.ID)
	require.Equal(t, "blueprint-request", version.Header().Get("X-Request-ID"))

	foreign := do(http.MethodGet, definitionPath+"/versions/1", "alice-other", "")
	require.Equal(t, http.StatusNotFound, foreign.Code)
}

func TestTeamTemplateConfigAPIPublishReturnsStructuredRoleValidationError(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-blueprint-error.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var blueprint map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(runtimeTemplateConfig(), &blueprint))
	blueprint["lead"] = json.RawMessage(`{"schema_version":1,"name":""}`)
	invalidConfig, err := json.Marshal(blueprint)
	require.NoError(t, err)
	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: invalidConfig,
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
		"/api/runtime/team-templates/"+definition.ID+"/publish",
		bytes.NewBufferString(`{"expected_version":1}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-API-Key", "alice")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	var payload struct {
		Code     string                     `json:"code"`
		Findings []team.TeamTemplateFinding `json:"findings"`
		Error    struct {
			Code     string                     `json:"code"`
			Findings []team.TeamTemplateFinding `json:"findings"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Equal(t, "TEAM_TEMPLATE_INVALID", payload.Code)
	require.Equal(t, payload.Code, payload.Error.Code)
	require.NotEmpty(t, payload.Findings)
	require.Equal(t, "lead.name", payload.Findings[0].Path)
}

func TestTeamTemplateConfigAPIEmbeddedWorkflowPublishAndSnapshot(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-blueprint-workflow-api.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: runtimeTemplateConfigWithWorkflow("feature-delivery"),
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

	definitionPath := "/api/runtime/team-templates/" + definition.ID
	validateDraft := do(http.MethodPost, definitionPath+"/validate", `{}`)
	require.Equal(t, http.StatusOK, validateDraft.Code, validateDraft.Body.String())
	var draftPayload struct {
		Validation team.TeamTemplateValidationReport `json:"validation"`
	}
	require.NoError(t, json.Unmarshal(validateDraft.Body.Bytes(), &draftPayload))
	require.True(t, draftPayload.Validation.Valid)
	require.Empty(t, draftPayload.Validation.Findings)

	published := do(http.MethodPost, definitionPath+"/publish", `{"expected_version":1}`)
	require.Equal(t, http.StatusOK, published.Code, published.Body.String())
	var publishPayload struct {
		Revision team.TeamTemplateVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(published.Body.Bytes(), &publishPayload))
	var publishedBlueprint team.TeamTemplateConfig
	require.NoError(t, json.Unmarshal(publishPayload.Revision.Config, &publishedBlueprint))
	require.NotNil(t, publishedBlueprint.Workflow)
	require.Equal(t, "feature-delivery", publishedBlueprint.Workflow.WorkflowKey)
	require.Equal(t, "feature-delivery", publishedBlueprint.Workflow.Name)
	workflowSnapshot, err := json.Marshal(publishedBlueprint.Workflow)
	require.NoError(t, err)

	var updatedWorkflow team.TeamWorkflowConfig
	require.NoError(t, json.Unmarshal(runtimeWorkflowConfig("feature-delivery", "Feature Delivery v2"), &updatedWorkflow))
	updated, err := store.UpdateTeamTemplate(ctx, team.TeamTemplateUpdateRequest{
		ID: definition.ID, OwnerID: "alice", ExpectedVersion: definition.Version,
		Name: "Engineering", Config: runtimeTemplateConfigWithWorkflowConfig(updatedWorkflow),
	})
	require.NoError(t, err)
	require.Equal(t, definition.Version+1, updated.Version)

	versionRead := do(http.MethodGet, definitionPath+"/versions/1", ``)
	require.Equal(t, http.StatusOK, versionRead.Code, versionRead.Body.String())
	var versionPayload struct {
		Revision team.TeamTemplateVersion `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(versionRead.Body.Bytes(), &versionPayload))
	var readBlueprint team.TeamTemplateConfig
	require.NoError(t, json.Unmarshal(versionPayload.Revision.Config, &readBlueprint))
	require.NotNil(t, readBlueprint.Workflow)
	readWorkflowSnapshot, err := json.Marshal(readBlueprint.Workflow)
	require.NoError(t, err)
	require.JSONEq(t, string(workflowSnapshot), string(readWorkflowSnapshot))
}
