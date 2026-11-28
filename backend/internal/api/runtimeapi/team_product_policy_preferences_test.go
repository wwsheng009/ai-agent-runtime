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

func TestTeamProductPolicyPreferencesValidationUsesExistingAPIErrorContract(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-policy-preferences-api.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice": {UserID: "alice", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	doRequest := func(method, path, idempotencyKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("X-API-Key", "alice")
		request.Header.Set("Content-Type", "application/json")
		if idempotencyKey != "" {
			request.Header.Set("Idempotency-Key", idempotencyKey)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	created := doRequest(http.MethodPost, "/api/runtime/team-definitions", "",
		`{"name":"Policy Team","config":{"policy":{"quality":{"review_required_for_code_changes":true}},"preferences":{"execution":{"max_concurrency":4,"max_writers":2}}}}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createdPayload struct {
		Definition team.TeamDefinition `json:"definition"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createdPayload))
	require.JSONEq(t, `{"policy":{"quality":{"review_required_for_code_changes":true}},"preferences":{"execution":{"max_concurrency":4,"max_writers":2}}}`,
		string(createdPayload.Definition.Config))

	invalidDefinition := doRequest(http.MethodPost, "/api/runtime/team-definitions", "",
		`{"name":"Invalid Policy Team","config":{"policy":{"conflict_resolution":{"strategy":"random"}}}}`)
	require.Equal(t, http.StatusBadRequest, invalidDefinition.Code, invalidDefinition.Body.String())
	require.Contains(t, invalidDefinition.Body.String(), `"code":"TEAM_PRODUCT_INVALID"`)

	invalidRun := doRequest(http.MethodPost, "/api/runtime/team-runs", "invalid-policy-run",
		`{"goal":"invalid settings must not persist","config":{"preferences":{"budget":{"token_budget":0}}}}`)
	require.Equal(t, http.StatusBadRequest, invalidRun.Code, invalidRun.Body.String())
	require.Contains(t, invalidRun.Body.String(), `"code":"TEAM_PRODUCT_INVALID"`)
}
