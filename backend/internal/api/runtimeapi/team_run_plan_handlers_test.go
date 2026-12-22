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

func TestTeamRunPlanAPIUpdateCASAndStartFreeze(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-plan-api.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-workspace-a": {UserID: "alice", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	doRequest := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-API-Key", "alice-workspace-a")
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	created := doRequest(http.MethodPost, "/api/runtime/team-runs", `{
		"goal":"Edit the plan",
		"config":{
			"members":[
				{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"},
				{"id":"backend","name":"Backend","session_id":"session-backend","state":"idle"}
			],
			"tasks":[{"id":"old","title":"Old","goal":"Old task","assignee":"lead"}]
		}
	}`, map[string]string{"Idempotency-Key": "plan-api-run"})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Run          team.TeamRun      `json:"run"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, "supported", createPayload.Capabilities["run_plan_read"])
	require.Equal(t, "supported", createPayload.Capabilities["run_plan_edit"])
	require.Equal(t, "supported", createPayload.Capabilities["snapshot_freeze"])

	planBody := `{
		"expected_version":1,
		"plan":{
			"schema_version":1,
			"goal":"Edited goal",
			"template_key":"edited-team",
			"workflow_key":"manual",
			"role_assignments":[{"role":"lead","member_key":"lead","capacity":1},{"role":"backend","member_key":"backend","capacity":1}],
			"tasks":[
				{"id":"lead.task","task_key":"task","phase_key":"lead","phase_name":"Lead","role":"lead","assignee":"lead","goal":"Lead work","required":true,"priority":2},
				{"id":"backend.task","task_key":"task","phase_key":"backend","phase_name":"Backend","role":"backend","assignee":"backend","goal":"Backend work","depends_on":["lead.task"],"required":true,"priority":1}
			],
			"limits":{"max_tasks":10,"max_dynamic_tasks":10,"max_fix_cycles":0,"max_replan_cycles":0}
		}
	}`
	updated := doRequest(http.MethodPut,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/plan", planBody, nil)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	var updatePayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(updated.Body.Bytes(), &updatePayload))
	require.Greater(t, updatePayload.Run.Version, createPayload.Run.Version)
	var rawUpdated map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(updated.Body.Bytes(), &rawUpdated))
	require.NotContains(t, rawUpdated, "plan_edit")
	require.NotContains(t, rawUpdated, "execution_snapshot")
	var updatedEnvelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(updatePayload.Run.Snapshot, &updatedEnvelope))
	require.JSONEq(t, `"manual"`, string(updatedEnvelope["plan_source"]))

	read := doRequest(http.MethodGet,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/plan", "", nil)
	require.Equal(t, http.StatusOK, read.Code, read.Body.String())
	var readPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &readPayload))
	require.Equal(t, updatePayload.Run.Version, readPayload.Run.Version)

	started := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/start",
		`{"expected_version":2}`, map[string]string{"Idempotency-Key": "plan-api-start"})
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())
	var startPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(started.Body.Bytes(), &startPayload))
	require.Equal(t, updatePayload.Run.SnapshotChecksum, startPayload.Run.SnapshotChecksum)

	afterStart := doRequest(http.MethodPut,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/plan", planBody, nil)
	require.Equal(t, http.StatusConflict, afterStart.Code, afterStart.Body.String())
	require.Contains(t, afterStart.Body.String(), "TEAM_RUN_NOT_EDITABLE")
}
