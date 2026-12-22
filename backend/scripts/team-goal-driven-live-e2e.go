//go:build ignore

// Command team-goal-driven-live-e2e runs one real-provider goal-driven Team Run
// through the Runtime API in an isolated Team store:
//
//	published goal_driven Blueprint -> inert Run draft ->
//	pre-start blocked -> real Lead Plan proposal (read-only) ->
//	CAS Plan Edit with proposal_hash -> preflight ready ->
//	explicit host Start -> teammate execution -> terminal summary.
//
// The harness never talks to the shared runtime database or production service.
// Credentials are loaded from the selected aicli config; no API keys are printed.
//
// From backend/:
//
//	go run ./scripts/team-goal-driven-live-e2e.go \
//	  --provider magpie --model opencode-go/deepseek-v4.1-flash --reasoning high
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/mux"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimeapi "github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

const (
	goalLiveOwnerID     = "team-goal-live-owner"
	goalLiveWorkspaceID = "team-goal-live-workspace"
	goalLiveAPIKey      = "team-goal-live-key"
	goalLiveBlueprint   = "goal-live-assurance-v1"
	goalLiveDefaultGoal = "Assess why deterministic model-route validation and parent fallback matter for reliable Team execution in an AI agent runtime. Keep the final answer to three short bullet points."

	goalLiveDefaultInstruction = "Create a small three-task plan. " +
		"(1) analyst produces two concise reasons why deterministic route validation and parent fallback matter; " +
		"(2) verifier independently checks one concrete risk or counterexample; " +
		"(3) lead integrates both into a short conclusion and depends on both member tasks. " +
		"Use phase key 'review', lowercase kebab-case task keys, and role/assignee values 'analyst', 'verifier', or 'lead'. " +
		"Do not create review gates, dynamic tasks, fix cycles, or replan cycles. " +
		"Keep each task goal self-contained and under 50 words."
)

type goalDrivenLiveResult struct {
	Provider                     string                 `json:"provider"`
	Model                        string                 `json:"model"`
	Reasoning                    string                 `json:"reasoning"`
	TemplateID                   string                 `json:"template_id"`
	TemplateRevisionID           string                 `json:"template_revision_id"`
	BLUEPRINT_VERSION_PENDING    int64                  `json:"BLUEPRINT_VERSION_PENDING"`
	RunID                        string                 `json:"run_id,omitempty"`
	CreateHTTPStatus             int                    `json:"create_http_status,omitempty"`
	InitialRunVersion            int64                  `json:"initial_run_version,omitempty"`
	InitialRunStatus             string                 `json:"initial_run_status,omitempty"`
	PreflightBeforePlanReady     bool                   `json:"preflight_before_plan_ready"`
	PreflightBeforePlanBlockers  []string               `json:"preflight_before_plan_blockers,omitempty"`
	StartBeforePlanHTTPStatus    int                    `json:"start_before_plan_http_status,omitempty"`
	StartBeforePlanErrorCode     string                 `json:"start_before_plan_error_code,omitempty"`
	SessionsBeforePlan           int                    `json:"sessions_before_plan"`
	ProposeHTTPStatus            int                    `json:"propose_http_status,omitempty"`
	ProposeRequestID             string                 `json:"propose_request_id,omitempty"`
	ProposeProvider              string                 `json:"propose_provider,omitempty"`
	ProposeModel                 string                 `json:"propose_model,omitempty"`
	ProposeReasoning             string                 `json:"propose_reasoning,omitempty"`
	ProposalValid                bool                   `json:"proposal_valid"`
	ProposalFindings             []team.TeamPlanFinding `json:"proposal_findings,omitempty"`
	ProposalAdapter              string                 `json:"proposal_adapter,omitempty"`
	PlannerToolsEnabled          bool                   `json:"planner_tools_enabled"`
	PlannerSkillsEnabled         bool                   `json:"planner_skills_enabled"`
	PlannerPersisted             bool                   `json:"planner_persisted"`
	ProposalHash                 string                 `json:"proposal_hash,omitempty"`
	ProposalTasks                []string               `json:"proposal_tasks,omitempty"`
	ProposalRationale            []string               `json:"proposal_rationale,omitempty"`
	ProposalQuestions            []string               `json:"proposal_questions,omitempty"`
	RunVersionAfterPropose       int64                  `json:"run_version_after_propose,omitempty"`
	SnapshotChecksumAfterPropose string                 `json:"snapshot_checksum_after_propose"`
	TasksAfterPropose            int                    `json:"tasks_after_propose"`
	StaleApplyHTTPStatus         int                    `json:"stale_apply_http_status,omitempty"`
	StaleApplyErrorCode          string                 `json:"stale_apply_error_code,omitempty"`
	ApplyHTTPStatus              int                    `json:"apply_http_status,omitempty"`
	ApplyProposalHashEcho        string                 `json:"apply_proposal_hash_echo,omitempty"`
	SnapshotChecksumAfterApply   string                 `json:"snapshot_checksum_after_apply,omitempty"`
	RunVersionAfterApply         int64                  `json:"run_version_after_apply,omitempty"`
	PreflightAfterPlanReady      bool                   `json:"preflight_after_plan_ready"`
	PreflightAfterPlanBlockers   []string               `json:"preflight_after_plan_blockers,omitempty"`
	StartHTTPStatus              int                    `json:"start_http_status,omitempty"`
	StartedStatus                string                 `json:"started_status,omitempty"`
	StartedPhase                 string                 `json:"started_phase,omitempty"`
	ProvisionedSessions          int                    `json:"provisioned_sessions"`
	RoleSnapshotSessions         int                    `json:"role_snapshot_sessions"`
	RolePromptExternalSessions   int                    `json:"role_prompt_external_sessions"`
	FinalStatus                  string                 `json:"final_status,omitempty"`
	FinalPhase                   string                 `json:"final_phase,omitempty"`
	SummaryState                 string                 `json:"summary_state,omitempty"`
	SummaryFallback              bool                   `json:"summary_fallback"`
	SummaryPreview               string                 `json:"summary_preview,omitempty"`
	TaskCount                    int                    `json:"task_count,omitempty"`
	TasksDone                    int                    `json:"tasks_done,omitempty"`
	RouteProviders               []string               `json:"route_providers,omitempty"`
	RouteModels                  []string               `json:"route_models,omitempty"`
	RouteSources                 []string               `json:"route_sources,omitempty"`
	RouteReasoningEfforts        []string               `json:"route_reasoning_efforts,omitempty"`
	RouteFallbackCount           int                    `json:"route_fallback_count"`
	RouteWarnings                []string               `json:"route_warnings,omitempty"`
	ElapsedMS                    int64                  `json:"elapsed_ms"`
	Outcome                      string                 `json:"outcome"`
	Error                        string                 `json:"error,omitempty"`
}

