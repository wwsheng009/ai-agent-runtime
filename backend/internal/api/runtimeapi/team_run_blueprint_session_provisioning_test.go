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

	profile, err := store.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
		Config: runtimeBlueprintProfileConfig("reviewer", "Reviewer"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, team.TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: profile.LatestVersion, Version: profile.LatestVersion,
	})
	require.NoError(t, err)
	workflow, err := store.CreateTeamWorkflow(ctx, team.TeamWorkflowCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", CreatedBy: "alice",
		Config: runtimeWorkflowConfig("review-flow", "Review Flow"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamWorkflow(ctx, team.TeamWorkflowPublishRequest{
		ID: workflow.ID, OwnerID: "alice", WorkspaceID: "workspace-a",
		ExpectedVersion: workflow.LatestVersion, Version: workflow.LatestVersion,
	})
	require.NoError(t, err)
	binding, err := store.CreateTeamMemberBinding(ctx, team.TeamMemberBindingRequest{
		WorkspaceID: "workspace-a",
		UserID:      "workspace-member",
		ProfileKey:  "reviewer",
		DisplayName: "Bound reviewer",
		Capacity:    1,
		Enabled:     true,
	})
	require.NoError(t, err)
	blueprintConfig := runtimeBlueprintConfigWithWorkflow("reviewer", "review-flow", 1)
	var blueprintObject map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(blueprintConfig, &blueprintObject))
	var blueprintMembers []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(blueprintObject["members"], &blueprintMembers))
	blueprintMembers[0]["binding_id"], err = json.Marshal(binding.ID)
	require.NoError(t, err)
	blueprintObject["members"], err = json.Marshal(blueprintMembers)
	require.NoError(t, err)
	blueprintConfig, err = json.Marshal(blueprintObject)
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Review Team",
		Config: blueprintConfig,
	})
	require.NoError(t, err)
	_, blueprintRevision, err := store.PublishTeamDefinition(ctx, team.TeamDefinitionBlueprintRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "alice",
	})
	require.NoError(t, err)
	plan, planRevision, err := store.CompileTeamPlan(ctx, team.TeamPlanCompileRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", BlueprintID: definition.ID,
		BlueprintVersion: blueprintRevision.Version, Goal: "Review this change",
		IdempotencyKey: "compile-review-plan", CreatedBy: "alice",
	})
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", PlanID: plan.ID,
		PlanRevision: planRevision.Revision, Goal: "Review this change",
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
	require.Contains(t, preflightRecorder.Body.String(), `"ready":false`, "read-only Preflight must not create Sessions")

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

	roster, err := store.ListTeammates(ctx, started.Run.LegacyTeamID)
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
