package runtimeapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gorilla/mux"

	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

const teamPlanInstructionLimit = 4096

type proposeTeamRunPlanAPIRequest struct {
	ExpectedVersion int64  `json:"expected_version"`
	Instruction     string `json:"instruction,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type handlerTeamPlanProposer struct {
	handler *Handler
}

func (p handlerTeamPlanProposer) ProposeTeamRunPlan(
	ctx context.Context,
	request toolbroker.TeamRunPlanProposeRequest,
) (*toolbroker.TeamRunPlanProposeResult, error) {
	if p.handler == nil {
		return nil, fmt.Errorf("Lead Plan proposer handler is unavailable")
	}
	return p.handler.ProposeTeamRunPlanForTool(ctx, request)
}

// ProposeTeamRunPlan asks the Lead model for a reviewable task graph for one
// goal-driven Run draft. It is read-only: the proposal is not applied, no
// Team/Task is projected, and no Run is started.
func (h *Handler) ProposeTeamRunPlan(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	var request proposeTeamRunPlanAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	instruction := strings.TrimSpace(request.Instruction)
	if utf8.RuneCountInString(instruction) > teamPlanInstructionLimit {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PLAN_INVALID",
			fmt.Sprintf("instruction must be at most %d characters", teamPlanInstructionLimit), "validation", false)
		return
	}
	if h.llmRuntime == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PLAN_UNAVAILABLE",
			"Lead planning requires a configured LLM runtime", "unavailable", true)
		return
	}
	provider, model, reasoningEffort, err := h.resolveTeamPlanRouteValues(
		request.Provider, request.Model, request.ReasoningEffort,
	)
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PLAN_ROUTE_UNAVAILABLE",
			err.Error(), "validation", false)
		return
	}
	requestID := teamProductRequestID(w, r)
	service := &runtimehost.LeadPlanProposalService{
		Store:      store,
		LLMRuntime: h.llmRuntime,
	}
	result, err := service.Propose(r.Context(), runtimehost.LeadPlanProposalServiceRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		RunID:           strings.TrimSpace(mux.Vars(r)["id"]),
		ExpectedVersion: request.ExpectedVersion,
		Instruction:     instruction,
		Provider:        provider,
		Model:           model,
		ReasoningEffort: reasoningEffort,
		RequestID:       requestID,
	})
	if err != nil {
		writeLeadPlanServiceError(w, r, err)
		return
	}
	payload := map[string]interface{}{
		"proposal":               result.Proposal,
		"valid":                  result.Valid,
		"findings":               result.Findings,
		"provenance":             result.Provenance,
		"base_run_version":       result.BaseRunVersion,
		"base_snapshot_checksum": result.BaseSnapshotChecksum,
		"capabilities":           h.teamRunPlanCapabilities(),
		"planner": map[string]interface{}{
			"adapter":        result.Adapter,
			"tools_enabled":  result.ToolsEnabled,
			"skills_enabled": result.SkillsEnabled,
			"persisted":      result.Persisted,
		},
		"request_id": result.RequestID,
	}
	if len(result.CanonicalProposal) > 0 {
		payload["canonical_proposal"] = result.CanonicalProposal
	}
	writeTeamProductJSON(w, http.StatusOK, payload)
}

func writeLeadPlanServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, team.ErrTeamRunNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_NOT_FOUND",
			"Team Run not found", "not_found", false)
	case errors.Is(err, team.ErrTeamRunNotEditable):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_NOT_EDITABLE",
			"Lead planning is only available for an unstarted Run draft", "conflict", false)
	case errors.Is(err, team.ErrTeamRunVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_VERSION_CONFLICT",
			"expected_version does not match the current Run version", "conflict", false)
	case errors.Is(err, runtimehost.ErrLeadPlanNotGoalDriven):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_NOT_GOAL_DRIVEN",
			"Lead planning requires a goal_driven Team Template", "conflict", false)
	case errors.Is(err, team.ErrLeadPlanSessionContractInvalid):
		writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_PLAN_RESPONSE_INVALID",
			"Lead Plan model response violated the session contract: "+truncateComposerError(err), "validation", false)
	case errors.Is(err, runtimehost.ErrLeadPlanUnavailable):
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PLAN_UNAVAILABLE",
			"Lead Plan service is unavailable", "unavailable", true)
	default:
		logger.Warnf("lead plan generation failed request=%s: %v", teamProductRequestID(w, r), err)
		writeTeamProductError(w, r, http.StatusBadGateway, "TEAM_PLAN_GENERATION_FAILED",
			"Lead Plan model generation failed", "unavailable", true)
	}
}

func (h *Handler) resolveTeamPlanRouteValues(
	requestedProvider, requestedModel, requestedReasoning string,
) (string, string, string, error) {
	runtimeConfig := h.resolveRuntimeConfig(UsageScope{})
	provider := strings.TrimSpace(requestedProvider)
	model := strings.TrimSpace(requestedModel)
	reasoningEffort := strings.TrimSpace(requestedReasoning)
	if runtimeConfig != nil {
		provider = firstNonEmptyAPIString(provider, runtimeConfig.Agent.DefaultProvider)
		model = firstNonEmptyAPIString(model, runtimeConfig.Agent.DefaultModel)
	}
	provider = firstNonEmptyAPIString(provider, h.llmRuntime.DefaultProvider())
	model = firstNonEmptyAPIString(model, h.llmRuntime.DefaultModel())
	if reasoningEffort == "" {
		if cfg := h.aicliConfigSnapshot(); cfg != nil && cfg.AICLI != nil && cfg.AICLI.Chat != nil {
			reasoningEffort = strings.TrimSpace(cfg.AICLI.Chat.ReasoningEffort)
		}
	}
	reasoningEffort = firstNonEmptyAPIString(reasoningEffort, "medium")
	catalog := modelrouting.NewRuntimeCatalog(h.llmRuntime)
	if provider == "" {
		return "", "", "", fmt.Errorf("provider is required when no default provider is configured")
	}
	resolvedProvider := strings.TrimSpace(catalog.ResolveProviderName(provider))
	if resolvedProvider == "" {
		return "", "", "", fmt.Errorf("provider %q is not configured", provider)
	}
	provider = resolvedProvider
	if model == "" {
		model = strings.TrimSpace(catalog.DefaultModel(provider))
	}
	if model == "" {
		return "", "", "", fmt.Errorf("provider %q has no model for Lead planning", provider)
	}
	if supported, known := catalog.SupportsModel(provider, model); known && !supported {
		return "", "", "", fmt.Errorf("model %q is not available for provider %q", model, provider)
	}
	return provider, model, reasoningEffort, nil
}

// ProposeTeamRunPlanForTool adapts the shared read-only Lead Plan service to
// the chat tool surface. Owner/workspace identity comes from the trusted turn
// context; the model cannot choose another scope.
func (h *Handler) ProposeTeamRunPlanForTool(
	ctx context.Context,
	request toolbroker.TeamRunPlanProposeRequest,
) (*toolbroker.TeamRunPlanProposeResult, error) {
	identity, ok := team.ProductIdentityFromContext(ctx)
	if !ok {
		return nil, fmt.Errorf("trusted Team product identity is unavailable for this turn")
	}
	if h == nil || h.llmRuntime == nil {
		return nil, fmt.Errorf("Lead planning requires a configured LLM runtime")
	}
	store, ok := h.getTeamStore().(team.TeamTemplateRunStore)
	if !ok || store == nil {
		return nil, fmt.Errorf("Team Template/Run resources are unavailable")
	}
	provider, model, reasoningEffort, err := h.resolveTeamPlanRouteValues(
		request.Provider, request.Model, request.ReasoningEffort,
	)
	if err != nil {
		return nil, err
	}
	service := &runtimehost.LeadPlanProposalService{
		Store:      store,
		LLMRuntime: h.llmRuntime,
	}
	result, err := service.Propose(ctx, runtimehost.LeadPlanProposalServiceRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		RunID:           strings.TrimSpace(request.RunID),
		ExpectedVersion: request.ExpectedVersion,
		Instruction:     strings.TrimSpace(request.Instruction),
		Provider:        provider,
		Model:           model,
		ReasoningEffort: reasoningEffort,
		RequestID:       strings.TrimSpace(request.RequestID),
	})
	if err != nil {
		return nil, err
	}
	return &toolbroker.TeamRunPlanProposeResult{
		Operation:            toolbroker.ToolTeamRunPlanPropose,
		RunID:                strings.TrimSpace(request.RunID),
		BaseRunVersion:       result.BaseRunVersion,
		BaseSnapshotChecksum: result.BaseSnapshotChecksum,
		Proposal:             result.Proposal,
		CanonicalProposal:    result.CanonicalProposal,
		Valid:                result.Valid,
		Findings:             result.Findings,
		Provenance:           result.Provenance,
		ProposalHash:         result.Proposal.ContentHash,
		Planner: map[string]interface{}{
			"adapter":        result.Adapter,
			"tools_enabled":  result.ToolsEnabled,
			"skills_enabled": result.SkillsEnabled,
			"persisted":      result.Persisted,
		},
		Capabilities: h.teamRunPlanCapabilities(),
		RequestID:    result.RequestID,
	}, nil
}
