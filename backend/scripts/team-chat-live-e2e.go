//go:build ignore

// Command team-chat-live-e2e runs one real provider-backed /api/agent/chat
// turn against an isolated temporary Team store. It proves that the model can
// see a published Team directory entry and create an owner/workspace-scoped,
// source-session-attributed Team Run draft through the actual Runtime API.
//
// It deliberately does not call team_run_start: starting a Run requires the
// explicit one-shot approval flow in the Runtime UI.
//
// From backend/:
//
//	go run ./scripts/team-chat-live-e2e.go --provider mdkj --model gpt-6.1-terra --reasoning max
//
// Pass --config to select a config explicitly. Otherwise normal aicli config
// resolution is used. Credentials are loaded from the configured auth store;
// no API keys are printed or written by this harness.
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
	runtimeapi "github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const (
	smokeOwnerID     = "team-chat-live-smoke"
	smokeWorkspaceID = "team-chat-live-workspace"
	smokeAPIKey      = "team-chat-live-smoke-key"
)

type result struct {
	Provider          string   `json:"provider"`
	Model             string   `json:"model"`
	Reasoning         string   `json:"reasoning"`
	HTTPStatus        int      `json:"http_status"`
	RequestID         string   `json:"request_id,omitempty"`
	DefinitionID      string   `json:"definition_id,omitempty"`
	RunID             string   `json:"run_id,omitempty"`
	RunStatus         string   `json:"run_status,omitempty"`
	SourceSessionID   string   `json:"source_session_id,omitempty"`
	PreflightReady    bool     `json:"preflight_ready"`
	PreflightBlockers []string `json:"preflight_blockers,omitempty"`
	ToolCallObserved  bool     `json:"team_run_create_tool_observed"`
	Started           bool     `json:"started"`
	Outcome           string   `json:"outcome"`
}

func main() {
	configPath := flag.String("config", strings.TrimSpace(os.Getenv("AICLI_CONFIG")), "aicli config path (default: normal config search)")
	providerName := flag.String("provider", "mdkj", "provider used for the real Chat call")
	modelName := flag.String("model", "gpt-6.1-terra", "model used for the real Chat call")
	reasoning := flag.String("reasoning", "max", "reasoning effort")
	budgetTokens := flag.Int("budget-tokens", 30000, "prompt/turn budget for Chat")
	maxSteps := flag.Int("max-steps", 8, "maximum ReAct steps")
	timeout := flag.Duration("timeout", 3*time.Minute, "overall smoke timeout")
	keepTemp := flag.Bool("keep-temp", false, "keep the isolated temporary Team database for inspection")
	flag.Parse()

	if err := run(*configPath, strings.TrimSpace(*providerName), strings.TrimSpace(*modelName),
		strings.TrimSpace(*reasoning), *budgetTokens, *maxSteps, *timeout, *keepTemp); err != nil {
		fmt.Fprintln(os.Stderr, "team-chat-live-e2e:", err)
		os.Exit(1)
	}
}