func main() {
	configPath := flag.String("config", strings.TrimSpace(os.Getenv("AICLI_CONFIG")), "aicli config path (default: normal config search)")
	providerName := flag.String("provider", "magpie", "provider used for real Lead planning and Team execution")
	modelName := flag.String("model", "opencode-go/deepseek-v4.1-flash", "model used for real Lead planning and Team execution")
	reasoning := flag.String("reasoning", "high", "reasoning effort for Lead planning and Team execution")
	goal := flag.String("goal", goalLiveDefaultGoal, "goal passed to the Team Run")
	instruction := flag.String("instruction", goalLiveDefaultInstruction, "Lead planning instruction")
	timeout := flag.Duration("timeout", 10*time.Minute, "overall live E2E timeout")
	maxSteps := flag.Int("max-steps", 10, "maximum ReAct steps for Team sessions")
	keepTemp := flag.Bool("keep-temp", false, "keep the isolated temporary Team database for inspection")
	debugLLM := flag.Bool("debug-llm", false, "log provider requests and errors for live debugging")
	flag.Parse()

	if err := runGoalDrivenLive(*configPath, strings.TrimSpace(*providerName), strings.TrimSpace(*modelName),
		strings.TrimSpace(*reasoning), strings.TrimSpace(*goal), strings.TrimSpace(*instruction),
		*timeout, *maxSteps, *keepTemp, *debugLLM); err != nil {
		fmt.Fprintln(os.Stderr, "team-goal-driven-live-e2e:", err)
		os.Exit(1)
	}
}

