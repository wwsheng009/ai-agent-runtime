package runtimeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type leadPlanAPIProvider struct {
	mu       sync.Mutex
	requests []*llm.LLMRequest
	content  string
	err      error
}

func (p *leadPlanAPIProvider) Name() string { return "lead-plan-api-provider" }

func (p *leadPlanAPIProvider) setContent(content string) {
	p.mu.Lock()
	p.content = content
	p.mu.Unlock()
}

func (p *leadPlanAPIProvider) Call(_ context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	content, err := p.content, p.err
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &llm.LLMResponse{Content: content, Model: req.Model}, nil
}

func (p *leadPlanAPIProvider) Stream(context.Context, *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, errors.New("unexpected stream call")
}

func (p *leadPlanAPIProvider) CountTokens(text string) int { return len(text) / 4 }

func (p *leadPlanAPIProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{MaxContextTokens: 128000, SupportsStreaming: true}
}

func (p *leadPlanAPIProvider) CheckHealth(context.Context) error { return nil }

func (p *leadPlanAPIProvider) capturedRequests() []*llm.LLMRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*llm.LLMRequest(nil), p.requests...)
}

type leadPlanAPIFixture struct {
	store    *team.SQLiteStore
	run      *team.TeamRun
	handler  *Handler
	router   *mux.Router
	provider *leadPlanAPIProvider
}

func goalDrivenTemplateConfig() json.RawMessage {
	raw, err := json.Marshal(map[string]interface{}{
		"schema_version": 1,
		"template_key":   "goal-review-team",
		"name":           "Goal Review Team",
		"goal_template":  "{{user_goal}}",
		"planning_mode":  team.TeamTemplatePlanningModeGoalDriven,
		"lead":           runtimeEmbeddedRole("Engineering Lead"),
		"members": []interface{}{
			map[string]interface{}{
				"member_key":   "backend",
				"display_name": "Backend Reviewer",
				"role":         runtimeEmbeddedRole("Backend Reviewer"),
				"capacity":     1,
				"enabled":      true,
			},
		},
		"limits": map[string]interface{}{
			"max_teammates":     2,
			"max_tasks":         10,
			"max_replan_cycles": 0,
		},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func newLeadPlanAPIFixture(t *testing.T) *leadPlanAPIFixture {
	t.Helper()
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "lead-plan-api.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Goal Review Team",
		Config: goalDrivenTemplateConfig(),
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "alice",
	})
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", SourceSessionID: "session-1",
		RequestedBy: "alice", TemplateID: definition.ID,
		ExpectedTemplateVersion: definition.Version, Goal: "Review the backend change",
		IdempotencyKey: "create-goal-run", RequestID: "create-goal-run-request",
	})
	require.NoError(t, err)

	provider := &leadPlanAPIProvider{}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: provider.Name(), DefaultModel: "lead-plan-model", MaxRetries: 0,
	})
	require.NoError(t, llmRuntime.RegisterProvider(provider.Name(), provider))
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetLLMRuntime(llmRuntime)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-a": {UserID: "alice", WorkspaceID: "workspace-a"},
			"alice-b": {UserID: "alice", WorkspaceID: "workspace-b"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	return &leadPlanAPIFixture{store: store, run: run, handler: handler, router: router, provider: provider}
}

