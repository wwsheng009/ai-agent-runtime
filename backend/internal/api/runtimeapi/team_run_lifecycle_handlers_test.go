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

func TestTeamRunLifecycleAPIAndEventCursor(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-lifecycle-api.db")})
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
	t.Cleanup(func() {
		if lifecycle := handler.teamLifecycleService(); lifecycle != nil && lifecycle.supervisor != nil {
			lifecycle.supervisor.Stop()
		}
	})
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
		"goal":"Lifecycle API",
		"config":{
			"members":[{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"Do the work","assignee":"lead"}]
		}
	}`, map[string]string{"Idempotency-Key": "lifecycle-api-run"})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Run          team.TeamRun      `json:"run"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, "supported", createPayload.Capabilities["run_pause"])
	require.Equal(t, "supported", createPayload.Capabilities["run_resume"])
	require.Equal(t, "supported", createPayload.Capabilities["run_cancel"])
	require.Equal(t, "supported", createPayload.Capabilities["run_event_cursor"])
	require.Equal(t, "supported", createPayload.Capabilities["attempt_lineage"])

	started := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/start",
		`{"expected_version":1}`, map[string]string{"Idempotency-Key": "lifecycle-api-start"})
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())
	var startPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(started.Body.Bytes(), &startPayload))

	paused := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/pause",
		`{"expected_version":2,"reason":"maintenance"}`,
		map[string]string{"Idempotency-Key": "lifecycle-api-pause"})
	require.Equal(t, http.StatusOK, paused.Code, paused.Body.String())
	var pausePayload struct {
		Run       team.TeamRun          `json:"run"`
		Operation team.TeamRunOperation `json:"operation"`
	}
	require.NoError(t, json.Unmarshal(paused.Body.Bytes(), &pausePayload))
	require.Equal(t, "paused", pausePayload.Run.Status)
	require.Equal(t, team.TeamRunOperationStatusCompleted, pausePayload.Operation.Status)

	resumed := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/resume",
		`{"expected_version":3}`, map[string]string{"Idempotency-Key": "lifecycle-api-resume"})
	require.Equal(t, http.StatusOK, resumed.Code, resumed.Body.String())
	var resumePayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(resumed.Body.Bytes(), &resumePayload))
	require.Equal(t, team.TeamRunStatusActive, resumePayload.Run.Status)

	canceled := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/cancel",
		`{"expected_version":4,"reason":"user_cancel"}`,
		map[string]string{"Idempotency-Key": "lifecycle-api-cancel"})
	require.Equal(t, http.StatusOK, canceled.Code, canceled.Body.String())
	var cancelPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(canceled.Body.Bytes(), &cancelPayload))
	require.Equal(t, string(team.TeamStatusCanceled), cancelPayload.Run.Status)

	events := doRequest(http.MethodGet,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/events?after_seq=0&limit=100", "", nil)
	require.Equal(t, http.StatusOK, events.Code, events.Body.String())
	var eventsPayload struct {
		Events     []team.TeamEventRecord `json:"events"`
		NextCursor int64                  `json:"next_cursor"`
	}
	require.NoError(t, json.Unmarshal(events.Body.Bytes(), &eventsPayload))
	require.NotEmpty(t, eventsPayload.Events)
	require.Greater(t, eventsPayload.NextCursor, int64(0))
	types := map[string]bool{}
	for _, event := range eventsPayload.Events {
		types[event.Type] = true
	}
	require.True(t, types["team.run.started"])
	require.True(t, types["team.run.paused"])
	require.True(t, types["team.run.resumed"])
	require.True(t, types["team.run.canceled"])

	retry := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/retry",
		`{"expected_version":5,"reason":"after_cancel"}`,
		map[string]string{"Idempotency-Key": "lifecycle-api-retry"})
	require.Equal(t, http.StatusCreated, retry.Code, retry.Body.String())
	var retryPayload struct {
		Run       team.TeamRun          `json:"run"`
		Operation team.TeamRunOperation `json:"operation"`
	}
	require.NoError(t, json.Unmarshal(retry.Body.Bytes(), &retryPayload))
	require.Equal(t, createPayload.Run.ID, retryPayload.Run.RetryOfRunID)
	require.Equal(t, retryPayload.Run.ID, retryPayload.Operation.ResultRunID)

	attempts := doRequest(http.MethodGet,
		"/api/runtime/team-runs/"+retryPayload.Run.ID+"/attempts", "", nil)
	require.Equal(t, http.StatusOK, attempts.Code, attempts.Body.String())
	var attemptsPayload struct {
		Attempts []team.TeamRunAttempt `json:"attempts"`
	}
	require.NoError(t, json.Unmarshal(attempts.Body.Bytes(), &attemptsPayload))
	require.Len(t, attemptsPayload.Attempts, 2)
}
