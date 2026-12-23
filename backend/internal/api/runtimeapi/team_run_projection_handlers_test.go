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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestTeamRunProjectionAPIReadsDraftAndStartedRuns(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-run-projection.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-workspace-a": {UserID: "alice", WorkspaceID: "workspace-a"},
			"bob-workspace-a":   {UserID: "bob", WorkspaceID: "workspace-a"},
			"alice-workspace-b": {UserID: "alice", WorkspaceID: "workspace-b"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	doRequest := func(path, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			request.Header.Set("X-API-Key", key)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	created := httptest.NewRequest(http.MethodPost, "/api/runtime/team-runs", bytes.NewBufferString(`{
		"goal":"project a run",
		"config":{
			"strategy":"guided",
			"lead_session_id":"session-lead",
			"members":[
				{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"},
				{"id":"worker","name":"Worker","session_id":"session-worker","state":"idle"}
			],
			"tasks":[
				{"id":"task-1","title":"Inspect","goal":"inspect the repo","assignee":"lead"},
				{"id":"task-2","title":"Report","goal":"report findings","assignee":"worker"}
			],
			"dependencies":[{"task":"task-2","depends_on":"task-1"}]
		}
	}`))
	created.Header.Set("Content-Type", "application/json")
	created.Header.Set("X-API-Key", "alice-workspace-a")
	created.Header.Set("Idempotency-Key", "projection-draft")
	createdRecorder := httptest.NewRecorder()
	router.ServeHTTP(createdRecorder, created)
	require.Equal(t, http.StatusCreated, createdRecorder.Code, createdRecorder.Body.String())
	var createPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(createdRecorder.Body.Bytes(), &createPayload))
	runID := createPayload.Run.ID
	require.NotEmpty(t, runID)
	assert.Empty(t, createPayload.Run.SourceSessionID, "an HTTP draft cannot claim a source session")

	// A draft Run has no execution state yet: the endpoints answer with an
	// explicit empty list instead of synthesizing tasks or workers.
	draftTasks := doRequest("/api/runtime/team-runs/"+runID+"/tasks", "alice-workspace-a")
	require.Equal(t, http.StatusOK, draftTasks.Code, draftTasks.Body.String())
	assert.NotContains(t, draftTasks.Body.String(), "legacy_team_id")
	var draftTaskPayload struct {
		RunID        string            `json:"run_id"`
		Tasks        []team.Task       `json:"tasks"`
		Count        int               `json:"count"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(draftTasks.Body.Bytes(), &draftTaskPayload))
	assert.Equal(t, runID, draftTaskPayload.RunID)
	assert.Empty(t, draftTaskPayload.Tasks)
	assert.Zero(t, draftTaskPayload.Count)
	assert.Equal(t, "supported", draftTaskPayload.Capabilities["run_tasks_read"])

	draftWorkers := doRequest("/api/runtime/team-runs/"+runID+"/workers", "alice-workspace-a")
	require.Equal(t, http.StatusOK, draftWorkers.Code, draftWorkers.Body.String())
	assert.NotContains(t, draftWorkers.Body.String(), "legacy_team_id")
	var draftWorkerPayload struct {
		Workers      []team.RunWorker  `json:"workers"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(draftWorkers.Body.Bytes(), &draftWorkerPayload))
	assert.Empty(t, draftWorkerPayload.Workers)
	assert.Equal(t, "supported", draftWorkerPayload.Capabilities["run_workers_read"])

	started, err := store.StartTeamRun(context.Background(), team.TeamRunStartRequest{
		OwnerID:         "alice",
		WorkspaceID:     "workspace-a",
		RunID:           runID,
		ExpectedVersion: createPayload.Run.Version,
		IdempotencyKey:  "projection-start",
		RequestID:       "projection-start-request",
	})
	require.NoError(t, err)
	require.Equal(t, runID, started.ID)

	startedTasks := doRequest("/api/runtime/team-runs/"+runID+"/tasks", "alice-workspace-a")
	require.Equal(t, http.StatusOK, startedTasks.Code, startedTasks.Body.String())
	assert.NotContains(t, startedTasks.Body.String(), "legacy_team_id")
	assert.NotContains(t, startedTasks.Body.String(), `"team_id"`)
	assert.Contains(t, startedTasks.Body.String(), `"run_id":"`+runID+`"`)
	var startedTaskPayload struct {
		Tasks        []team.Task         `json:"tasks"`
		Count        int                 `json:"count"`
		Dependencies map[string][]string `json:"dependencies"`
	}
	require.NoError(t, json.Unmarshal(startedTasks.Body.Bytes(), &startedTaskPayload))
	require.Len(t, startedTaskPayload.Tasks, 2)
	var inspectID, reportID string
	for _, task := range startedTaskPayload.Tasks {
		assert.Equal(t, runID, task.TeamID)
		switch task.Title {
		case "Inspect":
			inspectID = task.ID
		case "Report":
			reportID = task.ID
		}
	}
	require.NotEmpty(t, inspectID)
	require.NotEmpty(t, reportID)
	require.Len(t, startedTaskPayload.Dependencies[reportID], 1)
	assert.Equal(t, inspectID, startedTaskPayload.Dependencies[reportID][0])

	startedWorkers := doRequest("/api/runtime/team-runs/"+runID+"/workers", "alice-workspace-a")
	require.Equal(t, http.StatusOK, startedWorkers.Code, startedWorkers.Body.String())
	var startedWorkerPayload struct {
		Workers []team.RunWorker `json:"workers"`
		Count   int              `json:"count"`
	}
	require.NoError(t, json.Unmarshal(startedWorkers.Body.Bytes(), &startedWorkerPayload))
	assert.Len(t, startedWorkerPayload.Workers, 2)
	for _, worker := range startedWorkerPayload.Workers {
		assert.Equal(t, runID, worker.TeamID)
	}
	assert.NotContains(t, startedWorkers.Body.String(), `"team_id"`)
	assert.Contains(t, startedWorkers.Body.String(), `"run_id":"`+runID+`"`)
	assert.Equal(t, 2, startedWorkerPayload.Count)

	filtered := doRequest("/api/runtime/team-runs/"+runID+"/workers?state=idle&limit=1", "alice-workspace-a")
	require.Equal(t, http.StatusOK, filtered.Code, filtered.Body.String())
	var filteredPayload struct {
		Workers []team.RunWorker `json:"workers"`
		Count   int              `json:"count"`
	}
	require.NoError(t, json.Unmarshal(filtered.Body.Bytes(), &filteredPayload))
	assert.Len(t, filteredPayload.Workers, 1)

	// Run identity is scoped by owner and workspace: neither a different
	// workspace nor a different owner can read the projection.
	for _, key := range []string{"alice-workspace-b", "bob-workspace-a"} {
		response := doRequest("/api/runtime/team-runs/"+runID+"/tasks", key)
		assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
		response = doRequest("/api/runtime/team-runs/"+runID+"/workers", key)
		assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	}
}
