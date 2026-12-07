package commands

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestBuildLocalAvailableTeamsTurnMessageUsesLocalProductScope(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-directory.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	profileConfig, err := json.Marshal(team.TeammateProfile{
		SchemaVersion: 1,
		ProfileKey:    "reviewer",
		Name:          "Reviewer",
		RolePrompt:    "Review the requested change.",
	})
	require.NoError(t, err)
	profile, err := store.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace", CreatedBy: "local-user",
		Config: profileConfig,
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, team.TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "local-user", WorkspaceID: "local-workspace",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	blueprintConfig, err := json.Marshal(team.TeamBlueprint{
		SchemaVersion: 1,
		BlueprintKey:  "review-team",
		Name:          "Review Team",
		GoalTemplate:  "Review {{user_goal}}",
		LeadProfileRef: team.TeamBlueprintProfileReference{
			ProfileKey: "reviewer",
			Version:    1,
		},
		Members: []team.TeamBlueprintMember{{
			MemberKey:   "reviewer",
			DisplayName: "Reviewer",
			ProfileRef:  team.TeamBlueprintProfileReference{ProfileKey: "reviewer", Version: 1},
			Capacity:    1,
			Enabled:     true,
		}},
		Limits: team.TeamBlueprintLimits{MaxTeammates: 1, MaxTasks: 5},
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace",
		Name: "Review Team", Description: "Review code changes.", Config: blueprintConfig,
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamDefinition(ctx, team.TeamDefinitionBlueprintRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace",
		DefinitionID: definition.ID, ExpectedVersion: 1, CreatedBy: "local-user",
	})
	require.NoError(t, err)

	session := &ChatSession{
		RuntimeSession: &runtimechat.Session{ID: "chat-directory-test"},
		LocalRuntimeHost: &localChatRuntimeHost{
			TeamStore: store,
		},
	}
	message := buildLocalAvailableTeamsTurnMessage(ctx, session)
	require.NotNil(t, message)
	require.Contains(t, message.Content, "<available_teams>")
	require.Contains(t, message.Content, `"blueprint_key": "review-team"`)
	require.Contains(t, message.Content, `"definition_id": "`+definition.ID+`"`)
}
