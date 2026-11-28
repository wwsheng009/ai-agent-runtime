package runtimeapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// TestLegacyTeamEnabledScopeWithoutIdentitySourceFallsBackLocally covers the
// default install: scope resolution is enabled (the shipped default) but there
// is no API-key binding and no JWT secret, so no request could ever present a
// verifiable identity. Direct loopback must keep working under the fixed
// single-user principal, while remote requests must still fail closed.
func TestLegacyTeamEnabledScopeWithoutIdentitySourceFallsBackLocally(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "legacy-team-enabled-unconfigured.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled:          true,
		JWTClaimsEnabled: false,
		AdminRoles:       nil,
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	t.Run("remote still fails closed", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/api/runtime/teams", nil)
		request.RemoteAddr = "203.0.113.8:4321"
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "TEAM_PRODUCT_UNAUTHENTICATED")
	})

	t.Run("loopback creates a team under the fixed local principal", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/api/runtime/teams",
			bytes.NewBufferString(`{"id":"local-team-enabled"}`))
		request.RemoteAddr = "127.0.0.1:4321"
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())

		record, getErr := store.GetTeam(ctx, "local-team-enabled")
		require.NoError(t, getErr)
		require.NotNil(t, record)
		require.Equal(t, localSingleUserTeamWorkspaceID, record.WorkspaceID)
	})

	t.Run("loopback product routes accept the local principal", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/api/runtime/team-definitions", nil)
		request.RemoteAddr = "127.0.0.1:4321"
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	})
}

// TestLegacyTeamConfiguredIdentitySourceStillRequiresIt proves the fallback is
// scoped to hosts that genuinely have no identity source: as soon as an API-key
// binding exists, loopback without a credential must be rejected again.
func TestLegacyTeamConfiguredIdentitySourceStillRequiresIt(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "legacy-team-configured.db")})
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

	anonymous := httptest.NewRequest(http.MethodGet, "/api/runtime/teams", nil)
	anonymous.RemoteAddr = "127.0.0.1:4321"
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, anonymous)
	require.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "configure a Team identity")
}

func TestTeamIdentitySourceConfigured(t *testing.T) {
	require.False(t, teamIdentitySourceConfigured(ScopeResolverConfig{Enabled: false}))
	require.False(t, teamIdentitySourceConfigured(ScopeResolverConfig{Enabled: true}))
	require.False(t, teamIdentitySourceConfigured(ScopeResolverConfig{
		Enabled: true, JWTClaimsEnabled: true,
	}))
	require.True(t, teamIdentitySourceConfigured(ScopeResolverConfig{
		Enabled: true, JWTClaimsEnabled: true, JWTSecret: "secret",
	}))
	require.True(t, teamIdentitySourceConfigured(ScopeResolverConfig{
		Enabled:      true,
		APIKeyScopes: map[string]UsageScope{"k": {UserID: "u", WorkspaceID: "w"}},
	}))
}
