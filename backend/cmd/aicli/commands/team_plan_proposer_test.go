package commands

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	runtimebootstrap "github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type localLeadPlanTestProvider struct {
	mu              sync.Mutex
	content         string
	requests        []*runtimellm.LLMRequest
	configuredModel map[string]bool
}

func (p *localLeadPlanTestProvider) Name() string { return "local-lead-provider" }

func (p *localLeadPlanTestProvider) Call(_ context.Context, req *runtimellm.LLMRequest) (*runtimellm.LLMResponse, error) {
	p.mu.Lock()
	if req != nil {
		p.requests = append(p.requests, req)
	}
	content := p.content
	p.mu.Unlock()
	return &runtimellm.LLMResponse{Content: content, Model: req.Model}, nil
}

func (p *localLeadPlanTestProvider) Stream(context.Context, *runtimellm.LLMRequest) (<-chan runtimellm.StreamChunk, error) {
	return nil, errors.New("unexpected stream call")
}

func (p *localLeadPlanTestProvider) CountTokens(text string) int { return len(text) / 4 }

func (p *localLeadPlanTestProvider) GetCapabilities() *runtimellm.ModelCapabilities {
	return &runtimellm.ModelCapabilities{MaxContextTokens: 128000, SupportsStreaming: true}
}

func (p *localLeadPlanTestProvider) CheckHealth(context.Context) error { return nil }

func (p *localLeadPlanTestProvider) ConfiguredModelAvailability(model string) (bool, bool) {
	if p.configuredModel == nil {
		return false, false
	}
	supported, configured := p.configuredModel[model]
	return supported, configured
}

func localLeadPlanValidContent(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(map[string]interface{}{
		"schema_version": 1,
		"plan_config": map[string]interface{}{
			"tasks": []map[string]interface{}{
				{
					"id": "review.backend", "task_key": "backend", "phase_key": "review", "phase_name": "Review",
					"role": "backend", "assignee": "backend", "goal": "Review the backend change",
					"deliverables": []string{"findings"}, "required": true, "priority": 2,
				},
				{
					"id": "review.integrate", "task_key": "integrate", "phase_key": "review", "phase_name": "Review",
					"role": "lead", "assignee": "lead", "goal": "Integrate the review findings",
					"depends_on": []string{"review.backend"}, "required": true, "priority": 1,
				},
			},
			"limits": map[string]interface{}{
				"max_tasks": 10, "max_dynamic_tasks": 0, "max_fix_cycles": 0, "max_replan_cycles": 0,
			},
		},
		"rationale": []string{"One member reviews and the Lead integrates."},
		"questions": []string{},
	})
	require.NoError(t, err)
	return string(raw)
}

func newLocalLeadPlanFixture(t *testing.T) (*localChatRuntimeHost, *team.TeamRun, *localLeadPlanTestProvider) {
	t.Helper()
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "local-lead-plan.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	templateConfig, err := json.Marshal(map[string]interface{}{
		"schema_version": 1,
		"template_key":   "goal-review-team",
		"name":           "Goal Review Team",
		"goal_template":  "{{user_goal}}",
		"planning_mode":  team.TeamTemplatePlanningModeGoalDriven,
		"lead": map[string]interface{}{
			"schema_version": 1,
			"name":           "Engineer Lead",
			"role_prompt":    "Work as a focused Team member.",
		},
		"members": []interface{}{
			map[string]interface{}{
				"member_key":   "backend",
				"display_name": "Backend Reviewer",
				"role": map[string]interface{}{
					"schema_version": 1,
					"name":           "Backend Reviewer",
					"role_prompt":    "Work as a focused Team member.",
				},
				"capacity": 1,
				"enabled":  true,
			},
		},
		"limits": map[string]interface{}{
			"max_teammates":     2,
			"max_tasks":         10,
			"max_replan_cycles": 0,
		},
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace", Name: "Goal Review Team", Config: templateConfig,
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "local-user",
	})
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "local-user", WorkspaceID: "local-workspace", SourceSessionID: "session-1",
		RequestedBy: "local-user", TemplateID: definition.ID,
		ExpectedTemplateVersion: definition.Version, Goal: "Review the backend change",
		IdempotencyKey: "create-goal-run", RequestID: "create-goal-run-request",
	})
	require.NoError(t, err)

	bootstrapManager, err := runtimebootstrap.NewManager(&runtimebootstrap.Options{
		Config: runtimecfg.DefaultRuntimeConfig(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = bootstrapManager.Stop() })
	provider := &localLeadPlanTestProvider{content: localLeadPlanValidContent(t)}
	require.NoError(t, bootstrapManager.LLMRuntime().RegisterProvider(provider.Name(), provider))
	require.NoError(t, bootstrapManager.LLMRuntime().RegisterProviderAlias("local-lead-model", provider.Name()))

	host := &localChatRuntimeHost{
		Bootstrap:     bootstrapManager,
		RuntimeConfig: runtimecfg.DefaultRuntimeConfig(),
		TeamStore:     store,
	}
	return host, run, provider
}