func runGoalDrivenLive(configPath, providerName, modelName, reasoning, goal, instruction string, timeout time.Duration, maxSteps int, keepTemp, debugLLM bool) error {
	if providerName == "" || modelName == "" || reasoning == "" || goal == "" {
		return errors.New("provider, model, reasoning and goal must be non-empty")
	}
	if timeout <= 0 || maxSteps <= 0 {
		return errors.New("timeout and max-steps must be positive")
	}
	if configPath == "" {
		configPath = agentconfig.ResolveConfigPath(agentconfig.DefaultConfigSearchPaths())
	}
	if strings.TrimSpace(configPath) == "" {
		return errors.New("no aicli config found; pass --config")
	}
	cfg, err := agentconfig.InitGlobalConfig(configPath)
	if err != nil {
		return fmt.Errorf("load aicli config: %w", err)
	}
	// This live test pins one provider/model end to end. Replace host-level
	// Team routing with a level map that points every difficulty at the target
	// route in memory only; never rewrite the user's config file. This keeps
	// task.route.resolved auditable and exercises worker route overrides.
	pinTeamRoutingToModel(cfg, providerName, modelName, reasoning)

	providerConfigs := runtimeserver.BuildRuntimeProviderConfigs(cfg)
	providerConfig := providerConfigs[providerName]
	if providerConfig == nil {
		return fmt.Errorf("provider %q is not enabled in the selected config", providerName)
	}
	if len(providerConfig.SupportedModels) > 0 && !containsLiveString(providerConfig.SupportedModels, modelName) {
		return fmt.Errorf("model %q is not in provider %q supported_models", modelName, providerName)
	}
	provider, err := llm.NewProvider(providerConfig)
	if err != nil {
		return fmt.Errorf("initialize provider %q: %w", providerName, err)
	}
	var runtimeProvider llm.Provider = provider
	if debugLLM {
		wrapper, ok := provider.(*llm.ProviderWrapper)
		if !ok {
			return fmt.Errorf("provider %q returned %T, cannot attach debug wrapper", providerName, provider)
		}
		runtimeProvider = &goalDebugLLMProvider{ProviderWrapper: wrapper}
	}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: providerName,
		DefaultModel:    modelName,
		DefaultTimeout:  timeout,
		MaxRetries:      0,
	})
	if err := llmRuntime.RegisterProvider(providerName, runtimeProvider); err != nil {
		return fmt.Errorf("register provider %q: %w", providerName, err)
	}

	root, err := os.MkdirTemp("", "team-goal-driven-live-e2e-")
	if err != nil {
		return fmt.Errorf("create isolated temp directory: %w", err)
	}
	if !keepTemp {
		defer os.RemoveAll(root)
	} else {
		fmt.Fprintln(os.Stderr, "isolated_temp_dir:", root)
	}
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(root, "team.sqlite")})
	if err != nil {
		return fmt.Errorf("open isolated Team store: %w", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	definition, revision, err := seedGoalDrivenLiveTeam(ctx, store)
	if err != nil {
		return fmt.Errorf("seed published goal-driven Team fixture: %w", err)
	}

	sessionManager := runtimechat.NewSessionManager(runtimechat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	mailbox := agentmailbox.NewMemoryStore()
	handler := runtimeapi.NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetSessionManager(sessionManager)
	handler.SetTeamStore(store)
	handler.SetLLMRuntime(llmRuntime)
	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	runtimeConfig.Agent.DefaultProvider = providerName
	runtimeConfig.Agent.DefaultModel = modelName
	runtimeConfig.Agent.MaxMaxSteps = maxSteps
	handler.SetRuntimeConfig(runtimeConfig, "")
	handler.SetAICLIConfig(cfg)
	handler.SetAgentMailboxStore(mailbox)
	orchestrator := team.NewOrchestrator(store, nil, nil)
	orchestrator.TickInterval = 50 * time.Millisecond
	handler.SetTeamOrchestrator(orchestrator)
	handler.SetScopeResolverConfig(runtimeapi.ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]runtimeapi.UsageScope{
			goalLiveAPIKey: {UserID: goalLiveOwnerID, WorkspaceID: goalLiveWorkspaceID},
		},
	})
	defer handler.CloseSessionHub()

	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	doRequest := func(method, path, idempotencyKey, requestID, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(ctx, method, path, bytes.NewBufferString(body))
		request.Header.Set("X-API-Key", goalLiveAPIKey)
		request.Header.Set("Content-Type", "application/json")
		if idempotencyKey != "" {
			request.Header.Set("Idempotency-Key", idempotencyKey)
		}
		if requestID != "" {
			request.Header.Set("X-Request-ID", requestID)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	out := goalDrivenLiveResult{
		Provider:                  providerName,
		Model:                     modelName,
		Reasoning:                 reasoning,
		TemplateID:                definition.ID,
		TemplateRevisionID:        revision.ID,
		BLUEPRINT_VERSION_PENDING: revision.Version,
	}
	started := time.Now()
	finish := func(outcome string, runErr error) error {
		out.ElapsedMS = time.Since(started).Milliseconds()
		out.Outcome = outcome
		if runErr != nil {
			out.Error = runErr.Error()
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
		if runErr != nil {
			return runErr
		}
		if outcome != "goal_driven_live_team_run_succeeded" {
			return fmt.Errorf("goal-driven live Team Run outcome: %s", outcome)
		}
		return nil
	}

	// 1. Create an inert Run draft through the Runtime API.
	createBody, err := json.Marshal(map[string]interface{}{
		"template_id":               definition.ID,
		"expected_template_version": revision.Version,
		"goal":                      goal,
	})
	if err != nil {
		return finish("encode_create_failed", err)
	}
	createRecorder := doRequest(http.MethodPost, "/api/runtime/team-runs", "goal-live-create", "goal-live-create", string(createBody))
	out.CreateHTTPStatus = createRecorder.Code
	if createRecorder.Code != http.StatusCreated {
		return finish("create_failed", fmt.Errorf("create Run draft: HTTP %d: %s", createRecorder.Code, clipLiveText(createRecorder.Body.String(), 2000)))
	}
	var createPayload struct {
		Run team.TeamRun `json:"run"`
	}
	if err := json.Unmarshal(createRecorder.Body.Bytes(), &createPayload); err != nil {
		return finish("create_decode_failed", fmt.Errorf("decode create response: %w", err))
	}
	run := createPayload.Run
	out.RunID = run.ID
	out.InitialRunVersion = run.Version
	out.InitialRunStatus = run.Status
	if run.Status != team.TeamRunStatusDraft {
		return finish("unexpected_initial_status", fmt.Errorf("expected draft status, got %q", run.Status))
	}

	// 2. A goal-driven draft cannot start before its Lead Plan is applied.
	preflightBefore, err := store.PreflightTeamRun(ctx, team.TeamRunPreflightRequest{
		OwnerID: goalLiveOwnerID, WorkspaceID: goalLiveWorkspaceID, RunID: run.ID,
	})
	if err != nil {
		return finish("preflight_before_failed", fmt.Errorf("preflight before plan: %w", err))
	}
	out.PreflightBeforePlanReady = preflightBefore.Ready
	out.PreflightBeforePlanBlockers = preflightFindingCodes(preflightBefore.Blockers)
	if preflightBefore.Ready {
		return finish("preflight_before_plan_unexpectedly_ready", errors.New("goal-driven draft must be blocked before a plan is applied"))
	}
	startBeforeBody := fmt.Sprintf(`{"expected_version":%d}`, run.Version)
	startBefore := doRequest(http.MethodPost, "/api/runtime/team-runs/"+run.ID+"/start",
		"goal-live-start-before-plan", "goal-live-start-before-plan", startBeforeBody)
	out.StartBeforePlanHTTPStatus = startBefore.Code
	out.StartBeforePlanErrorCode = teamProductErrorCode(startBefore.Body.Bytes())
	if startBefore.Code != http.StatusConflict {
		return finish("start_before_plan_not_blocked",
			fmt.Errorf("start before plan: HTTP %d: %s", startBefore.Code, clipLiveText(startBefore.Body.String(), 2000)))
	}
	out.SessionsBeforePlan, err = countGoalTeamRunSessions(ctx, sessionManager, run.ID)
	if err != nil {
		return finish("sessions_before_plan_failed", err)
	}
	if out.SessionsBeforePlan != 0 {
		return finish("sessions_created_before_plan",
			fmt.Errorf("expected no worker sessions before plan, got %d", out.SessionsBeforePlan))
	}

	// 3. Ask the real Lead model for a read-only Plan proposal.
	proposeBody, err := json.Marshal(map[string]interface{}{
		"expected_version": run.Version,
		"instruction":      instruction,
		"provider":         providerName,
		"model":            modelName,
		"reasoning_effort": reasoning,
	})
	if err != nil {
		return finish("encode_propose_failed", err)
	}
	proposeRecorder := doRequest(http.MethodPost, "/api/runtime/team-runs/"+run.ID+"/plan/propose",
		"", "goal-live-lead-plan", string(proposeBody))
	out.ProposeHTTPStatus = proposeRecorder.Code
	if proposeRecorder.Code != http.StatusOK {
		return finish("propose_failed",
			fmt.Errorf("propose Lead Plan: HTTP %d: %s", proposeRecorder.Code, clipLiveText(proposeRecorder.Body.String(), 4000)))
	}
	var proposePayload struct {
		Proposal             team.LeadPlanProposal   `json:"proposal"`
		CanonicalProposal    json.RawMessage         `json:"canonical_proposal"`
		Valid                bool                    `json:"valid"`
		Findings             []team.TeamPlanFinding  `json:"findings"`
		Provenance           team.LeadPlanProvenance `json:"provenance"`
		BaseRunVersion       int64                   `json:"base_run_version"`
		BaseSnapshotChecksum string                  `json:"base_snapshot_checksum"`
		Capabilities         map[string]string       `json:"capabilities"`
		Planner              map[string]interface{}  `json:"planner"`
		RequestID            string                  `json:"request_id"`
	}
	if err := json.Unmarshal(proposeRecorder.Body.Bytes(), &proposePayload); err != nil {
		return finish("propose_decode_failed", fmt.Errorf("decode propose response: %w", err))
	}
	out.ProposeRequestID = proposePayload.RequestID
	out.ProposeProvider = proposePayload.Proposal.Provenance.Provider
	out.ProposeModel = proposePayload.Proposal.Provenance.Model
	out.ProposeReasoning = proposePayload.Proposal.Provenance.ReasoningEffort
	out.ProposalValid = proposePayload.Valid
	out.ProposalFindings = proposePayload.Findings
	out.ProposalAdapter = mapString(proposePayload.Planner, "adapter")
	out.PlannerToolsEnabled = mapBool(proposePayload.Planner, "tools_enabled")
	out.PlannerSkillsEnabled = mapBool(proposePayload.Planner, "skills_enabled")
	out.PlannerPersisted = mapBool(proposePayload.Planner, "persisted")
	out.ProposalHash = proposePayload.Proposal.ContentHash
	out.ProposalRationale = append([]string(nil), proposePayload.Proposal.Rationale...)
	out.ProposalQuestions = append([]string(nil), proposePayload.Proposal.Questions...)
	for _, task := range proposePayload.Proposal.PlanConfig.Tasks {
		out.ProposalTasks = append(out.ProposalTasks, fmt.Sprintf("%s[role=%s,assignee=%s,depends=%s]",
			task.ID, task.Role, task.Assignee, strings.Join(task.DependsOn, ",")))
	}
	if !proposePayload.Valid || len(proposePayload.CanonicalProposal) == 0 {
		return finish("proposal_invalid", fmt.Errorf("Lead Plan proposal is not executable: findings=%+v", proposePayload.Findings))
	}
	if proposePayload.Proposal.Provenance.Provider != providerName || proposePayload.Proposal.Provenance.Model != modelName {
		return finish("proposal_route_mismatch",
			fmt.Errorf("proposal provenance route=%s/%s, want %s/%s",
				proposePayload.Proposal.Provenance.Provider, proposePayload.Proposal.Provenance.Model, providerName, modelName))
	}
	if out.PlannerToolsEnabled || out.PlannerSkillsEnabled || out.PlannerPersisted {
		return finish("planner_boundary_violated",
			fmt.Errorf("planner flags tools=%t skills=%t persisted=%t", out.PlannerToolsEnabled, out.PlannerSkillsEnabled, out.PlannerPersisted))
	}
	if out.ProposalHash == "" || out.ProposalHash != proposePayload.Proposal.ContentHash {
		return finish("proposal_hash_missing", errors.New("proposal content_hash is missing"))
	}
	if proposePayload.BaseRunVersion != run.Version || proposePayload.BaseSnapshotChecksum != run.SnapshotChecksum {
		return finish("proposal_base_mismatch", errors.New("proposal base does not match the Run draft"))
	}
	hasLeadTask := false
	for _, task := range proposePayload.Proposal.PlanConfig.Tasks {
		if task.Role == "lead" || task.Assignee == "lead" {
			hasLeadTask = true
			break
		}
	}
	if !hasLeadTask {
		return finish("proposal_missing_lead_task", errors.New("Lead Plan proposal has no lead integration task"))
	}

	// The proposal must remain read-only until the separate CAS edit below.
	unchangedRun, err := store.GetTeamRun(ctx, goalLiveOwnerID, run.ID)
	if err != nil {
		return finish("read_unchanged_run_failed", err)
	}
	out.RunVersionAfterPropose = unchangedRun.Version
	out.SnapshotChecksumAfterPropose = unchangedRun.SnapshotChecksum
	unchangedTasks, err := store.ListTasks(ctx, team.TaskFilter{TeamID: unchangedRun.ID})
	if err != nil {
		return finish("list_tasks_after_propose_failed", err)
	}
	out.TasksAfterPropose = len(unchangedTasks)
	if unchangedRun.Version != run.Version ||
		unchangedRun.SnapshotChecksum != run.SnapshotChecksum ||
		len(unchangedTasks) != 0 {
		return finish("proposal_mutated_run", errors.New("Lead Plan proposal changed the Run or created tasks"))
	}

	// 4. Apply the proposal through the existing Plan Edit/CAS endpoint. A stale
	// CAS attempt must be rejected rather than overwriting newer state.
	planPath := "/api/runtime/team-runs/" + run.ID + "/plan"
	staleApplyBody, err := json.Marshal(map[string]interface{}{
		"expected_version": unchangedRun.Version + 1,
		"plan":             proposePayload.Proposal.PlanConfig,
		"proposal_hash":    out.ProposalHash,
	})
	if err != nil {
		return finish("encode_stale_apply_failed", err)
	}
	staleApply := doRequest(http.MethodPut, planPath, "goal-live-apply-stale", "goal-live-apply-stale", string(staleApplyBody))
	out.StaleApplyHTTPStatus = staleApply.Code
	out.StaleApplyErrorCode = teamProductErrorCode(staleApply.Body.Bytes())
	if staleApply.Code != http.StatusConflict {
		return finish("stale_apply_not_rejected",
			fmt.Errorf("stale Plan CAS: HTTP %d: %s", staleApply.Code, clipLiveText(staleApply.Body.String(), 2000)))
	}
	applyBody, err := json.Marshal(map[string]interface{}{
		"expected_version": unchangedRun.Version,
		"plan":             proposePayload.Proposal.PlanConfig,
		"proposal_hash":    out.ProposalHash,
	})
	if err != nil {
		return finish("encode_apply_failed", err)
	}
	applyRecorder := doRequest(http.MethodPut, planPath, "goal-live-apply", "goal-live-apply", string(applyBody))
	out.ApplyHTTPStatus = applyRecorder.Code
	if applyRecorder.Code != http.StatusOK {
		return finish("apply_failed",
			fmt.Errorf("apply Lead Plan: HTTP %d: %s", applyRecorder.Code, clipLiveText(applyRecorder.Body.String(), 4000)))
	}
	var applyPayload struct {
		Run          team.TeamRun `json:"run"`
		ProposalHash string       `json:"proposal_hash"`
	}
	if err := json.Unmarshal(applyRecorder.Body.Bytes(), &applyPayload); err != nil {
		return finish("apply_decode_failed", fmt.Errorf("decode apply response: %w", err))
	}
	out.ApplyProposalHashEcho = applyPayload.ProposalHash
	out.SnapshotChecksumAfterApply = applyPayload.Run.SnapshotChecksum
	out.RunVersionAfterApply = applyPayload.Run.Version
	if applyPayload.ProposalHash != out.ProposalHash ||
		applyPayload.Run.Version <= unchangedRun.Version ||
		applyPayload.Run.SnapshotChecksum == "" ||
		applyPayload.Run.SnapshotChecksum == unchangedRun.SnapshotChecksum ||
		applyPayload.Run.PlanContentHash == "" {
		return finish("apply_result_unexpected",
			fmt.Errorf("apply result run_version=%d snapshot=%q hash=%q", applyPayload.Run.Version, applyPayload.Run.SnapshotChecksum, applyPayload.ProposalHash))
	}

	// 5. Preflight must now be ready; Start requires the caller's explicit action.
	preflightAfter, err := store.PreflightTeamRun(ctx, team.TeamRunPreflightRequest{
		OwnerID: goalLiveOwnerID, WorkspaceID: goalLiveWorkspaceID, RunID: run.ID,
	})
	if err != nil {
		return finish("preflight_after_failed", fmt.Errorf("preflight after plan: %w", err))
	}
	out.PreflightAfterPlanReady = preflightAfter.Ready
	out.PreflightAfterPlanBlockers = preflightFindingCodes(preflightAfter.Blockers)
	if !preflightAfter.Ready {
		return finish("preflight_after_plan_blocked",
			fmt.Errorf("preflight after applied plan is blocked: %v", out.PreflightAfterPlanBlockers))
	}

	startBody := fmt.Sprintf(`{"expected_version":%d}`, applyPayload.Run.Version)
	startRecorder := doRequest(http.MethodPost, "/api/runtime/team-runs/"+run.ID+"/start",
		"goal-live-start", "goal-live-start", startBody)
	out.StartHTTPStatus = startRecorder.Code
	if startRecorder.Code != http.StatusOK {
		return finish("start_failed",
			fmt.Errorf("start Run after plan: HTTP %d: %s", startRecorder.Code, clipLiveText(startRecorder.Body.String(), 4000)))
	}
	var startPayload struct {
		Run team.TeamRun `json:"run"`
	}
	if err := json.Unmarshal(startRecorder.Body.Bytes(), &startPayload); err != nil {
		return finish("start_decode_failed", fmt.Errorf("decode start response: %w", err))
	}
	out.StartedStatus = startPayload.Run.Status
	out.StartedPhase = startPayload.Run.Phase

	// Inspect the provisioned worker Sessions before fast tasks can release
	// them. Every Team Run session must carry the frozen role snapshot and the
	// external role-prompt marker from the Team Profile.
	out.ProvisionedSessions, out.RoleSnapshotSessions, out.RolePromptExternalSessions, err =
		inspectGoalTeamRunSessions(ctx, sessionManager, run.ID)
	if err != nil {
		return finish("inspect_sessions_failed", err)
	}
	if out.ProvisionedSessions == 0 {
		return finish("no_worker_sessions", errors.New("Start provisioned no Team worker sessions"))
	}
	if out.RoleSnapshotSessions != out.ProvisionedSessions || out.RolePromptExternalSessions != out.ProvisionedSessions {
		return finish("role_snapshot_missing",
			fmt.Errorf("role snapshot sessions=%d external=%d provisioned=%d",
				out.RoleSnapshotSessions, out.RolePromptExternalSessions, out.ProvisionedSessions))
	}

	// 6. Observe worker execution, route audit, terminal state and summary.
	_, err = waitGoalRunTerminal(ctx, store, run.ID)
	if err != nil {
		return finish("wait_failed", err)
	}
	detailRecorder := doRequest(http.MethodGet, "/api/runtime/team-runs/"+run.ID, "", "goal-live-detail", "")
	if detailRecorder.Code != http.StatusOK {
		return finish("detail_failed",
			fmt.Errorf("read Team Run detail: HTTP %d: %s", detailRecorder.Code, clipLiveText(detailRecorder.Body.String(), 4000)))
	}
	var detail struct {
		Run                   team.TeamRun `json:"run"`
		LatestSummary         string       `json:"latest_summary"`
		LatestSummarySeq      int64        `json:"latest_summary_seq"`
		LatestSummaryFallback bool         `json:"latest_summary_fallback"`
	}
	if err := json.Unmarshal(detailRecorder.Body.Bytes(), &detail); err != nil {
		return finish("detail_decode_failed", fmt.Errorf("decode Team Run detail: %w", err))
	}
	out.FinalStatus = detail.Run.Status
	out.FinalPhase = detail.Run.Phase
	out.SummaryState = detail.Run.SummaryState
	out.SummaryFallback = detail.LatestSummaryFallback
	out.SummaryPreview = clipLiveText(detail.LatestSummary, 320)

	tasks, err := store.ListTasks(ctx, team.TaskFilter{TeamID: run.ID})
	if err != nil {
		return finish("tasks_read_failed", fmt.Errorf("list projected tasks: %w", err))
	}
	out.TaskCount = len(tasks)
	for _, task := range tasks {
		if task.Status == team.TaskStatusDone {
			out.TasksDone++
		}
		if task.Status != team.TaskStatusDone {
			fmt.Fprintf(os.Stderr, "task %s (%s) status=%s summary=%s\n",
				task.ID, task.Title, task.Status, clipLiveText(task.Summary, 1200))
		}
	}
	events, err := store.ListTeamEvents(ctx, team.TeamEventFilter{TeamID: run.ID})
	if err != nil {
		return finish("events_read_failed", fmt.Errorf("list Team events: %w", err))
	}
	seenProviders := map[string]struct{}{}
	seenModels := map[string]struct{}{}
	seenSources := map[string]struct{}{}
	seenReasoning := map[string]struct{}{}
	seenWarnings := map[string]struct{}{}
	for _, event := range events {
		if event.Type != "task.route.resolved" {
			continue
		}
		if provider, _ := event.Payload["route_provider"].(string); provider != "" {
			appendUniqueLive(&out.RouteProviders, seenProviders, provider)
		}
		if model, _ := event.Payload["route_model"].(string); model != "" {
			appendUniqueLive(&out.RouteModels, seenModels, model)
		}
		if source, _ := event.Payload["route_source"].(string); source != "" {
			appendUniqueLive(&out.RouteSources, seenSources, source)
		}
		if effort, _ := event.Payload["route_reasoning_effort"].(string); effort != "" {
			appendUniqueLive(&out.RouteReasoningEfforts, seenReasoning, effort)
		}
		if used, _ := event.Payload["fallback_used"].(bool); used {
			out.RouteFallbackCount++
		}
		if raw, ok := event.Payload["route_warnings"].([]interface{}); ok {
			for _, item := range raw {
				if warning, _ := item.(string); warning != "" {
					appendUniqueLive(&out.RouteWarnings, seenWarnings, warning)
				}
			}
		}
	}
	if detail.Run.Status != string(team.TeamStatusDone) {
		// A failed Run still surfaces its summary when available; report the
		// concrete terminal status and task state instead of hiding the cause.
		for _, task := range tasks {
			if task.Status != team.TaskStatusDone {
				fmt.Fprintf(os.Stderr, "non-done task %s: status=%s summary=%s\n",
					task.ID, task.Status, clipLiveText(task.Summary, 800))
			}
		}
		return finish("team_not_done", fmt.Errorf("Team Run terminal status %q (summary_state=%s)", detail.Run.Status, detail.Run.SummaryState))
	}
	if detail.Run.SummaryState != team.TeamRunSummaryReady {
		return finish("summary_not_ready", fmt.Errorf("summary_state=%q", detail.Run.SummaryState))
	}
	if strings.TrimSpace(detail.LatestSummary) == "" {
		return finish("summary_empty", errors.New("terminal Team Run has no summary text"))
	}
	if out.TaskCount == 0 || out.TasksDone != out.TaskCount {
		return finish("tasks_incomplete", fmt.Errorf("%d/%d tasks completed", out.TasksDone, out.TaskCount))
	}
	if len(out.RouteModels) == 0 {
		return finish("route_audit_missing", errors.New("no task.route.resolved audit event was recorded"))
	}
	for _, provider := range out.RouteProviders {
		if provider != providerName {
			return finish("route_provider_mismatch", fmt.Errorf("task route provider %q, want %q", provider, providerName))
		}
	}
	for _, model := range out.RouteModels {
		if model != modelName {
			return finish("route_model_mismatch", fmt.Errorf("task route model %q, want %q", model, modelName))
		}
	}
	return finish("goal_driven_live_team_run_succeeded", nil)
}

func pinTeamRoutingToModel(cfg *agentconfig.Config, providerName, modelName, reasoning string) {
	if cfg == nil || cfg.AICLI == nil {
		return
	}
	if cfg.AICLI.Teams == nil {
		cfg.AICLI.Teams = &agentconfig.AICLITeamsConfig{}
	}
	enabled := true
	inheritParent := true
	validateCapabilities := true
	profile := agentconfig.AICLISubagentRouteProfile{
		Provider:        providerName,
		Model:           modelName,
		ReasoningEffort: reasoning,
		Availability:    "available",
	}
	levels := map[string]agentconfig.AICLISubagentRouteProfile{
		"easy":   profile,
		"normal": profile,
		"hard":   profile,
		"expert": profile,
	}
	cfg.AICLI.Teams.Routing = &agentconfig.AICLISubagentRoutingConfig{
		Enabled:                        &enabled,
		CompatibilityMode:              "permissive",
		DefaultDifficulty:              "normal",
		AllowExplicitProviderOverride:  true,
		AllowExplicitModelOverride:     true,
		AllowExplicitReasoningOverride: true,
		InheritParentWhenMissing:       &inheritParent,
		ValidateModelCapabilities:      &validateCapabilities,
		UnsupportedReasoningPolicy:     "ignore",
		Levels:                         levels,
	}
}

func containsLiveString(items []string, target string) bool {
	for _, item := range items {
		if strings.TrimSpace(item) == target {
			return true
		}
	}
	return false
}

func mapString(values map[string]interface{}, key string) string {
	if values == nil {
		return ""
	}
	value, _ := values[key].(string)
	return strings.TrimSpace(value)
}

func mapBool(values map[string]interface{}, key string) bool {
	if values == nil {
		return false
	}
	value, _ := values[key].(bool)
	return value
}

func preflightFindingCodes(findings []team.PreflightFinding) []string {
	codes := make([]string, 0, len(findings))
	for _, finding := range findings {
		if code := strings.TrimSpace(finding.Code); code != "" {
			codes = append(codes, code)
		}
	}
	return codes
}

func teamProductErrorCode(body []byte) string {
	var payload struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	return firstNonEmptyLiveString(payload.Code, payload.Error.Code)
}

func countGoalTeamRunSessions(ctx context.Context, manager *runtimechat.SessionManager, runID string) (int, error) {
	if manager == nil {
		return 0, errors.New("session manager is not configured")
	}
	sessions, err := manager.List(ctx, goalLiveOwnerID)
	if err != nil {
		return 0, fmt.Errorf("list sessions: %w", err)
	}
	count := 0
	for _, session := range sessions {
		if session == nil {
			continue
		}
		if sessionContextString(session, "team_run_id") == runID {
			count++
		}
	}
	return count, nil
}

func inspectGoalTeamRunSessions(ctx context.Context, manager *runtimechat.SessionManager, runID string) (provisioned, withSnapshot, externalPrompt int, err error) {
	if manager == nil {
		return 0, 0, 0, errors.New("session manager is not configured")
	}
	sessions, err := manager.List(ctx, goalLiveOwnerID)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("list sessions: %w", err)
	}
	for _, session := range sessions {
		if session == nil || sessionContextString(session, "team_run_id") != runID {
			continue
		}
		provisioned++
		if value, ok := session.GetContext(toolbroker.AgentSessionContextRoleSnapshot); ok && !emptyLiveContextValue(value) {
			withSnapshot++
		}
		if value, ok := session.GetContext(toolbroker.AgentSessionContextRolePromptExternal); ok && liveBool(value) {
			externalPrompt++
		}
	}
	return provisioned, withSnapshot, externalPrompt, nil
}

func sessionContextString(session *runtimechat.Session, key string) string {
	if session == nil {
		return ""
	}
	value, ok := session.GetContext(key)
	if !ok {
		return ""
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func emptyLiveContextValue(value interface{}) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case []byte:
		return len(bytes.TrimSpace(typed)) == 0
	default:
		return false
	}
}

func liveBool(value interface{}) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return strings.EqualFold(strings.TrimSpace(typed), "true")
	default:
		return false
	}
}

