package runtimeapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const (
	agentContextAvailableTeamsKey = "available_teams"
	agentContextSelectedTeamKey   = "selected_team_ref"
)

// ListTeamDirectory returns the bounded published-only projection consumed by
// the chat prompt and the @team composer menu.
func (h *Handler) ListTeamDirectory(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.trustedTeamIdentityForAgentChat(r)
	if !ok {
		writeTeamProductError(w, r, http.StatusUnauthorized, "TEAM_PRODUCT_IDENTITY_REQUIRED",
			"verified owner and workspace identity are required", "authentication", false)
		return
	}
	store := h.getTeamStore()
	directoryStore, directoryOK := store.(team.TeamTemplateDirectoryStore)
	blueprintStore, blueprintOK := store.(team.TeamTemplateRevisionStore)
	if !directoryOK || !blueprintOK || directoryStore == nil || blueprintStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_DIRECTORY_UNAVAILABLE",
			"published Team directory is unavailable", "unavailable", true)
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid limit", "validation", false)
		return
	}
	if limit <= 0 {
		limit = team.MaxAvailableTeamsLimit
	} else if limit > team.MaxAvailableTeamsLimit {
		limit = team.MaxAvailableTeamsLimit
	}
	available, err := team.LoadAvailableTeamDirectory(
		r.Context(), directoryStore, blueprintStore, identity.OwnerID, identity.WorkspaceID, limit,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"teams":      available,
		"count":      len(available),
		"limit":      limit,
		"request_id": teamProductRequestID(w, r),
	})
}

func (h *Handler) validateTeamReferenceForAgentChat(
	r *http.Request,
	reference *team.TeamReference,
) (*team.TeamReference, error) {
	if reference == nil {
		return nil, nil
	}
	identity, ok := h.trustedTeamIdentityForAgentChat(r)
	if !ok {
		return nil, team.ErrTeamDirectoryIdentity
	}
	reference.TemplateID = strings.TrimSpace(reference.TemplateID)
	reference.TemplateKey = strings.TrimSpace(reference.TemplateKey)
	if reference.TemplateID == "" || reference.TemplateKey == "" || reference.Version <= 0 {
		return nil, team.ErrTeamResourceInvalid
	}
	store := h.getTeamStore()
	definitions, definitionsOK := store.(team.TeamTemplateRunStore)
	blueprints, blueprintsOK := store.(team.TeamTemplateRevisionStore)
	if !definitionsOK || !blueprintsOK || definitions == nil || blueprints == nil {
		return nil, team.ErrTeamDirectoryUnavailable
	}
	definition, err := definitions.GetTeamTemplate(r.Context(), identity.OwnerID, reference.TemplateID)
	if err != nil {
		return nil, err
	}
	if definition == nil ||
		definition.OwnerID != identity.OwnerID ||
		definition.WorkspaceID != identity.WorkspaceID ||
		definition.Status != team.TeamTemplateStatusPublished ||
		definition.PublishedVersion != reference.Version ||
		definition.Version != reference.Version {
		return nil, team.ErrTeamTemplateVersionNotFound
	}
	revision, err := blueprints.GetTeamTemplateVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID, reference.TemplateID, reference.Version,
	)
	if err != nil {
		return nil, err
	}
	if revision == nil || !revision.Published || revision.Version != reference.Version {
		return nil, team.ErrTeamTemplateVersionNotFound
	}
	blueprint, _, err := team.TeamTemplateConfigFromJSON(revision.Config)
	if err != nil || blueprint == nil || blueprint.TemplateKey != reference.TemplateKey {
		return nil, team.ErrTeamTemplateVersionNotFound
	}
	validated := *reference
	return &validated, nil
}

// availableTeamDirectoryForAgentChat builds the model-visible catalog from the
// same trusted identity boundary as Team product APIs. Request body/query
// identity values are deliberately ignored; only configured credentials or
// the fixed single-user direct-loopback fallback may select a workspace.
func (h *Handler) availableTeamDirectoryForAgentChat(ctx context.Context, r *http.Request) ([]team.AvailableTeam, bool) {
	identity, ok := h.trustedTeamIdentityForAgentChat(r)
	if !ok {
		return nil, false
	}
	store := h.getTeamStore()
	directoryStore, directoryOK := store.(team.TeamTemplateDirectoryStore)
	blueprintStore, blueprintOK := store.(team.TeamTemplateRevisionStore)
	if !directoryOK || !blueprintOK || directoryStore == nil || blueprintStore == nil {
		return nil, false
	}
	available, err := team.LoadAvailableTeamDirectory(
		ctx,
		directoryStore,
		blueprintStore,
		identity.OwnerID,
		identity.WorkspaceID,
		team.DefaultAvailableTeamsLimit,
	)
	if err != nil {
		logger.Warnf("agent chat: available team directory lookup failed: %s", err)
		return nil, false
	}
	return available, true
}

func (h *Handler) trustedTeamIdentityForAgentChat(r *http.Request) (team.ProductIdentity, bool) {
	if h == nil || r == nil {
		return team.ProductIdentity{}, false
	}
	identity, ok := h.resolveTeamProductIdentity(r)
	if !ok && h.localSingleUserTeamIdentityAllowed(r) {
		identity = teamProductIdentity{
			OwnerID:     localSingleUserTeamOwnerID,
			WorkspaceID: localSingleUserTeamWorkspaceID,
		}
		ok = true
	}
	if !ok {
		return team.ProductIdentity{}, false
	}
	return team.ProductIdentity{
		OwnerID:     identity.OwnerID,
		WorkspaceID: identity.WorkspaceID,
	}, true
}

func availableTeamsPromptMessage(contextValues map[string]interface{}) string {
	if contextValues == nil {
		return ""
	}
	available, ok := contextValues[agentContextAvailableTeamsKey].([]team.AvailableTeam)
	if !ok {
		return ""
	}
	return strings.TrimSpace(team.RenderAvailableTeamsPrompt(available))
}

func selectedTeamPromptMessage(contextValues map[string]interface{}) string {
	if contextValues == nil {
		return ""
	}
	reference, ok := contextValues[agentContextSelectedTeamKey].(team.TeamReference)
	if !ok {
		return ""
	}
	return selectedTeamPromptMessageForReference(reference)
}

func selectedTeamPromptMessageForReference(reference team.TeamReference) string {
	return "The user explicitly selected this published Team Template for the current request:\n" +
		"<selected_team_ref>\n" +
		"template_id: " + reference.TemplateID + "\n" +
		"template_key: " + reference.TemplateKey + "\n" +
		"version: " + strconv.FormatInt(reference.Version, 10) + "\n" +
		"</selected_team_ref>\n" +
		"For this turn, use team_run_create with this team: pass exactly one lookup key (template_id or template_key, never both) together with version; do not substitute another team. Use the user's message as the run goal. Creating the draft does not start execution; team_run_start still requires separate explicit user approval."
}
