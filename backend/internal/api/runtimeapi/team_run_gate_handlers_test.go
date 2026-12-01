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

func TestTeamRunGateAPIListsFrozenGateStateAndCapabilities(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-gate-api.db")})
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
	doRequest := func(method, path, key, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("X-API-Key", key)
		}
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	created := doRequest(http.MethodPost, "/api/runtime/team-runs", "alice-workspace-a", `{
		"goal":"Ship the gated feature",
		"config":{
			"strategy":"guided",
			"lead_session_id":"session-lead",
			"members":[
				{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"},
				{"id":"backend","name":"Backend","session_id":"session-backend","state":"idle"},
				{"id":"qa","name":"QA","session_id":"session-qa","state":"idle"}
			]
		}
	}`, map[string]string{"Idempotency-Key": "gate-api-run"})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Run          team.TeamRun      `json:"run"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, "supported", createPayload.Capabilities["gate_read"])
	require.Equal(t, "supported", createPayload.Capabilities["gate_runtime"])
	require.Equal(t, "supported", createPayload.Capabilities["review_gate"])
	require.Equal(t, "supported", createPayload.Capabilities["bounded_fix_cycle"])

	plan := doRequest(http.MethodPut, "/api/runtime/team-runs/"+createPayload.Run.ID+"/plan", "alice-workspace-a", `{
		"expected_version":1,
		"plan":{
			"schema_version":1,
			"goal":"Ship the gated feature",
			"blueprint_key":"gated-team",
			"workflow_key":"feature-delivery",
			"role_assignments":[
				{"role":"lead","member_key":"lead","capacity":1},
				{"role":"backend","member_key":"backend","capacity":1},
				{"role":"qa","member_key":"qa","capacity":1}
			],
			"tasks":[
				{
					"id":"implementation.build",
					"task_key":"build",
					"phase_key":"implementation",
					"phase_name":"Implementation",
					"role":"backend",
					"assignee":"backend",
					"goal":"Implement the feature",
					"required":true,
					"priority":2
				},
				{
					"id":"implementation.review",
					"task_key":"review",
					"phase_key":"implementation",
					"phase_name":"Implementation",
					"kind":"review_gate",
					"gate_key":"implementation-review",
					"role":"qa",
					"assignee":"qa",
					"goal":"Review the implementation and report review_verdict",
					"depends_on":["implementation.build"],
					"deliverables":["review_verdict","review_findings"],
					"required":true,
					"priority":1
				}
			],
			"gates":[
				{
					"phase_key":"implementation",
					"gate_key":"implementation-review",
					"condition":"review_verdict == approved",
					"on_fail":"bounded_fix_cycle",
					"task_ids":["implementation.build"],
					"reviewer_role":"qa",
					"review_task_id":"implementation.review"
				}
			],
			"limits":{"max_tasks":10,"max_dynamic_tasks":2,"max_fix_cycles":2,"max_replan_cycles":0}
		}
	}`, nil)
	require.Equal(t, http.StatusOK, plan.Code, plan.Body.String())
	var planPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(plan.Body.Bytes(), &planPayload))

	started := doRequest(http.MethodPost, "/api/runtime/team-runs/"+createPayload.Run.ID+"/start", "alice-workspace-a",
		`{"expected_version":`+jsonNumber(planPayload.Run.Version)+`}`,
		map[string]string{"Idempotency-Key": "gate-api-start"})
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())

	gates := doRequest(http.MethodGet, "/api/runtime/team-runs/"+createPayload.Run.ID+"/gates", "alice-workspace-a", "", nil)
	require.Equal(t, http.StatusOK, gates.Code, gates.Body.String())
	var gatePayload struct {
		RunID        string             `json:"run_id"`
		Gates        []team.TeamRunGate `json:"gates"`
		Count        int                `json:"count"`
		Capabilities map[string]string  `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(gates.Body.Bytes(), &gatePayload))
	require.Equal(t, createPayload.Run.ID, gatePayload.RunID)
	require.Equal(t, 1, gatePayload.Count)
	require.Len(t, gatePayload.Gates, 1)
	require.Equal(t, "implementation-review", gatePayload.Gates[0].GateKey)
	require.Equal(t, team.TeamRunGateStatusPending, gatePayload.Gates[0].Status)
	require.Equal(t, "qa", gatePayload.Gates[0].ReviewerMemberKey)
	require.Equal(t, "supported", gatePayload.Capabilities["gate_runtime"])

	otherWorkspace := doRequest(http.MethodGet, "/api/runtime/team-runs/"+createPayload.Run.ID+"/gates", "alice-workspace-b", "", nil)
	require.Equal(t, http.StatusNotFound, otherWorkspace.Code)
	require.NotContains(t, otherWorkspace.Body.String(), "implementation-review")

	otherOwner := doRequest(http.MethodGet, "/api/runtime/team-runs/"+createPayload.Run.ID+"/gates", "bob-workspace-a", "", nil)
	require.Equal(t, http.StatusNotFound, otherOwner.Code)
}

func jsonNumber(value int64) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