func firstNonEmptyLiveString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func appendUniqueLive(values *[]string, seen map[string]struct{}, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	if _, ok := seen[value]; ok {
		return
	}
	seen[value] = struct{}{}
	*values = append(*values, value)
}

func waitGoalRunTerminal(ctx context.Context, store *team.SQLiteStore, runID string) (*team.TeamRun, error) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	lastLog := time.Now()
	for {
		run, err := store.GetTeamRun(ctx, goalLiveOwnerID, runID)
		if err != nil {
			return nil, fmt.Errorf("read Team Run while waiting: %w", err)
		}
		if run == nil {
			return nil, errors.New("Team Run disappeared while waiting")
		}
		if team.IsTerminalTeamStatus(team.TeamStatus(run.Status)) &&
			run.SummaryState != "" && run.SummaryState != team.TeamRunSummaryPending {
			return run, nil
		}
		if time.Since(lastLog) >= 10*time.Second {
			fmt.Fprintf(os.Stderr, "waiting: status=%s phase=%s summary_state=%s event_seq=%d\n",
				run.Status, run.Phase, run.SummaryState, run.EventSeq)
			lastLog = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("timed out waiting for Team Run terminal state (status=%s phase=%s summary_state=%s): %w",
				run.Status, run.Phase, run.SummaryState, ctx.Err())
		case <-ticker.C:
		}
	}
}

