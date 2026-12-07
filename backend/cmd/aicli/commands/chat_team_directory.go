package commands

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	localChatTeamOwnerID     = "local-user"
	localChatTeamWorkspaceID = "local-workspace"
)

// buildLocalAvailableTeamsTurnMessage keeps the directory request-scoped. The
// durable CLI system prompt is provider-cache-stable and must not be rewritten
// whenever a Definition is published or archived.
func buildLocalAvailableTeamsTurnMessage(ctx context.Context, session *ChatSession) *runtimetypes.Message {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.TeamStore == nil {
		return nil
	}
	store := session.LocalRuntimeHost.TeamStore
	directoryStore, directoryOK := store.(team.TeamDefinitionDirectoryStore)
	blueprintStore, blueprintOK := store.(team.TeamDefinitionBlueprintStore)
	if !directoryOK || !blueprintOK || directoryStore == nil || blueprintStore == nil {
		return nil
	}
	available, err := team.LoadAvailableTeamDirectory(
		ctx,
		directoryStore,
		blueprintStore,
		localChatTeamOwnerID,
		localChatTeamWorkspaceID,
		team.DefaultAvailableTeamsLimit,
	)
	if err != nil {
		return nil
	}
	content := strings.TrimSpace(team.RenderAvailableTeamsPrompt(available))
	if content == "" {
		return nil
	}
	return runtimetypes.NewSystemMessage(content)
}
