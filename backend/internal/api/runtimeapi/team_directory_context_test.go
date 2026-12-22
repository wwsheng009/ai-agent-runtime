package runtimeapi

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestAvailableTeamDirectoryForAgentChatUsesTrustedWorkspaceIdentity(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-directory.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	createPublishedTeam := func(ownerID, workspaceID, name string) *team.TeamTemplate {
		t.Helper()
		definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
			OwnerID: ownerID, WorkspaceID: workspaceID,
			Name: name, Description: "Review code changes.",
			Config: runtimeTemplateConfig(),
		})
		require.NoError(t, err)
		_, _, err = store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
			OwnerID: ownerID, WorkspaceID: workspaceID, TemplateID: definition.ID,
			ExpectedVersion: 1, CreatedBy: ownerID,
		})
		require.NoError(t, err)
		return definition
	}
	aliceTeam := createPublishedTeam("alice", "workspace-a", "Alice Review Team")
	bobTeam := createPublishedTeam("bob", "workspace-b", "Bob Private Team")

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-key": {UserID: "alice", WorkspaceID: "workspace-a"},
			"bob-key":   {UserID: "bob", WorkspaceID: "workspace-b"},
		},
	})

	request := httptest.NewRequest("POST", "/api/agent/chat?user_id=bob&workspace_id=workspace-b", nil)
	request.Header.Set("X-API-Key", "alice-key")
	available, ok := handler.availableTeamDirectoryForAgentChat(ctx, request)
	require.True(t, ok)
	require.Len(t, available, 1)
	require.Equal(t, aliceTeam.ID, available[0].TemplateID)
	require.Equal(t, "Alice Review Team", available[0].Name)

	untrustedOnly := httptest.NewRequest("POST", "/api/agent/chat?user_id=alice&workspace_id=workspace-a", nil)
	_, ok = handler.availableTeamDirectoryForAgentChat(ctx, untrustedOnly)
	require.False(t, ok, "caller-controlled query values must not select a Team workspace")

	bobRequest := httptest.NewRequest("POST", "/api/agent/chat", nil)
	bobRequest.Header.Set("X-API-Key", "bob-key")
	bobAvailable, ok := handler.availableTeamDirectoryForAgentChat(ctx, bobRequest)
	require.True(t, ok)
	require.Len(t, bobAvailable, 1)
	require.NotEqual(t, available[0].TemplateID, bobAvailable[0].TemplateID)

	validReference := &team.TeamReference{
		TemplateID:  available[0].TemplateID,
		TemplateKey: available[0].TemplateKey,
		Version:     available[0].Version,
	}
	validated, err := handler.validateTeamReferenceForAgentChat(request, validReference)
	require.NoError(t, err)
	require.Equal(t, validReference, validated)

	foreignReference := &team.TeamReference{
		TemplateID:  bobTeam.ID,
		TemplateKey: available[0].TemplateKey,
		Version:     available[0].Version,
	}
	_, err = handler.validateTeamReferenceForAgentChat(request, foreignReference)
	require.Error(t, err, "an ID from another owner/workspace must be rejected")

	wrongKey := *validReference
	wrongKey.TemplateKey = "different-team"
	_, err = handler.validateTeamReferenceForAgentChat(request, &wrongKey)
	require.Error(t, err, "the published revision's Blueprint key must match")

	wrongVersion := *validReference
	wrongVersion.Version++
	_, err = handler.validateTeamReferenceForAgentChat(request, &wrongVersion)
	require.Error(t, err, "a stale/unpublished revision must be rejected")

	_, err = handler.validateTeamReferenceForAgentChat(untrustedOnly, validReference)
	require.Error(t, err, "query identity is not an authenticated Team principal")

	commandRequest := httptest.NewRequest(
		"POST",
		"/api/runtime/sessions/session-team-ref/runtime/commands",
		strings.NewReader(`{
			"type":"submit_prompt",
			"prompt":"use selected team",
			"team_ref":{
				"template_id":"`+bobTeam.ID+`",
				"template_key":"review-team",
				"version":1
			}
		}`),
	)
	commandRequest.Header.Set("X-API-Key", "alice-key")
	commandRequest = mux.SetURLVars(commandRequest, map[string]string{"id": "session-team-ref"})
	commandRecorder := httptest.NewRecorder()
	handler.SubmitSessionRuntimeCommand(commandRecorder, commandRequest)
	require.Equal(t, 400, commandRecorder.Code, commandRecorder.Body.String())
	require.Contains(t, commandRecorder.Body.String(), "team_ref must identify a published Team Template")

	directoryRequest := httptest.NewRequest(
		"GET",
		"/api/runtime/team-directory?limit=1000",
		nil,
	)
	directoryRequest.Header.Set("X-API-Key", "alice-key")
	directoryRecorder := httptest.NewRecorder()
	handler.ListTeamDirectory(directoryRecorder, directoryRequest)
	require.Equal(t, 200, directoryRecorder.Code, directoryRecorder.Body.String())
	require.Contains(t, directoryRecorder.Body.String(), `"limit":100`)
}

