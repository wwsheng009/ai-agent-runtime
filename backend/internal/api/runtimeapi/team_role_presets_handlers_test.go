package runtimeapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestTeamRolePresetsAPIRequiresIdentityAndReturnsStaticCatalog(t *testing.T) {
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice": {UserID: "alice", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	unauthenticated := httptest.NewRecorder()
	router.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, "/api/runtime/team-role-presets", nil))
	require.Equal(t, http.StatusUnauthorized, unauthenticated.Code)

	request := httptest.NewRequest(http.MethodGet, "/api/runtime/team-role-presets", nil)
	request.Header.Set("X-API-Key", "alice")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var payload struct {
		Presets   []team.RolePreset `json:"presets"`
		Count     int               `json:"count"`
		RequestID string            `json:"request_id"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Equal(t, len(team.BuiltInRolePresets()), payload.Count)
	require.Len(t, payload.Presets, payload.Count)
	keys := make(map[string]team.RolePreset, len(payload.Presets))
	for _, preset := range payload.Presets {
		keys[preset.Key] = preset
		require.Equal(t, 1, preset.Role.SchemaVersion)
		require.NotEmpty(t, preset.Role.Name)
	}
	for _, key := range []string{"architect", "backend-engineer", "frontend-engineer", "qa-engineer", "security-analyst", "code-reviewer"} {
		_, ok := keys[key]
		require.True(t, ok, "missing built-in role preset %q", key)
	}

	removed := httptest.NewRecorder()
	removedRequest := httptest.NewRequest(http.MethodGet, "/api/runtime/team-profiles", nil)
	removedRequest.Header.Set("X-API-Key", "alice")
	router.ServeHTTP(removed, removedRequest)
	require.Equal(t, http.StatusNotFound, removed.Code, removed.Body.String())
}
