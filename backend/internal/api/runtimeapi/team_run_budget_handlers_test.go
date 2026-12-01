package runtimeapi

import (
	"bytes"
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

func TestTeamRunBudgetAPIReadsFrozenLimitsAndScopes(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-budget-api.db")})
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
		"goal":"Ship within budget",
		"config":{
			"strategy":"guided",
			"lead_session_id":"session-lead",
			"members":[
				{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"}
			],
			"preferences":{"budget":{
				"token_budget":100,
				"tool_call_budget":5,
				"wall_time_seconds":3600
			}}
		}
	}`, map[string]string{"Idempotency-Key": "budget-api-draft"})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Run          team.TeamRun      `json:"run"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	assert.Equal(t, "supported", createPayload.Capabilities["budget_hard_stop"])

	budget := doRequest(http.MethodGet, "/api/runtime/team-runs/"+createPayload.Run.ID+"/budget", "alice-workspace-a", "", nil)
	require.Equal(t, http.StatusOK, budget.Code, budget.Body.String())
	var budgetPayload struct {
		RunID        string                    `json:"run_id"`
		Budget       *team.TeamRunBudgetStatus `json:"budget"`
		Capabilities map[string]string         `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(budget.Body.Bytes(), &budgetPayload))
	assert.Equal(t, createPayload.Run.ID, budgetPayload.RunID)
	require.NotNil(t, budgetPayload.Budget)
	assert.False(t, budgetPayload.Budget.Active)
	assert.True(t, budgetPayload.Budget.Configured)
	assert.Equal(t, int64(100), budgetPayload.Budget.Limits.TokenBudget)
	assert.Equal(t, int64(5), budgetPayload.Budget.Limits.ToolCallBudget)
	assert.Equal(t, int64(3600), budgetPayload.Budget.Limits.WallTimeSeconds)
	require.NotNil(t, budgetPayload.Budget.Remaining.Tokens)
	assert.Equal(t, int64(100), *budgetPayload.Budget.Remaining.Tokens)
	assert.Equal(t, "supported", budgetPayload.Capabilities["budget_hard_stop"])

	otherWorkspace := doRequest(http.MethodGet, "/api/runtime/team-runs/"+createPayload.Run.ID+"/budget", "alice-workspace-b", "", nil)
	require.Equal(t, http.StatusNotFound, otherWorkspace.Code)
	require.NotContains(t, otherWorkspace.Body.String(), "token_budget")

	otherOwner := doRequest(http.MethodGet, "/api/runtime/team-runs/"+createPayload.Run.ID+"/budget", "bob-workspace-a", "", nil)
	require.Equal(t, http.StatusNotFound, otherOwner.Code)
}