func TestBuildAgentContextMessagesIncludesAvailableTeamsAsRequestContext(t *testing.T) {
	available := []team.AvailableTeam{{
		TemplateID:  "definition-review",
		TemplateKey: "review-team",
		Version:     3,
		Name:        "Review Team",
		Capability:  "Assess regression risks.",
		Members: []team.AvailableTeamMember{
			{MemberKey: "lead", RoleName: "Reviewer", Lead: true},
		},
		GoalTemplate:     "Review {{user_goal}}",
		RequiresApproval: true,
	}}
	contextValues := map[string]interface{}{
		agentContextAvailableTeamsKey: available,
		agentContextSelectedTeamKey: team.TeamReference{
			TemplateID:  "definition-review",
			TemplateKey: "review-team",
			Version:     3,
		},
	}
	messages := buildAgentContextMessages(contextValues, nil)
	require.NotEmpty(t, messages)
	var directoryMessage string
	for _, message := range messages {
		if strings.Contains(message.Content, "<available_teams>") {
			directoryMessage = message.Content
			break
		}
	}
	require.NotEmpty(t, directoryMessage)
	require.Contains(t, directoryMessage, `"template_id": "definition-review"`)
	require.Contains(t, directoryMessage, `"version": 3`)
	var selectedTeamMessage string
	for _, message := range messages {
		if strings.Contains(message.Content, "<selected_team_ref>") {
			selectedTeamMessage = message.Content
			break
		}
	}
	require.NotEmpty(t, selectedTeamMessage)
	summary := buildAgentContextSummary(contextValues)
	require.NotContains(t, summary, "available_teams",
		"the directory should be injected once as request context rather than duplicated in runtime summary")
	require.NotContains(t, summary, "selected_team_ref",
		"the one-turn Team selection must not be persisted as runtime context/history")
	history := []types.Message{*types.NewUserMessage("Which team fits this request?")}
	prepared := prependContextMessages(history, messages)
	stripped := stripLeadingContextMessages(prepared, messages)
	require.Len(t, stripped, 1)
	require.Equal(t, history[0].Content, stripped[0].Content,
		"request-scoped directory injection must not become durable chat history")

	empty := availableTeamsPromptMessage(map[string]interface{}{
		agentContextAvailableTeamsKey: []team.AvailableTeam{},
	})
	require.Contains(t, empty, "No published teams are available in this workspace.")
}

func TestSelectedTeamPromptMessageUsesStableReference(t *testing.T) {
	message := selectedTeamPromptMessageForReference(team.TeamReference{
		TemplateID:  "definition-review",
		TemplateKey: "review-team",
		Version:     3,
	})

	require.Contains(t, message, "template_id: definition-review")
	require.Contains(t, message, "template_key: review-team")
	require.Contains(t, message, "version: 3")
	require.Contains(t, message, "never both")
	require.Contains(t, message, "team_run_start still requires separate explicit user approval")
}