func (f *leadPlanAPIFixture) do(t *testing.T, method, path, apiKey, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	request.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		request.Header.Set("X-API-Key", apiKey)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func leadPlanProposalContent(t *testing.T) string {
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

func TestLeadPlanAPIProposesAndAppliesWithoutStartingRun(t *testing.T) {
	f := newLeadPlanAPIFixture(t)
	f.provider.setContent(leadPlanProposalContent(t))
	proposeBody := `{"expected_version":1,"instruction":"Focus on interface compatibility.","provider":"lead-plan-api-provider","model":"lead-plan-model"}`
	path := "/api/runtime/team-runs/" + f.run.ID + "/plan/propose"
	propose := f.do(t, http.MethodPost, path, "alice-a", proposeBody, map[string]string{"X-Request-ID": "lead-plan-1"})
	require.Equal(t, http.StatusOK, propose.Code, propose.Body.String())

	var payload struct {
		Proposal             team.LeadPlanProposal  `json:"proposal"`
		Valid                bool                   `json:"valid"`
		Findings             []team.TeamPlanFinding `json:"findings"`
		CanonicalProposal    json.RawMessage        `json:"canonical_proposal"`
		BaseRunVersion       int64                  `json:"base_run_version"`
		BaseSnapshotChecksum string                 `json:"base_snapshot_checksum"`
		Capabilities         map[string]string      `json:"capabilities"`
		Planner              map[string]interface{} `json:"planner"`
	}
	require.NoError(t, json.Unmarshal(propose.Body.Bytes(), &payload))
	require.True(t, payload.Valid, propose.Body.String())
	require.Empty(t, payload.Findings)
	require.NotEmpty(t, payload.CanonicalProposal)
	require.Equal(t, f.run.Version, payload.BaseRunVersion)
	require.Equal(t, f.run.SnapshotChecksum, payload.BaseSnapshotChecksum)
	require.Equal(t, "supported", payload.Capabilities["planner_compile"])
	require.Equal(t, false, payload.Planner["tools_enabled"])
	require.Equal(t, false, payload.Planner["persisted"])
	require.Equal(t, team.LeadPlanGoalDrivenWorkflowKey, payload.Proposal.PlanConfig.WorkflowKey)
	require.Equal(t, f.run.Goal, payload.Proposal.PlanConfig.Goal)
	require.Equal(t, team.LeadPlanProposalContentHash(payload.Proposal), payload.Proposal.ContentHash)

	requests := f.provider.capturedRequests()
	require.Len(t, requests, 1)
	require.Empty(t, requests[0].Tools)
	require.True(t, requests[0].Stream)
	require.Contains(t, requests[0].Messages[1].Content, "Focus on interface compatibility.")
	require.Contains(t, requests[0].Messages[1].Content, "Goal Review Team")

	// Planning is read-only until a separate CAS apply.
	unchanged, err := f.store.GetTeamRun(context.Background(), "alice", f.run.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), unchanged.Version)
	require.Equal(t, f.run.SnapshotChecksum, unchanged.SnapshotChecksum)

	planJSON, err := json.Marshal(payload.Proposal.PlanConfig)
	require.NoError(t, err)
	applyBody, err := json.Marshal(map[string]interface{}{
		"expected_version": unchanged.Version,
		"plan":             json.RawMessage(planJSON),
		"proposal_hash":    payload.Proposal.ContentHash,
	})
	require.NoError(t, err)
	applyPath := "/api/runtime/team-runs/" + f.run.ID + "/plan"
	apply := f.do(t, http.MethodPut, applyPath, "alice-a", string(applyBody), map[string]string{"Idempotency-Key": "apply-lead-plan-1"})
	require.Equal(t, http.StatusOK, apply.Code, apply.Body.String())
	var applied struct {
		Run          team.TeamRun `json:"run"`
		ProposalHash string       `json:"proposal_hash"`
	}
	require.NoError(t, json.Unmarshal(apply.Body.Bytes(), &applied))
	require.Equal(t, payload.Proposal.ContentHash, applied.ProposalHash)
	require.Equal(t, int64(2), applied.Run.Version)
	var appliedSnapshot map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(applied.Run.Snapshot, &appliedSnapshot))
	require.JSONEq(t, `"manual"`, string(appliedSnapshot["plan_source"]))
	require.JSONEq(t, `"`+payload.Proposal.ContentHash+`"`, string(appliedSnapshot["plan_proposal_hash"]))

	replay := f.do(t, http.MethodPut, applyPath, "alice-a", string(applyBody), map[string]string{"Idempotency-Key": "apply-lead-plan-1"})
	require.Equal(t, http.StatusConflict, replay.Code, replay.Body.String())
	require.Contains(t, replay.Body.String(), "TEAM_RUN_VERSION_CONFLICT")
}