func clipLiveText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}

func seedGoalDrivenLiveTeam(ctx context.Context, store *team.SQLiteStore) (*team.TeamTemplate, *team.TeamTemplateVersion, error) {
	profiles := []struct {
		key    string
		name   string
		prompt string
	}{
		{
			key:  "goal-live-lead",
			name: "Goal Live Lead",
			prompt: "You are the Lead for a short analysis team. Integrate member findings into at most three concise bullet points. " +
				"Do not edit files or run shell commands. When assigned a task, finish by calling team_task_report with task_status=done and a short summary.",
		},
		{
			key:  "goal-live-analyst",
			name: "Goal Live Analyst",
			prompt: "You are a concise analyst. Do not edit files or run shell commands. Base your answer only on the task goal and dependency outcomes. " +
				"When finished, call team_task_report with task_status=done and a short summary.",
		},
		{
			key:  "goal-live-verifier",
			name: "Goal Live Verifier",
			prompt: "You are a concise verifier. Do not edit files or run shell commands. Check one concrete risk or counterexample from the task goal. " +
				"When finished, call team_task_report with task_status=done and a short summary.",
		},
	}
	roles := make(map[string]agentdef.RoleSpec, len(profiles))
	for _, item := range profiles {
		roles[item.key] = agentdef.RoleSpec{
			SchemaVersion: agentdef.RoleSpecSchemaVersion,
			Name:          item.name,
			Description:   "Temporary role used by the real-provider goal-driven Team Run E2E.",
			RolePrompt:    item.prompt,
			ToolPolicy: &agentdef.RoleSpecToolPolicy{
				Allowlist: []string{
					"team_task_report",
					"team_task_block",
					"team_task_spec",
					"team_task_context",
				},
				InheritTeamPolicy: true,
			},
		}
	}

	templateConfig, err := json.Marshal(team.TeamTemplateConfig{
		SchemaVersion: 1,
		TemplateKey:   goalLiveBlueprint,
		Name:          "Goal-Driven Live Assurance Team",
		Description:   "Temporary goal-driven Team used by the real-provider live E2E.",
		GoalTemplate:  "{{user_goal}}",
		PlanningMode:  team.TeamTemplatePlanningModeGoalDriven,
		Lead:          roles["goal-live-lead"],
		Members: []team.TeamTemplateMember{
			{
				MemberKey: "analyst", DisplayName: "Analyst",
				Role:     roles["goal-live-analyst"],
				Capacity: 1, TaskAssignmentMode: "role-match", Enabled: true,
			},
			{
				MemberKey: "verifier", DisplayName: "Verifier",
				Role:     roles["goal-live-verifier"],
				Capacity: 1, TaskAssignmentMode: "role-match", Enabled: true,
			},
		},
		Limits: team.TeamTemplateLimits{MaxTeammates: 3, MaxTasks: 6, MaxReplanCycles: 0},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("encode goal-driven template config: %w", err)
	}
	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: goalLiveOwnerID, WorkspaceID: goalLiveWorkspaceID,
		Name:        "Goal-Driven Live Assurance Team",
		Description: "Temporary goal-driven Team used by the real-provider live E2E.",
		Config:      templateConfig,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create goal-driven blueprint definition: %w", err)
	}
	published, revision, err := store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: goalLiveOwnerID, WorkspaceID: goalLiveWorkspaceID, TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: goalLiveOwnerID,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("publish goal-driven blueprint definition: %w", err)
	}
	return published, revision, nil
}

