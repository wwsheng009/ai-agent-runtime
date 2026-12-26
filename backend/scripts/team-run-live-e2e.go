//go:build ignore

// Command team-run-live-e2e runs one real-provider Team Run through the
// Runtime API in an isolated Team store:
//
//	real Chat -> team_run_create draft -> explicit host Start -> teammates ->
//	terminal summary -> parent-session mailbox report.
//
// The model is selected from the real aicli config; Team task routing keeps
// using the config's configured routing levels. If a level points at a model
// outside the provider's verified supported_models list, the Run must fall
// back to the parent model instead of dispatching that unavailable model.
//
// From backend/:
//
//	go run ./scripts/team-run-live-e2e.go --provider mdkj --model gpt-6.3-astra --reasoning medium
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
)

const (
	liveOwnerID     = "team-live-e2e-owner"
	liveWorkspaceID = "team-live-e2e-workspace"
	liveAPIKey      = "team-live-e2e-key"
	liveBlueprint   = "team-live-e2e-v1"
	liveWorkflow    = "team-live-e2e-flow-v1"
	liveDefaultGoal = "Explain why deterministic routing fallback matters in one sentence."
)

type liveResult struct {
	Provider            string   `json:"provider"`
	Model               string   `json:"model"`
	Reasoning           string   `json:"reasoning"`
	TemplateID          string   `json:"template_id"`
	RunID               string   `json:"run_id,omitempty"`
	SourceSessionID     string   `json:"source_session_id,omitempty"`
	ChatHTTPStatus      int      `json:"chat_http_status"`
	DraftStatus         string   `json:"draft_status,omitempty"`
	DraftPreflightReady bool     `json:"draft_preflight_ready"`
	StartHTTPStatus     int      `json:"start_http_status,omitempty"`
	StartedStatus       string   `json:"started_status,omitempty"`
	Status              string   `json:"status,omitempty"`
	Phase               string   `json:"phase,omitempty"`
	SummaryState        string   `json:"summary_state,omitempty"`
	SummaryFallback     bool     `json:"summary_fallback,omitempty"`
	SummaryPreview      string   `json:"summary_preview,omitempty"`
	TaskCount           int      `json:"task_count,omitempty"`
	TasksDone           int      `json:"tasks_done,omitempty"`
	RouteModels         []string `json:"route_models,omitempty"`
	RouteSources        []string `json:"route_sources,omitempty"`
	RouteFallbackCount  int      `json:"route_fallback_count,omitempty"`
	RouteWarnings       []string `json:"route_warnings,omitempty"`
	MailboxCount        int      `json:"mailbox_count,omitempty"`
	MailboxStatus       string   `json:"mailbox_status,omitempty"`
	MailboxResultRef    string   `json:"mailbox_result_ref,omitempty"`
	MailboxSummary      string   `json:"mailbox_summary,omitempty"`
	ElapsedMS           int64    `json:"elapsed_ms"`
	Outcome             string   `json:"outcome,omitempty"`
}

func main() {
	configPath := flag.String("config", strings.TrimSpace(os.Getenv("AICLI_CONFIG")), "aicli config path (default: normal config search)")
	providerName := flag.String("provider", "mdkj", "provider used for the real Chat and Team execution")
	modelName := flag.String("model", "gpt-6.3-astra", "parent/chat model; Team levels fall back to this when unavailable")
	reasoning := flag.String("reasoning", "medium", "parent reasoning effort")
	goal := flag.String("goal", liveDefaultGoal, "goal passed to the Team Run")
	budgetTokens := flag.Int("budget-tokens", 60000, "prompt/turn budget for Chat")
	maxSteps := flag.Int("max-steps", 8, "maximum ReAct steps for the Chat draft turn")
	timeout := flag.Duration("timeout", 8*time.Minute, "overall live E2E timeout")
	keepTemp := flag.Bool("keep-temp", false, "keep the isolated temporary Team database for inspection")
	debugLLM := flag.Bool("debug-llm", false, "log provider requests and errors for live debugging")
	flag.Parse()

	if err := run(*configPath, strings.TrimSpace(*providerName), strings.TrimSpace(*modelName),
		strings.TrimSpace(*reasoning), strings.TrimSpace(*goal), *budgetTokens, *maxSteps, *timeout, *keepTemp, *debugLLM); err != nil {
		fmt.Fprintln(os.Stderr, "team-run-live-e2e:", err)
		os.Exit(1)
	}
}

