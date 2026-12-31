package commands

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestBuildLocalAvailableTeamsTurnMessageUsesLocalProductScope(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-directory.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	templateConfig, err := json.Marshal(team.TeamTemplateConfig{
		SchemaVersion: 1,
		TemplateKey:   "review-team",
		Name:          "Review Team",
		GoalTemplate:  "Review {{user_goal}}",
		Lead: agentdef.RoleSpec{
			SchemaVersion: 1,
			Name:          "Review Lead",
			RolePrompt:    "Lead the review.",
		},
		Members: []team.TeamTemplateMember{{
			MemberKey:   "reviewer",
			DisplayName: "Reviewer",
			Role: agentdef.RoleSpec{
				SchemaVersion: 1,
				Name:          "Reviewer",
				RolePrompt:    "Review the requested change.",
			},
			Capacity: 1,
			Enabled:  true,
		}},
		Limits: team.TeamTemplateLimits{MaxTeammates: 1, MaxTasks: 5},
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace",
		Name: "Review Team", Description: "Review code changes.", Config: templateConfig,
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace",
		TemplateID: definition.ID, ExpectedVersion: 1, CreatedBy: "local-user",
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
	require.Contains(t, message.Content, `"template_key": "review-team"`)
	require.Contains(t, message.Content, `"template_id": "`+definition.ID+`"`)
	require.Empty(t, types.InstructionScopeOf(*message))
	session.Provider.Protocol = "gemini"
	gemini := buildLocalAvailableTeamsTurnMessage(ctx, session)
	require.NotNil(t, gemini)
	require.Equal(t, message.Content, gemini.Content)
	require.Equal(t, types.InstructionScopeSession, types.InstructionScopeOf(*gemini))
	require.Equal(t, "team_directory", types.InstructionSourceOf(*gemini))
	enabled := true
	session.Provider.Protocol = "codex"
	require.Equal(t, types.InstructionScopeSession, types.InstructionScopeOf(*buildLocalAvailableTeamsTurnMessage(ctx, session)))
	session.Provider.Codex.SupportsWebsockets = &enabled
	stable := buildLocalAvailableTeamsTurnMessage(ctx, session)
	require.NotNil(t, stable)
	require.Equal(t, message.Content, stable.Content)
	require.Equal(t, types.InstructionScopeSession, types.InstructionScopeOf(*stable))
	require.Equal(t, "team_directory", types.InstructionSourceOf(*stable))
	disabled := false
	session.Provider.Codex.Websocket.Reuse = &disabled
	require.Equal(t, types.InstructionScopeSession, types.InstructionScopeOf(*buildLocalAvailableTeamsTurnMessage(ctx, session)))
}