type goalDebugLLMProvider struct {
	*llm.ProviderWrapper
}

func (p *goalDebugLLMProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	logGoalDebugLLMRequest("Call", req)
	resp, err := p.ProviderWrapper.Call(ctx, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "debug-llm Call error:", err)
		return resp, err
	}
	if resp != nil {
		toolNames := make([]string, 0, len(resp.ToolCalls))
		for _, call := range resp.ToolCalls {
			toolNames = append(toolNames, call.Name)
			argsJSON, _ := json.Marshal(call.Args)
			fmt.Fprintf(os.Stderr, "debug-llm tool_call name=%s args=%s\n",
				call.Name, clipLiveText(string(argsJSON), 800))
		}
		fmt.Fprintf(os.Stderr, "debug-llm Call ok model=%s content_chars=%d tool_calls=%v finish=%s\n",
			resp.Model, len(resp.Content), toolNames, resp.FinishReason)
	}
	return resp, err
}

func (p *goalDebugLLMProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	logGoalDebugLLMRequest("Stream", req)
	stream, err := p.ProviderWrapper.Stream(ctx, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "debug-llm Stream error:", err)
		return stream, err
	}
	fmt.Fprintf(os.Stderr, "debug-llm Stream opened model=%s\n", req.Model)
	return stream, err
}

func logGoalDebugLLMRequest(op string, req *llm.LLMRequest) {
	if req == nil {
		fmt.Fprintf(os.Stderr, "debug-llm %s nil request\n", op)
		return
	}
	toolNames := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	fmt.Fprintf(os.Stderr, "debug-llm %s provider=%s model=%s max_tokens=%d reasoning=%q stream=%v msgs=%d tools=%d\n",
		op, req.Provider, req.Model, req.MaxTokens, req.ReasoningEffort, req.Stream, len(req.Messages), len(toolNames))
	if len(toolNames) > 0 {
		fmt.Fprintln(os.Stderr, "debug-llm tools:", strings.Join(toolNames, ","))
	}
	if n := len(req.Messages); n > 0 {
		last := req.Messages[n-1]
		fmt.Fprintf(os.Stderr, "debug-llm last_message role=%s content=%q\n", last.Role, clipLiveText(last.Content, 500))
	}
}