func run(configPath, providerName, modelName, reasoning, goal string, budgetTokens, maxSteps int, timeout time.Duration, keepTemp, debugLLM bool) error {
	if providerName == "" || modelName == "" || reasoning == "" || goal == "" {
		return errors.New("provider, model, reasoning and goal must be non-empty")
	}
	if budgetTokens <= 0 || maxSteps <= 0 || timeout <= 0 {
		return errors.New("budget-tokens, max-steps and timeout must be positive")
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
	if routing := agentconfig.EffectiveTeamRoutingConfig(cfg); routing != nil && routing.Levels != nil {
		levels := make([]string, 0, len(routing.Levels))
		for level, profile := range routing.Levels {
			levels = append(levels, fmt.Sprintf("%s=%s/%s", level, profile.Provider, profile.Model))
		}
		fmt.Fprintln(os.Stderr, "team routing levels:", strings.Join(levels, ","))
	}
	providerConfigs := runtimeserver.BuildRuntimeProviderConfigs(cfg)
	providerConfig := providerConfigs[providerName]
	if providerConfig == nil {
		return fmt.Errorf("provider %q is not enabled in the selected config", providerName)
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
		runtimeProvider = &debugLLMProvider{ProviderWrapper: wrapper}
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

	root, err := os.MkdirTemp("", "team-run-live-e2e-")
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
	definition, err := seedLiveTeam(ctx, store)
	if err != nil {
		return fmt.Errorf("seed published Team fixture: %w", err)
	}

	sessionManager := runtimechat.NewSessionManager(runtimechat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	mailbox := agentmailbox.NewMemoryStore()
	handler := runtimeapi.NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetSessionManager(sessionManager)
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
			liveAPIKey: {UserID: liveOwnerID, WorkspaceID: liveWorkspaceID},
		},
	})
	defer handler.CloseSessionHub()

	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	doRequest := func(method, path, idempotencyKey, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(ctx, method, path, bytes.NewBufferString(body))
		request.Header.Set("X-API-Key", liveAPIKey)
		request.Header.Set("Content-Type", "application/json")
		if idempotencyKey != "" {
			request.Header.Set("Idempotency-Key", idempotencyKey)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	directoryRecorder := doRequest(http.MethodGet, "/api/runtime/team-directory", "", "")
	if directoryRecorder.Code != http.StatusOK {
		return fmt.Errorf("read published Team directory: HTTP %d: %s", directoryRecorder.Code, directoryRecorder.Body.String())
	}
	if !strings.Contains(directoryRecorder.Body.String(), definition.ID) {
		return fmt.Errorf("published Team directory does not expose seeded definition %s: %s", definition.ID, directoryRecorder.Body.String())
	}

	out := liveResult{
		Provider:   providerName,
		Model:      modelName,
		Reasoning:  reasoning,
		TemplateID: definition.ID,
	}
	started := time.Now()
	finish := func(outcome string, runErr error) error {
		out.ElapsedMS = time.Since(started).Milliseconds()
		if outcome != "" {
			out.Outcome = outcome
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
		if runErr != nil {
			return runErr
		}
		if outcome != "" && outcome != "live_team_run_succeeded" {
			return fmt.Errorf("live Team Run outcome: %s", outcome)
		}
		return nil
	}

	chatBody, err := json.Marshal(map[string]interface{}{
		"messages": []map[string]string{{
			"role": "user",
			"content": "Use the published Team in available_teams (" + liveBlueprint + ") to create an inert Team Run draft " +
				"for this goal: " + goal + " Call team_run_create exactly once with the directory's template_id and version only " +
				"(do not also pass template_key). " +
				"Do not call any other tools or delegate work. After the tool result, briefly report run.id and stop. " +
				"The host will review the preflight and start the Run separately.",
		}},
		"provider":         providerName,
		"model":            modelName,
		"reasoning_effort": reasoning,
		"enable_react":     true,
		"stream":           true,
		"max_steps":        maxSteps,
		"budget_tokens":    budgetTokens,
	})
	if err != nil {
		return fmt.Errorf("encode Chat request: %w", err)
	}
	chatRequest := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/agent/chat", bytes.NewReader(chatBody))
	chatRequest.Header.Set("Accept", "text/event-stream")
	chatRequest.Header.Set("Content-Type", "application/json")
	chatRequest.Header.Set("X-API-Key", liveAPIKey)
	chatRequest.Header.Set("X-Request-ID", "team-run-live-e2e")
	chatRecorder := httptest.NewRecorder()
	router.ServeHTTP(chatRecorder, chatRequest)
	out.ChatHTTPStatus = chatRecorder.Code
	chatBodyText := chatRecorder.Body.String()
	if chatRecorder.Code != http.StatusOK || strings.Contains(chatBodyText, "event: error") {
		excerpt := chatBodyText
		if len(excerpt) > 4000 {
			excerpt = excerpt[:4000]
		}
		fmt.Fprintln(os.Stderr, "chat response excerpt:", excerpt)
		return finish("chat_failed", fmt.Errorf("real Chat draft turn failed: HTTP %d", chatRecorder.Code))
	}

	runs, err := store.ListTeamRuns(ctx, liveOwnerID, liveWorkspaceID, 10)
	if err != nil {
		return fmt.Errorf("list Team Runs after Chat: %w", err)
	}
	if len(runs) != 1 {
		fmt.Fprintln(os.Stderr, "chat response tail:", clipLiveText(tailText(chatBodyText, 6000), 6000))
		return finish("unexpected_draft_count", fmt.Errorf("expected exactly one Team Run draft, got %d", len(runs)))
	}
	draft := runs[0]
	out.RunID = draft.ID
	out.SourceSessionID = draft.SourceSessionID
	out.DraftStatus = draft.Status
	if draft.Status != team.TeamRunStatusDraft {
		return finish("unexpected_draft_status", fmt.Errorf("expected draft status, got %q", draft.Status))
	}
	if draft.SourceSessionID == "" {
		return finish("missing_source_session", errors.New("draft is missing source_session_id attribution"))
	}
	if draft.TemplateID != definition.ID {
		return finish("wrong_template", fmt.Errorf("draft references unexpected template: %q", draft.TemplateID))
	}
	preflight, err := store.PreflightTeamRun(ctx, team.TeamRunPreflightRequest{
		OwnerID: liveOwnerID, WorkspaceID: liveWorkspaceID, RunID: draft.ID,
	})
	if err != nil {
		return fmt.Errorf("preflight draft: %w", err)
	}
	out.DraftPreflightReady = preflight.Ready
	if !preflight.Ready {
		blockers := make([]string, 0, len(preflight.Blockers))
		for _, blocker := range preflight.Blockers {
			blockers = append(blockers, blocker.Code)
		}
		return finish("draft_preflight_blocked", fmt.Errorf("draft preflight is not ready: %s", strings.Join(blockers, ",")))
	}

	startBody := fmt.Sprintf(`{"expected_version":%d}`, draft.Version)
	startRecorder := doRequest(http.MethodPost, "/api/runtime/team-runs/"+draft.ID+"/start", "team-run-live-e2e-start", startBody)
	out.StartHTTPStatus = startRecorder.Code
	if startRecorder.Code != http.StatusOK {
		return finish("start_failed", fmt.Errorf("start Team Run: HTTP %d: %s", startRecorder.Code, startRecorder.Body.String()))
	}
	var startPayload struct {
		Run team.TeamRun `json:"run"`
	}
	if err := json.Unmarshal(startRecorder.Body.Bytes(), &startPayload); err != nil {
		return finish("start_decode_failed", fmt.Errorf("decode start response: %w", err))
	}
	out.StartedStatus = startPayload.Run.Status
	if startPayload.Run.ID != draft.ID || out.StartedStatus != team.TeamRunStatusActive {
		return finish("unexpected_start", fmt.Errorf("expected active Run %s, got %s (%s)", draft.ID, startPayload.Run.ID, out.StartedStatus))
	}

	current, err := waitTerminalRun(ctx, store, draft.ID)
	if err != nil {
		return finish("wait_failed", err)
	}
	out.Status = current.Status
	out.Phase = current.Phase
	out.SummaryState = current.SummaryState

	detailRecorder := doRequest(http.MethodGet, "/api/runtime/team-runs/"+draft.ID, "", "")
	if detailRecorder.Code != http.StatusOK {
		return finish("detail_failed", fmt.Errorf("read Team Run detail: HTTP %d: %s", detailRecorder.Code, detailRecorder.Body.String()))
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
	out.Status = detail.Run.Status
	out.Phase = detail.Run.Phase
	out.SummaryState = detail.Run.SummaryState
	out.SummaryFallback = detail.LatestSummaryFallback
	out.SummaryPreview = clipLiveText(detail.LatestSummary, 240)

	tasks, err := store.ListTasks(ctx, team.TaskFilter{TeamID: current.ID})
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
	events, err := store.ListTeamEvents(ctx, team.TeamEventFilter{TeamID: current.ID})
	if err != nil {
		return finish("events_read_failed", fmt.Errorf("list Team events: %w", err))
	}
	seenModels := map[string]struct{}{}
	seenSources := map[string]struct{}{}
	seenWarnings := map[string]struct{}{}
	for _, event := range events {
		if event.Type != "task.route.resolved" {
			continue
		}
		if model, _ := event.Payload["route_model"].(string); model != "" {
			if _, ok := seenModels[model]; !ok {
				seenModels[model] = struct{}{}
				out.RouteModels = append(out.RouteModels, model)
			}
		}
		if source, _ := event.Payload["route_source"].(string); source != "" {
			if _, ok := seenSources[source]; !ok {
				seenSources[source] = struct{}{}
				out.RouteSources = append(out.RouteSources, source)
			}
		}
		if used, _ := event.Payload["fallback_used"].(bool); used {
			out.RouteFallbackCount++
		}
		if raw, ok := event.Payload["route_reasoning_effort"].(string); ok {
			fmt.Fprintf(os.Stderr, "route task=%s provider=%s model=%s effort=%s source=%s fallback=%v\n",
				event.Payload["task_id"], event.Payload["route_provider"], event.Payload["route_model"],
				raw, event.Payload["route_source"], event.Payload["fallback_used"])
		}
		if raw, ok := event.Payload["route_warnings"].([]interface{}); ok {
			for _, item := range raw {
				if warning, _ := item.(string); warning != "" {
					if _, seen := seenWarnings[warning]; !seen {
						seenWarnings[warning] = struct{}{}
						out.RouteWarnings = append(out.RouteWarnings, warning)
					}
				}
			}
		}
	}

	if err := readParentReport(ctx, mailbox, &out); err != nil {
		return finish("mailbox_read_failed", err)
	}

	switch {
	case detail.Run.Status != string(team.RunStatusDone):
		return finish("team_not_done", fmt.Errorf("Team Run terminal status %q (summary_state=%s, mailbox=%q)", detail.Run.Status, detail.Run.SummaryState, out.MailboxStatus))
	case detail.Run.SummaryState != team.TeamRunSummaryReady:
		return finish("summary_not_ready", fmt.Errorf("terminal Team Run summary_state=%q (fallback=%t)", detail.Run.SummaryState, detail.LatestSummaryFallback))
	case strings.TrimSpace(detail.LatestSummary) == "":
		return finish("summary_empty", errors.New("terminal Team Run has no summary text"))
	case out.TasksDone != out.TaskCount || out.TaskCount == 0:
		return finish("tasks_incomplete", fmt.Errorf("%d/%d tasks completed", out.TasksDone, out.TaskCount))
	case out.MailboxCount != 1 || out.MailboxStatus != string(agentmailbox.StatusCompleted) || out.MailboxSummary == "":
		return finish("parent_mailbox_invalid", fmt.Errorf("expected one completed report with a summary for %s, got %d (%s)", draft.ID, out.MailboxCount, out.MailboxStatus))
	case len(out.RouteModels) == 0:
		return finish("route_audit_missing", errors.New("no task.route.resolved audit event was recorded"))
	}
	for _, model := range out.RouteModels {
		if strings.EqualFold(strings.TrimSpace(model), "gpt-6.1-terra") {
			return finish("route_used_unavailable_model", fmt.Errorf("a task route still targeted unavailable model %q", model))
		}
	}
	return finish("live_team_run_succeeded", nil)
}

// The summary is committed before the terminal reporter appends its message.
// Allow the reporter to finish without advancing the parent's consumer cursor.
func readParentReport(ctx context.Context, mailbox agentmailbox.Store, out *liveResult) error {
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		messages, err := mailbox.ReadAfter(ctx, out.SourceSessionID, agentmailbox.ConsumerParent, 0, 20)
		if err != nil {
			return fmt.Errorf("read parent mailbox: %w", err)
		}
		for _, msg := range messages {
			if msg.Kind == agentmailbox.KindTerminal && msg.ResultRef == "team_run:"+out.RunID {
				out.MailboxCount++
				out.MailboxStatus = string(msg.Status)
				out.MailboxResultRef = msg.ResultRef
				out.MailboxSummary = clipLiveText(msg.Summary, 240)
			}
		}
		if out.MailboxCount > 0 {
			return nil
		}
		select {
		case <-wait.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func waitTerminalRun(ctx context.Context, store *team.SQLiteStore, runID string) (*team.TeamRun, error) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	lastLog := time.Now()
	for {
		run, err := store.GetTeamRun(ctx, liveOwnerID, runID)
		if err != nil {
			return nil, fmt.Errorf("read Team Run while waiting: %w", err)
		}
		if run == nil {
			return nil, errors.New("Team Run disappeared while waiting")
		}
		if team.IsTerminalRunStatus(team.RunStatus(run.Status)) &&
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

func tailText(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[len(value)-limit:]
}

type debugLLMProvider struct {
	*llm.ProviderWrapper
}

func (p *debugLLMProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	logDebugLLMRequest("Call", req)
	resp, err := p.ProviderWrapper.Call(ctx, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "debug-llm Call error:", err)
		return resp, err
	}
	if resp != nil {
		toolNames := make([]string, 0, len(resp.ToolCalls))
		for _, call := range resp.ToolCalls {
			toolNames = append(toolNames, call.Name)
		}
		fmt.Fprintf(os.Stderr, "debug-llm Call ok model=%s content_chars=%d tool_calls=%v finish=%s\n",
			resp.Model, len(resp.Content), toolNames, resp.FinishReason)
	}
	return resp, err
}

func (p *debugLLMProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	logDebugLLMRequest("Stream", req)
	stream, err := p.ProviderWrapper.Stream(ctx, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "debug-llm Stream error:", err)
		return stream, err
	}
	fmt.Fprintf(os.Stderr, "debug-llm Stream opened model=%s\n", req.Model)
	return stream, nil
}

func logDebugLLMRequest(op string, req *llm.LLMRequest) {
	if req == nil {
		fmt.Fprintf(os.Stderr, "debug-llm %s nil request\n", op)
		return
	}
	toolNames := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	selectedMetadata := map[string]interface{}{}
	for _, key := range []string{"parallel_tool_calls", "internal_operation", "max_output_tokens"} {
		if value, ok := req.Metadata[key]; ok {
			selectedMetadata[key] = value
		}
	}
	selectedJSON, _ := json.Marshal(selectedMetadata)
	fmt.Fprintf(os.Stderr, "debug-llm %s provider=%s model=%s max_tokens=%d temp=%v reasoning=%q reasoning_model=%v stream=%v msgs=%d tools=%d meta=%s\n",
		op, req.Provider, req.Model, req.MaxTokens, req.Temperature, req.ReasoningEffort, req.ReasoningModel, req.Stream,
		len(req.Messages), len(toolNames), string(selectedJSON))
	if len(req.Tools) > 0 {
		fmt.Fprintln(os.Stderr, "debug-llm tools:", strings.Join(toolNames, ","))
	}
	if n := len(req.Messages); n > 0 {
		last := req.Messages[n-1]
		fmt.Fprintf(os.Stderr, "debug-llm last_message role=%s content=%q\n", last.Role, clipLiveText(last.Content, 500))
	}
}

func seedLiveTeam(ctx context.Context, store *team.SQLiteStore) (*team.TeamTemplate, error) {
	profiles := []struct {
		key    string
		name   string
		prompt string
	}{
		{
			key:  "live-e2e-lead",
			name: "Live E2E Lead",
			prompt: "You coordinate the Team and produce the final summary. Keep it concise and factual. " +
				"Do not claim work passed without evidence from task results.",
		},
		{
			key:  "live-e2e-analyst",
			name: "Live E2E Analyst",
			prompt: "You are a concise analyst. Use the task goal and dependency outcomes. " +
				"Do not edit files. Before finishing, call team_task_report with task_status=done and a short summary.",
		},
		{
			key:  "live-e2e-checker",
			name: "Live E2E Checker",
			prompt: "You are a concise verification reviewer. Use the task goal and dependency outcomes. " +
				"Do not edit files. Before finishing, call team_task_report with task_status=done and a short summary.",
		},
	}
	roles := make(map[string]agentdef.RoleSpec, len(profiles))
	for _, item := range profiles {
		roles[item.key] = agentdef.RoleSpec{
			SchemaVersion: agentdef.RoleSpecSchemaVersion,
			Name:          item.name,
			RolePrompt:    item.prompt,
		}
	}

	workflow := team.TeamWorkflowConfig{
		SchemaVersion: team.TeamWorkflowSchemaVersion,
		WorkflowKey:   liveWorkflow,
		Name:          "Team Run Live E2E Flow",
		Description:   "Two independent checks followed by a bounded final report.",
		Phases: []team.TeamWorkflowPhase{
			{
				PhaseKey: "inspect",
				Name:     "Independent checks",
				TaskTemplates: []team.TeamWorkflowTaskTemplate{
					{
						TaskKey: "alpha",
						Role:    "analyst",
						GoalTemplate: "State two short facts that explain this topic: {{user_goal}}. " +
							"Keep the answer under 40 words. Call team_task_report with task_status=done and your summary.",
						Deliverables: []string{"analysis_note"},
						Required:     true,
					},
					{
						TaskKey: "beta",
						Role:    "checker",
						GoalTemplate: "Give one concise verification note for this topic: {{user_goal}}. " +
							"Keep the answer under 30 words. Call team_task_report with task_status=done and your summary.",
						Deliverables: []string{"verification_note"},
						Required:     true,
					},
				},
			},
			{
				PhaseKey: "finalize",
				Name:     "Final report",
				TaskTemplates: []team.TeamWorkflowTaskTemplate{
					{
						TaskKey: "report",
						Role:    "analyst",
						GoalTemplate: "Combine the dependency findings for this topic into a two-line final report: {{user_goal}}. " +
							"Call team_task_report with task_status=done and the final report as your summary.",
						Deliverables: []string{"final_report"},
						DependsOn:    []string{"inspect.alpha", "inspect.beta"},
						Required:     true,
					},
				},
			},
		},
		Limits: team.TeamWorkflowLimits{MaxFixCycles: 0, MaxDynamicTasks: 0},
	}

	templateConfig, err := json.Marshal(team.TeamTemplateConfig{
		SchemaVersion: 1,
		TemplateKey:   liveBlueprint,
		Name:          "Team Run Live E2E",
		Description:   "Temporary published Team used by the real-provider live E2E.",
		GoalTemplate:  "{{user_goal}}",
		Lead:          roles["live-e2e-lead"],
		Members: []team.TeamTemplateMember{
			{
				MemberKey: "analyst", DisplayName: "Analyst",
				Role:     roles["live-e2e-analyst"],
				Capacity: 1, TaskAssignmentMode: "role-match", Enabled: true,
			},
			{
				MemberKey: "checker", DisplayName: "Checker",
				Role:     roles["live-e2e-checker"],
				Capacity: 1, TaskAssignmentMode: "role-match", Enabled: true,
			},
		},
		Workflow: &workflow,
		Limits:   team.TeamTemplateLimits{MaxTeammates: 2, MaxTasks: 10, MaxReplanCycles: 0},
	})
	if err != nil {
		return nil, fmt.Errorf("encode template config: %w", err)
	}
	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: liveOwnerID, WorkspaceID: liveWorkspaceID, Name: "Team Run Live E2E",
		Description: "Temporary published Team used by the real-provider live E2E.", Config: templateConfig,
	})
	if err != nil {
		return nil, fmt.Errorf("create blueprint definition: %w", err)
	}
	published, _, err := store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: liveOwnerID, WorkspaceID: liveWorkspaceID, TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: liveOwnerID,
	})
	if err != nil {
		return nil, fmt.Errorf("publish blueprint definition: %w", err)
	}
	return published, nil
}
