package runtimeapi

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func (h *Handler) teamRunEffectiveSettingsForLegacyTeam(ctx context.Context, legacyTeamID string) (*team.TeamRunEffectiveSettings, error) {
	if h == nil {
		return nil, nil
	}
	store := h.getTeamStore()
	reader, ok := store.(team.TeamRunEffectiveSettingsReader)
	if !ok || reader == nil {
		return nil, nil
	}
	return reader.TeamRunEffectiveSettingsForLegacyTeam(ctx, strings.TrimSpace(legacyTeamID))
}

func teamPolicyRetryLimit(settings *team.TeamRunEffectiveSettings) (int, bool) {
	if settings == nil || settings.Team.Policy.FailureHandling == nil ||
		settings.Team.Policy.FailureHandling.MaxRetries == nil {
		return 0, false
	}
	return *settings.Team.Policy.FailureHandling.MaxRetries, true
}

func teamPolicyMailboxBroadcastAllowed(settings *team.TeamRunEffectiveSettings) (bool, bool) {
	if settings == nil || settings.Team.Policy.Collaboration == nil ||
		settings.Team.Policy.Collaboration.MailboxBroadcastAllowed == nil {
		return true, false
	}
	return *settings.Team.Policy.Collaboration.MailboxBroadcastAllowed, true
}
