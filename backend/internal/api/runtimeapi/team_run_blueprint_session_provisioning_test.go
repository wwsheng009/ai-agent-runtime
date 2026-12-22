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
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestStartTeamRunProvisionsSessionsForPlanBackedBlueprint(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-blueprint-session-provision.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	binding, err := store.CreateTeamMemberBinding(ctx, team.TeamMemberBindingRequest{
		WorkspaceID: "workspace-a",
		UserID:      "workspace-member",
		MemberKey:   "backend",
		DisplayName: "Bound reviewer",
		Capacity:    1,
		Enabled:     true,
	})
	require.NoError(t, err)
	templateConfig := runtimeTemplateConfigWithWorkflow("review-flow")
	var blueprintObject map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(templateConfig, &blueprintObject))
	var blueprintMembers []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(blueprintObject["members"], &blueprintMembers))
	blueprintMembers[0]["binding_id"], err = json.Marshal(binding.ID)
	require.NoError(t, err)
	blueprintObject["members"], err = json.Marshal(blueprintMembers)
	require.NoError(t, err)
	templateConfig, err = json.Marshal(blueprintObject)
	require.NoError(t, err)
	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Review Team",
		Config: templateConfig,
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "alice",
	})
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a",
		TemplateID: definition.ID, ExpectedTemplateVersion: definition.Version,
		Goal:   "Review this change",
		Config: json.RawMessage(`{}`), IdempotencyKey: "run-review-plan",
	})
	require.NoError(t, err)

	sessions := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(sessions.Stop)
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetSessionManager(sessions)
	handler.SetTeamMemberBindingTargetAuthorizer(TeamMemberBindingTargetAuthorizerFunc(
		func(_ context.Context, identity teamProductIdentity, targetUserID string) error {
			if identity.WorkspaceID == "workspace-a" && targetUserID == "workspace-member" {
				return nil
			}
			return fmt.Errorf("target user is not an authorized workspace member")
		},
	))
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice": {UserID: "alice", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	preflightRequest := httptest.NewRequest(http.MethodGet, "/api/runtime/team-runs/"+run.ID+"/preflight", nil)
	preflightRequest.Header.Set("X-API-Key", "alice")
	preflightRecorder := httptest.NewRecorder()
	router.ServeHTTP(preflightRecorder, preflightRequest)
	require.Equal(t, http.StatusOK, preflightRecorder.Code, preflightRecorder.Body.String())
	var preview struct {
		Preflight team.TeamRunPreflightReport `json:"preflight"`
	}
	require.NoError(t, json.Unmarshal(preflightRecorder.Body.Bytes(), &preview))
	require.True(t, preview.Preflight.Ready, "Start can provision the unbound members: %+v", preview.Preflight.Findings)
	require.Zero(t, preview.Preflight.BlockerCount)
	require.Len(t, preview.Preflight.Warnings, 1)
	require.Equal(t, team.PreflightCodeTeammateSessionMissing, preview.Preflight.Warnings[0].Code)
	require.Equal(t, "backend", preview.Preflight.Warnings[0].TeammateID)
	require.Len(t, preview.Preflight.RoutePreviews, 1)
	for _, userID := range []string{"alice", "workspace-member"} {
		beforeStart, err := sessions.List(ctx, userID)
		require.NoError(t, err)
		require.Empty(t, beforeStart, "read-only Preflight must not create Sessions for %s", userID)
	}

	startRequest := httptest.NewRequest(http.MethodPost, "/api/runtime/team-runs/"+run.ID+"/start", bytes.NewBufferString(`{"expected_version":1}`))
	startRequest.Header.Set("X-API-Key", "alice")
	startRequest.Header.Set("Idempotency-Key", "start-review-plan")
	startRequest.Header.Set("Content-Type", "application/json")
	startRecorder := httptest.NewRecorder()
	router.ServeHTTP(startRecorder, startRequest)
	require.Equal(t, http.StatusOK, startRecorder.Code, startRecorder.Body.String())
	var started struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(startRecorder.Body.Bytes(), &started))
	require.Equal(t, team.TeamRunStatusActive, started.Run.Status)

	createdSessions, err := sessions.List(ctx, "alice")
	require.NoError(t, err)
	require.Len(t, createdSessions, 1, "the lead keeps the trusted owner identity")
	for _, session := range createdSessions {
		runID, _ := session.GetContext("team_run_id")
		require.Equal(t, run.ID, runID)
		require.Equal(t, "alice", session.UserID)
	}
	boundSessions, err := sessions.List(ctx, "workspace-member")
	require.NoError(t, err)
	require.Len(t, boundSessions, 1, "the bound member Session uses the snapshotted workspace user")
	require.Equal(t, "workspace-member", boundSessions[0].UserID)
	boundRunID, _ := boundSessions[0].GetContext("team_run_id")
	require.Equal(t, run.ID, boundRunID)

	roster, err := store.ListTeammates(ctx, started.Run.ID)
	require.NoError(t, err)
	require.Len(t, roster, 1)
	require.NotEmpty(t, roster[0].SessionID)
	preflightRequest = httptest.NewRequest(http.MethodGet, "/api/runtime/team-runs/"+run.ID+"/preflight", nil)
	preflightRequest.Header.Set("X-API-Key", "alice")
	preflightRecorder = httptest.NewRecorder()
	router.ServeHTTP(preflightRecorder, preflightRequest)
	require.Equal(t, http.StatusOK, preflightRecorder.Code, preflightRecorder.Body.String())
	require.Contains(t, preflightRecorder.Body.String(), `"ready":false`, "started Run is not preflightable as a draft")
}
