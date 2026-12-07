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
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestStartTeamRunProvisionsMissingMemberSessionsWithTrustedOwner(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-session-provision.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(sessionManager.Stop)

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetSessionManager(sessionManager)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice": {UserID: "alice", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	draftRequest := httptest.NewRequest(http.MethodPost, "/api/runtime/team-runs", bytes.NewBufferString(`{
		"goal":"review the change",
		"config":{
			"members":[{"id":"reviewer","role":"reviewer","state":"idle"}],
			"tasks":[{"id":"review","title":"Review","goal":"review the change","assignee":"reviewer"}]
		}
	}`))
	draftRequest.Header.Set("X-API-Key", "alice")
	draftRequest.Header.Set("Idempotency-Key", "provision-draft")
	draftRequest.Header.Set("Content-Type", "application/json")
	draftRecorder := httptest.NewRecorder()
	router.ServeHTTP(draftRecorder, draftRequest)
	require.Equal(t, http.StatusCreated, draftRecorder.Code, draftRecorder.Body.String())
	var draftPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(draftRecorder.Body.Bytes(), &draftPayload))
	require.Equal(t, int64(1), draftPayload.Run.Version)

	startRequest := httptest.NewRequest(
		http.MethodPost,
		"/api/runtime/team-runs/"+draftPayload.Run.ID+"/start",
		bytes.NewBufferString(`{"expected_version":1}`),
	)
	startRequest.Header.Set("X-API-Key", "alice")
	startRequest.Header.Set("Idempotency-Key", "provision-start")
	startRequest.Header.Set("Content-Type", "application/json")
	startRecorder := httptest.NewRecorder()
	router.ServeHTTP(startRecorder, startRequest)
	require.Equal(t, http.StatusOK, startRecorder.Code, startRecorder.Body.String())
	var startPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(startRecorder.Body.Bytes(), &startPayload))
	require.Equal(t, team.TeamRunStatusActive, startPayload.Run.Status)
	require.Equal(t, int64(3), startPayload.Run.Version, "one CAS version for binding and one for Start")

	sessions, err := sessionManager.List(ctx, "alice")
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "alice", sessions[0].UserID)
	value, ok := sessions[0].GetContext("team_run_id")
	require.True(t, ok)
	require.Equal(t, draftPayload.Run.ID, value)
	member, ok := sessions[0].GetContext("team_run_member_key")
	require.True(t, ok)
	require.Equal(t, "reviewer", member)
}