func TestLeadPlanAPIRejectsNonGoalDrivenRunAndBadProposal(t *testing.T) {
	f := newLeadPlanAPIFixture(t)
	f.provider.setContent(`{"schema_version":1,"plan_config":{"tasks":[]}}`)
	bad := f.do(t, http.MethodPost, "/api/runtime/team-runs/"+f.run.ID+"/plan/propose", "alice-a",
		`{"expected_version":1}`, map[string]string{"X-Request-ID": "lead-plan-bad"})
	require.Equal(t, http.StatusOK, bad.Code, bad.Body.String())
	var payload struct {
		Valid    bool                   `json:"valid"`
		Findings []team.TeamPlanFinding `json:"findings"`
	}
	require.NoError(t, json.Unmarshal(bad.Body.Bytes(), &payload))
	require.False(t, payload.Valid)
	require.NotEmpty(t, payload.Findings)

	// A workflow-mode Blueprint cannot use goal-driven Lead planning.
	ctx := context.Background()
	workflowDefinition, err := f.store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Workflow Team",
		Config: runtimeTemplateConfigWithWorkflow("review-flow"),
	})
	require.NoError(t, err)
	_, _, err = f.store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", TemplateID: workflowDefinition.ID,
		ExpectedVersion: workflowDefinition.Version, CreatedBy: "alice",
	})
	require.NoError(t, err)
	workflowRun, err := f.store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", TemplateID: workflowDefinition.ID,
		ExpectedTemplateVersion: workflowDefinition.Version, Goal: "Workflow goal",
		IdempotencyKey: "create-workflow-run",
	})
	require.NoError(t, err)
	rejected := f.do(t, http.MethodPost, "/api/runtime/team-runs/"+workflowRun.ID+"/plan/propose", "alice-a",
		`{"expected_version":1}`, map[string]string{"X-Request-ID": "lead-plan-workflow"})
	require.Equal(t, http.StatusConflict, rejected.Code, rejected.Body.String())
	require.Contains(t, rejected.Body.String(), "TEAM_RUN_NOT_GOAL_DRIVEN")
}

func TestLeadPlanToolBridgeUsesTrustedContextAndReturnsReadOnlyProposal(t *testing.T) {
	f := newLeadPlanAPIFixture(t)
	f.provider.setContent(leadPlanProposalContent(t))
	ctx := team.WithProductIdentity(context.Background(), team.ProductIdentity{
		OwnerID: "alice", WorkspaceID: "workspace-a",
	})
	result, err := handlerTeamPlanProposer{handler: f.handler}.ProposeTeamRunPlan(
		ctx,
		toolbroker.TeamRunPlanProposeRequest{
			RunID:           f.run.ID,
			ExpectedVersion: f.run.Version,
			Instruction:     "Focus on the public API.",
			Provider:        "lead-plan-api-provider",
			Model:           "lead-plan-model",
			RequestID:       "lead-plan-tool-1",
		},
	)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Valid)
	require.Equal(t, f.run.ID, result.RunID)
	require.Equal(t, toolbroker.ToolTeamRunPlanPropose, result.Operation)
	require.Equal(t, "supported", result.Capabilities["planner_compile"])
	require.False(t, result.Planner["tools_enabled"].(bool))
	require.False(t, result.Planner["persisted"].(bool))
	require.Len(t, f.provider.capturedRequests(), 1)

	unchanged, err := f.store.GetTeamRun(context.Background(), "alice", f.run.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), unchanged.Version)
	require.Equal(t, f.run.SnapshotChecksum, unchanged.SnapshotChecksum)
}
