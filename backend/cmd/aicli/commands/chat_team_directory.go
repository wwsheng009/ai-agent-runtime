package commands

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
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
	directoryStore, directoryOK := store.(team.TeamTemplateDirectoryStore)
	blueprintStore, blueprintOK := store.(team.TeamTemplateRevisionStore)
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
	codex := session.Provider.Codex
	protocol := session.Provider.GetProtocol()
	// Gemini folds a trailing system message into the latest user parts.
	// Use the leading instruction slot instead, including on resumed turns.
	if protocol == "gemini" || (protocol == "codex" && codex.Websocket.IncrementalEnabled() &&
		llm.CodexWebSocketEnabled(codex, session.Model, chatSessionModelCapabilities(session), false)) {
		// Rebuild on every turn, but place the directory with the other
		// prompt-only instructions. A changed directory invalidates the
		// continuation through the normal instructions comparison.
		return prompt.NewInstructionMessage(runtimetypes.InstructionScopeSession, "team_directory", content)
	}
	return runtimetypes.NewSystemMessage(content)
}
