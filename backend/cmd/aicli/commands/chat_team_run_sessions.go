package commands

import (
	"context"
	"fmt"
	"strings"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

const (
	localTeamRunSessionIDContext        = "team_run_id"
	localTeamRunSessionMemberContext    = "team_run_member_key"
	localTeamRunSessionSlotContext      = "team_run_slot_path"
	localTeamRunSessionWorkspaceContext = "team_run_workspace_id"
)

// attachLocalTeamRunSessionProvisioner wires the same server-side S3 boundary
// into the local aicli host. The Team store remains the owner of snapshot/CAS
// updates; the chat SessionManager remains the owner of Session persistence.
func attachLocalTeamRunSessionProvisioner(store team.Store, manager *runtimechat.SessionManager) {
	if store == nil || manager == nil {
		return
	}
	configurer, ok := store.(team.TeamRunSessionProvisionerConfigurer)
	if !ok || configurer == nil {
		return
	}
	configurer.SetTeamRunSessionProvisioner(&localTeamRunSessionProvisioner{manager: manager})
}

type localTeamRunSessionProvisioner struct {
	manager *runtimechat.SessionManager
}

func (p *localTeamRunSessionProvisioner) ProvisionTeamRunSession(
	ctx context.Context,
	request team.TeamRunSessionProvisionRequest,
) (string, error) {
	result, err := p.ProvisionTeamRunSessionWithResult(ctx, request)
	return result.SessionID, err
}

func (p *localTeamRunSessionProvisioner) ProvisionTeamRunSessionWithResult(
	ctx context.Context,
	request team.TeamRunSessionProvisionRequest,
) (team.TeamRunSessionProvisionResult, error) {
	if p == nil || p.manager == nil {
		return team.TeamRunSessionProvisionResult{}, fmt.Errorf("Team Run session provisioner is not configured")
	}
	ownerID := strings.TrimSpace(request.OwnerID)
	if strings.TrimSpace(request.UserID) != "" {
		ownerID = strings.TrimSpace(request.UserID)
	}
	if ownerID == "" {
		return team.TeamRunSessionProvisionResult{}, fmt.Errorf("trusted owner identity is required to create a Team Run Session")
	}
	if existing := findLocalProvisionedTeamRunSession(ctx, p.manager, request, ownerID); existing != nil {
		return team.TeamRunSessionProvisionResult{SessionID: existing.ID, Created: false}, nil
	}
	session, err := p.manager.CreateSession(ctx, ownerID)
	if err != nil {
		return team.TeamRunSessionProvisionResult{}, err
	}
	session.UpdateTitle(localFirstNonEmpty(request.DisplayName, request.Role, "Team member"))
	session.SetContext(localTeamRunSessionIDContext, strings.TrimSpace(request.RunID))
	session.SetContext(localTeamRunSessionMemberContext, strings.TrimSpace(request.MemberKey))
	session.SetContext(localTeamRunSessionSlotContext, strings.TrimSpace(request.SlotPath))
	session.SetContext(localTeamRunSessionWorkspaceContext, strings.TrimSpace(request.WorkspaceID))
	if profile := strings.TrimSpace(request.MemberKey); profile != "" {
		session.SetContext(toolbroker.AgentSessionContextAgentType, profile)
	}
	if snapshot := strings.TrimSpace(request.RoleSnapshotJSON); snapshot != "" {
		session.SetContext(toolbroker.AgentSessionContextRoleSnapshot, snapshot)
		session.SetContext(toolbroker.AgentSessionContextRolePromptExternal, true)
	}
	if err := p.manager.Update(ctx, session); err != nil {
		_ = p.manager.Delete(context.Background(), session.ID)
		return team.TeamRunSessionProvisionResult{}, err
	}
	return team.TeamRunSessionProvisionResult{SessionID: session.ID, Created: true}, nil
}

func (p *localTeamRunSessionProvisioner) ReleaseTeamRunSession(ctx context.Context, sessionID string) error {
	if p == nil || p.manager == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	return p.manager.Delete(ctx, sessionID)
}

func findLocalProvisionedTeamRunSession(
	ctx context.Context,
	manager *runtimechat.SessionManager,
	request team.TeamRunSessionProvisionRequest,
	userID string,
) *runtimechat.Session {
	if manager == nil {
		return nil
	}
	sessions, err := manager.List(ctx, strings.TrimSpace(userID))
	if err != nil {
		return nil
	}
	for _, session := range sessions {
		if session == nil || localSessionContextString(session, localTeamRunSessionIDContext) != strings.TrimSpace(request.RunID) ||
			localSessionContextString(session, localTeamRunSessionMemberContext) != strings.TrimSpace(request.MemberKey) ||
			localSessionContextString(session, localTeamRunSessionSlotContext) != strings.TrimSpace(request.SlotPath) ||
			localSessionContextString(session, localTeamRunSessionWorkspaceContext) != strings.TrimSpace(request.WorkspaceID) {
			continue
		}
		return session
	}
	return nil
}

func localFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if text := strings.TrimSpace(value); text != "" {
			return text
		}
	}
	return ""
}
