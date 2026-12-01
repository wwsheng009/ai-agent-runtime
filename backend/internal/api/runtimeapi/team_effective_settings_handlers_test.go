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

func TestTeamProductEffectiveSettingsGuardRetryAndMailboxBroadcast(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-effective.db")})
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
		"goal":"Enforce settings",
		"config":{
			"strategy":"manual",
			"members":[{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"Do the work","assignee":"lead"}],
			"policy":{"failure_handling":{"max_retries":0},"collaboration":{"mailbox_broadcast_allowed":false}}
		}
	}`, map[string]string{"Idempotency-Key": "effective-settings-http-run"})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, team.TeamRunSnapshotSchemaVersion, createPayload.Run.SnapshotSchema)

	started := doRequest(http.MethodPost, "/api/runtime/team-runs/"+createPayload.Run.ID+"/start",
		`{"expected_version":1}`, map[string]string{"Idempotency-Key": "effective-settings-http-start"})
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())
	var startPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(started.Body.Bytes(), &startPayload))
	require.NotEmpty(t, startPayload.Run.LegacyTeamID)

	tasksResponse := doRequest(http.MethodGet,
		"/api/runtime/teams/"+startPayload.Run.LegacyTeamID+"/tasks", "", nil)
	require.Equal(t, http.StatusOK, tasksResponse.Code, tasksResponse.Body.String())
	var tasksPayload struct {
		Tasks []team.Task `json:"tasks"`
	}
	require.NoError(t, json.Unmarshal(tasksResponse.Body.Bytes(), &tasksPayload))
	require.NotEmpty(t, tasksPayload.Tasks)
	taskID := tasksPayload.Tasks[0].ID

	retried := doRequest(http.MethodPost,
		"/api/runtime/teams/"+startPayload.Run.LegacyTeamID+"/tasks/"+taskID+"/retry",
		`{"expected_version":1}`, nil)
	require.Equal(t, http.StatusConflict, retried.Code, retried.Body.String())
	require.Contains(t, retried.Body.String(), "retry limit reached")

	broadcast := doRequest(http.MethodPost,
		"/api/runtime/teams/"+startPayload.Run.LegacyTeamID+"/mailbox",
		`{"from_agent":"lead","to_agent":"*","body":"status"}`,
		nil)
	require.Equal(t, http.StatusConflict, broadcast.Code, broadcast.Body.String())
	require.Contains(t, broadcast.Body.String(), "broadcast is disabled")
}
