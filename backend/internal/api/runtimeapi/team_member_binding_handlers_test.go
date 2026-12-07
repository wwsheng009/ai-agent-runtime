package runtimeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestTeamMemberBindingAPIUsesTrustedWorkspaceAndVersionedCRUD(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-member-bindings-api.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice": {UserID: "alice", WorkspaceID: "workspace-a"},
			"bob":   {UserID: "bob", WorkspaceID: "workspace-b"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	handler.SetTeamMemberBindingTargetAuthorizer(TeamMemberBindingTargetAuthorizerFunc(
		func(_ context.Context, identity teamProductIdentity, targetUserID string) error {
			if identity.WorkspaceID == "workspace-a" && targetUserID == "member-1" {
				return nil
			}
			return fmt.Errorf("target user is not an authorized workspace member")
		},
	))

	do := func(method, path, apiKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-API-Key", apiKey)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	created := do(http.MethodPost, "/api/runtime/team-member-bindings", "alice", `{
		"user_id":"member-1",
		"profile_key":"reviewer",
		"display_name":"Reviewer",
		"capacity":2,
		"enabled":true
	}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Binding team.TeamMemberBinding `json:"binding"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, "workspace-a", createPayload.Binding.WorkspaceID,
		"request JSON must not select the workspace")
	require.Equal(t, "member-1", createPayload.Binding.UserID)
	require.Equal(t, int64(1), createPayload.Binding.Version)

	listed := do(http.MethodGet, "/api/runtime/team-member-bindings?profile_key=reviewer", "alice", "")
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	var listPayload struct {
		Bindings []team.TeamMemberBinding `json:"bindings"`
	}
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &listPayload))
	require.Len(t, listPayload.Bindings, 1)

	isolated := do(http.MethodGet, "/api/runtime/team-member-bindings", "bob", "")
	require.Equal(t, http.StatusOK, isolated.Code, isolated.Body.String())
	require.Contains(t, isolated.Body.String(), `"count":0`)

	bindingPath := "/api/runtime/team-member-bindings/" + createPayload.Binding.ID
	foreignRead := do(http.MethodGet, bindingPath, "bob", "")
	require.Equal(t, http.StatusNotFound, foreignRead.Code)

	staleUpdate := do(http.MethodPatch, bindingPath, "alice", `{
		"expected_version":8,
		"user_id":"member-1",
		"profile_key":"reviewer",
		"display_name":"Stale",
		"capacity":2,
		"enabled":true
	}`)
	require.Equal(t, http.StatusConflict, staleUpdate.Code, staleUpdate.Body.String())

	updated := do(http.MethodPatch, bindingPath, "alice", `{
		"expected_version":1,
		"user_id":"member-1",
		"profile_key":"reviewer",
		"display_name":"Updated reviewer",
		"capacity":3,
		"enabled":true
	}`)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	var updatePayload struct {
		Binding team.TeamMemberBinding `json:"binding"`
	}
	require.NoError(t, json.Unmarshal(updated.Body.Bytes(), &updatePayload))
	require.Equal(t, "Updated reviewer", updatePayload.Binding.DisplayName)
	require.Equal(t, int64(2), updatePayload.Binding.Version)

	deleted := do(http.MethodDelete, bindingPath+"?expected_version=2", "alice", "")
	require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
	afterDelete := do(http.MethodGet, bindingPath, "alice", "")
	require.Equal(t, http.StatusNotFound, afterDelete.Code)
}

func TestTeamMemberBindingAPIDeniesCrossUserWithoutAuthorizer(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-member-bindings-fail-closed.db"),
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

	do := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/runtime/team-member-bindings", bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-API-Key", "alice")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	denied := do(`{"user_id":"victim","profile_key":"reviewer","capacity":1,"enabled":true}`)
	require.Equal(t, http.StatusForbidden, denied.Code, denied.Body.String())
	require.Contains(t, denied.Body.String(), "TEAM_MEMBER_BINDING_FORBIDDEN")

	allowed := do(`{"profile_key":"reviewer","display_name":"Self","capacity":1,"enabled":true}`)
	require.Equal(t, http.StatusCreated, allowed.Code, allowed.Body.String())
	require.Contains(t, allowed.Body.String(), `"user_id":"alice"`)
}

func TestTeamMemberBindingAPIReportsUnavailableStore(t *testing.T) {
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled:      true,
		APIKeyScopes: map[string]UsageScope{"alice": {UserID: "alice", WorkspaceID: "workspace-a"}},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	request := httptest.NewRequest(http.MethodGet, "/api/runtime/team-member-bindings", nil)
	request.Header.Set("X-API-Key", "alice")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "TEAM_MEMBER_BINDINGS_UNAVAILABLE")
}