func run(configPath, providerName, modelName, reasoning string, budgetTokens, maxSteps int, timeout time.Duration, keepTemp bool) error {
	if providerName == "" || modelName == "" || reasoning == "" {
		return errors.New("provider, model, and reasoning must be non-empty")
	}
	if budgetTokens <= 0 || maxSteps <= 0 || timeout <= 0 {
		return errors.New("budget-tokens, max-steps, and timeout must be positive")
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
	providerConfigs := runtimeserver.BuildRuntimeProviderConfigs(cfg)
	providerConfig := providerConfigs[providerName]
	if providerConfig == nil {
		return fmt.Errorf("provider %q is not enabled in the selected config", providerName)
	}
	provider, err := llm.NewProvider(providerConfig)
	if err != nil {
		return fmt.Errorf("initialize provider %q: %w", providerName, err)
	}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: providerName,
		DefaultModel:    modelName,
		DefaultTimeout:  timeout,
		MaxRetries:      0,
	})
	if err := llmRuntime.RegisterProvider(providerName, provider); err != nil {
		return fmt.Errorf("register provider %q: %w", providerName, err)
	}

	root, err := os.MkdirTemp("", "team-chat-live-e2e-")
	if err != nil {
		return fmt.Errorf("create isolated temp directory: %w", err)
	}
	if !keepTemp {
		defer os.RemoveAll(root)
	}
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(root, "team.sqlite")})
	if err != nil {
		return fmt.Errorf("open isolated Team store: %w", err)
	}
	defer store.Close()

	definition, err := seedPublishedBlueprint(context.Background(), store)
	if err != nil {
		return fmt.Errorf("seed published Team fixture: %w", err)
	}

	sessionManager := runtimechat.NewSessionManager(runtimechat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler := runtimeapi.NewHandler(skill.NewRegistry(nil), nil, nil)
	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	runtimeConfig.Agent.DefaultProvider = providerName
	runtimeConfig.Agent.DefaultModel = modelName
	runtimeConfig.Agent.MaxMaxSteps = maxSteps
	handler.SetRuntimeConfig(runtimeConfig, "")
	handler.SetAICLIConfig(cfg)
	handler.SetSessionManager(sessionManager)
	handler.SetTeamStore(store)
	handler.SetLLMRuntime(llmRuntime)
	handler.SetScopeResolverConfig(runtimeapi.ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]runtimeapi.UsageScope{
			smokeAPIKey: {UserID: smokeOwnerID, WorkspaceID: smokeWorkspaceID},
		},
	})
	defer handler.CloseSessionHub()

	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	requestBody, err := json.Marshal(map[string]interface{}{
		"messages": []map[string]string{{
			"role":    "user",
			"content": "Use the published Team Blueprint in available_teams to create an inert Team Run draft for this goal: verify the real provider Chat-to-Team-Run integration. Do not call team_run_start. After the draft tool result, briefly report the run id and preflight status.",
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

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/agent/chat", bytes.NewReader(requestBody))
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-API-Key", smokeAPIKey)
	request.Header.Set("X-Request-ID", "team-chat-live-e2e")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	responseBody := recorder.Body.String()
	out := result{
		Provider:         providerName,
		Model:            modelName,
		Reasoning:        reasoning,
		HTTPStatus:       recorder.Code,
		RequestID:        recorder.Header().Get("X-Request-ID"),
		DefinitionID:     definition.ID,
		ToolCallObserved: strings.Contains(responseBody, "team_run_create"),
	}
	runs, err := store.ListTeamRuns(context.Background(), smokeOwnerID, smokeWorkspaceID, 10)
	if err != nil {
		return fmt.Errorf("read Team Run after Chat: %w", err)
	}
	if len(runs) == 1 {
		run := runs[0]
		out.RunID = run.ID
		out.RunStatus = string(run.Status)
		out.SourceSessionID = run.SourceSessionID
		preflight, preflightErr := store.PreflightTeamRun(context.Background(), team.TeamRunPreflightRequest{
			OwnerID: smokeOwnerID, WorkspaceID: smokeWorkspaceID, RunID: run.ID,
		})
		if preflightErr != nil {
			return fmt.Errorf("read Team Run preflight: %w", preflightErr)
		}
		out.PreflightReady = preflight.Ready
		for _, blocker := range preflight.Blockers {
			out.PreflightBlockers = append(out.PreflightBlockers, blocker.Code)
		}
	}
	if keepTemp {
		fmt.Fprintln(os.Stderr, "isolated_temp_dir:", root)
	}

	switch {
	case recorder.Code != http.StatusOK:
		out.Outcome = "chat_http_error"
	case strings.Contains(responseBody, "event: error"):
		out.Outcome = "chat_stream_error"
	case !out.ToolCallObserved:
		out.Outcome = "team_run_create_tool_not_observed"
	case len(runs) != 1:
		out.Outcome = fmt.Sprintf("expected_one_run_got_%d", len(runs))
	case out.RunStatus != team.TeamRunStatusDraft:
		out.Outcome = "unexpected_run_status"
	case out.SourceSessionID == "":
		out.Outcome = "missing_source_session_attribution"
	default:
		out.Outcome = "chat_created_attributed_draft"
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	if out.Outcome != "chat_created_attributed_draft" {
		if len(responseBody) > 4000 {
			responseBody = responseBody[:4000]
		}
		fmt.Fprintln(os.Stderr, "response_excerpt:", responseBody)
		return fmt.Errorf("live Chat verification outcome: %s", out.Outcome)
	}
	if !out.PreflightReady {
		fmt.Fprintln(os.Stderr, "note: draft was created but preflight is not ready; no Run was started")
	}
	return nil
}

func seedPublishedBlueprint(ctx context.Context, store *team.SQLiteStore) (*team.TeamDefinition, error) {
	profileConfig, err := json.Marshal(team.TeammateProfile{
		SchemaVersion: 1,
		ProfileKey:    "live-smoke-reviewer",
		Name:          "Live Smoke Reviewer",
		RolePrompt:    "Review the requested work and report a concise outcome.",
	})
	if err != nil {
		return nil, err
	}
	profile, err := store.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
		OwnerID: smokeOwnerID, WorkspaceID: smokeWorkspaceID, CreatedBy: smokeOwnerID, Config: profileConfig,
	})
	if err != nil {
		return nil, err
	}
	if _, err = store.PublishTeamProfile(ctx, team.TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: smokeOwnerID, WorkspaceID: smokeWorkspaceID, ExpectedVersion: 1, Version: 1,
	}); err != nil {
		return nil, err
	}
	blueprintConfig, err := json.Marshal(team.TeamBlueprint{
		SchemaVersion: 1,
		BlueprintKey:  "live-smoke-review-team",
		Name:          "Live Smoke Review Team",
		Description:   "A temporary published Team Blueprint for a real Chat tool-call smoke test.",
		GoalTemplate:  "{{user_goal}}",
		LeadProfileRef: team.TeamBlueprintProfileReference{
			ProfileKey: profile.ProfileKey,
			Version:    1,
		},
		Members: []team.TeamBlueprintMember{{
			MemberKey:   "reviewer",
			DisplayName: "Reviewer",
			ProfileRef:  team.TeamBlueprintProfileReference{ProfileKey: profile.ProfileKey, Version: 1},
			Capacity:    1,
			Enabled:     true,
		}},
		Limits: team.TeamBlueprintLimits{MaxTeammates: 1, MaxTasks: 8, MaxReplanCycles: 0},
	})
	if err != nil {
		return nil, err
	}
	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: smokeOwnerID, WorkspaceID: smokeWorkspaceID, Name: "Live Smoke Review Team",
		Description: "Temporary real-provider Chat smoke fixture.", Config: blueprintConfig,
	})
	if err != nil {
		return nil, err
	}
	if _, _, err = store.PublishTeamDefinition(ctx, team.TeamDefinitionBlueprintRequest{
		OwnerID: smokeOwnerID, WorkspaceID: smokeWorkspaceID, DefinitionID: definition.ID,
		ExpectedVersion: 1, CreatedBy: smokeOwnerID,
	}); err != nil {
		return nil, err
	}
	return definition, nil
}