func TestLocalTeamPlanProposerReturnsReadOnlyLeadProposal(t *testing.T) {
	host, run, provider := newLocalLeadPlanFixture(t)
	ctx := team.WithProductIdentity(context.Background(), team.ProductIdentity{
		OwnerID: "local-user", WorkspaceID: "local-workspace",
	})
	result, err := (&localTeamPlanProposer{host: host}).ProposeTeamRunPlan(ctx, toolbroker.TeamRunPlanProposeRequest{
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		Instruction:     "Focus on interface compatibility.",
		Provider:        "local-lead-provider",
		Model:           "local-lead-model",
		ReasoningEffort: "medium",
		RequestID:       "cli-lead-plan-1",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Valid, result.Findings)
	require.Empty(t, result.Findings)
	require.Equal(t, toolbroker.ToolTeamRunPlanPropose, result.Operation)
	require.Equal(t, team.LeadPlanGoalDrivenWorkflowKey, result.Proposal.PlanConfig.WorkflowKey)
	require.Equal(t, run.Goal, result.Proposal.PlanConfig.Goal)
	require.Equal(t, team.LeadPlanProposalContentHash(result.Proposal), result.ProposalHash)
	require.Equal(t, "supported", result.Capabilities["planner_compile"])
	require.Equal(t, false, result.Planner["tools_enabled"])
	require.Equal(t, false, result.Planner["skills_enabled"])
	require.Equal(t, false, result.Planner["persisted"])
	require.Len(t, result.Proposal.PlanConfig.Tasks, 2)

	provider.mu.Lock()
	requests := append([]*runtimellm.LLMRequest(nil), provider.requests...)
	provider.mu.Unlock()
	require.Len(t, requests, 1)
	require.Empty(t, requests[0].Tools)
	require.True(t, requests[0].Stream)
	require.Contains(t, requests[0].Messages[1].Content, "Focus on interface compatibility.")

	unchanged, err := host.TeamStore.(*team.SQLiteStore).GetTeamRun(context.Background(), "local-user", run.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), unchanged.Version)
	require.Equal(t, run.SnapshotChecksum, unchanged.SnapshotChecksum)
	require.Equal(t, team.TeamRunStatusDraft, unchanged.Status)
}

func TestLocalTeamPlanProposerRejectsUnsupportedConfiguredModel(t *testing.T) {
	host, run, provider := newLocalLeadPlanFixture(t)
	provider.configuredModel = map[string]bool{"local-lead-model": false}
	ctx := team.WithProductIdentity(context.Background(), team.ProductIdentity{
		OwnerID: "local-user", WorkspaceID: "local-workspace",
	})
	result, err := (&localTeamPlanProposer{host: host}).ProposeTeamRunPlan(ctx, toolbroker.TeamRunPlanProposeRequest{
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		Provider:        "local-lead-provider",
		Model:           "local-lead-model",
		RequestID:       "cli-lead-plan-unsupported",
	})
	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), "not available")
	require.Empty(t, provider.requests, "unsupported model must be rejected before the provider is called")
}
