package runtimehost

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// WithTeamSummarySession runs one independent synthesis when the actual lead
// rejects admission. Both hosts must use the same identity, isolation and purge
// rules, but retain their own actor submission/claim and result adapters.
func WithTeamSummarySession(ctx context.Context, manager *chat.SessionManager, hub *chat.SessionHub, leadID string,
	submit func(string, *chat.RunRouteOverride) (*team.SessionResult, error),
) (*team.SessionResult, error) {
	if manager == nil || hub == nil || submit == nil {
		return nil, fmt.Errorf("team summary session host is not configured")
	}
	lead, err := manager.GetMetadata(ctx, strings.TrimSpace(leadID))
	if err != nil {
		return nil, fmt.Errorf("load summary lead: %w", err)
	}
	parent := ExtractSessionContext(lead)
	if parent.UserID == "" {
		return nil, fmt.Errorf("team summary requires a lead session owner")
	}
	session, err := manager.Create(ctx, parent.UserID)
	if err != nil {
		return nil, err
	}
	defer cleanupTeamSummarySession(manager, hub, session.ID)

	// Do not clone history, system prompts, active Team bindings, permissions,
	// external-directory grants or arbitrary metadata from the busy session.
	for key, value := range map[string]string{
		sessionmeta.UsageTenantID: parent.TenantID, sessionmeta.UsageProjectID: parent.ProjectID,
		sessionmeta.WorkspacePath: parent.WorkspacePath,
		"team_run_workspace_id":   sessionmeta.String(lead.Metadata.Context, "team_run_workspace_id"),
		sessionmeta.ProviderName:  parent.RequestedProvider, sessionmeta.Model: parent.RequestedModel,
		sessionmeta.ReasoningEffort: parent.RequestedReasoningEffort,
	} {
		if value != "" {
			session.SetContext(key, value)
		}
	}
	session.SetContext(sessionmeta.DisableTools, true)
	if err := manager.Update(ctx, session); err != nil {
		return nil, fmt.Errorf("configure team summary session: %w", err)
	}
	return submit(session.ID, &chat.RunRouteOverride{
		Provider: parent.RequestedProvider, Model: parent.RequestedModel, ReasoningEffort: parent.RequestedReasoningEffort,
		DisableTools: true, DisableSkillRoute: true,
	})
}

func cleanupTeamSummarySession(manager *chat.SessionManager, hub *chat.SessionHub, id string) {
	// A canceled SubmitPrompt may return while its actor still owns writes.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hub.StopContext(ctx, id); err != nil {
		logger.Warnf("team.summary.session.stop_failed session_id=%s: %v", id, err)
		return
	}
	if err := manager.Delete(ctx, id); err != nil {
		logger.Warnf("team.summary.session.delete_failed session_id=%s: %v", id, err)
	}
}
