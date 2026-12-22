package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type localTeamPlanProposer struct {
	host *localChatRuntimeHost
}

func (p *localTeamPlanProposer) ProposeTeamRunPlan(
	ctx context.Context,
	request toolbroker.TeamRunPlanProposeRequest,
) (*toolbroker.TeamRunPlanProposeResult, error) {
	if p == nil || p.host == nil || p.host.TeamStore == nil || p.host.Bootstrap == nil {
		return nil, fmt.Errorf("local Lead Plan proposer is unavailable")
	}
	identity, ok := team.ProductIdentityFromContext(ctx)
	if !ok {
		return nil, fmt.Errorf("trusted Team product identity is unavailable for this turn")
	}
	store, ok := p.host.TeamStore.(team.TeamTemplateRunStore)
	if !ok || store == nil {
		return nil, fmt.Errorf("Team Template/Run resources are unavailable")
	}
	llmRuntime := p.host.Bootstrap.LLMRuntime()
	if llmRuntime == nil {
		return nil, fmt.Errorf("Lead planning requires a configured LLM runtime")
	}
	service := &runtimehost.LeadPlanProposalService{
		Store:      store,
		LLMRuntime: llmRuntime,
		RouteResolver: func(_ context.Context, provider, model, reasoning string) (string, string, string, error) {
			provider = strings.TrimSpace(provider)
			model = strings.TrimSpace(model)
			reasoning = strings.TrimSpace(reasoning)
			if provider == "" && p.host.RuntimeConfig != nil {
				provider = strings.TrimSpace(p.host.RuntimeConfig.Agent.DefaultProvider)
			}
			if model == "" && p.host.RuntimeConfig != nil {
				model = strings.TrimSpace(p.host.RuntimeConfig.Agent.DefaultModel)
			}
			if provider == "" {
				provider = strings.TrimSpace(llmRuntime.DefaultProvider())
			}
			if model == "" {
				model = strings.TrimSpace(llmRuntime.DefaultModel())
			}
			if reasoning == "" {
				reasoning = "medium"
			}
			catalog := modelrouting.NewRuntimeCatalog(llmRuntime)
			resolvedProvider := strings.TrimSpace(catalog.ResolveProviderName(provider))
			if resolvedProvider == "" {
				return "", "", "", fmt.Errorf("provider %q is not configured", provider)
			}
			if model == "" {
				model = strings.TrimSpace(catalog.DefaultModel(resolvedProvider))
			}
			if model == "" {
				return "", "", "", fmt.Errorf("provider %q has no model for Lead planning", resolvedProvider)
			}
			if supported, known := catalog.SupportsModel(resolvedProvider, model); known && !supported {
				return "", "", "", fmt.Errorf("model %q is not available for provider %q", model, resolvedProvider)
			}
			return resolvedProvider, model, reasoning, nil
		},
	}
	result, err := service.Propose(ctx, runtimehost.LeadPlanProposalServiceRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		RunID:           strings.TrimSpace(request.RunID),
		ExpectedVersion: request.ExpectedVersion,
		Instruction:     strings.TrimSpace(request.Instruction),
		Provider:        strings.TrimSpace(request.Provider),
		Model:           strings.TrimSpace(request.Model),
		ReasoningEffort: strings.TrimSpace(request.ReasoningEffort),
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
		Capabilities: map[string]string{"planner_compile": "supported"},
		RequestID:    result.RequestID,
	}, nil
}
