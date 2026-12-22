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
//	go run ./scripts/team-chat-live-e2e.go --provider mdkj --model gpt-6.3-astra --reasoning medium --budget-tokens 120000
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
	"sync/atomic"
	"time"

	"github.com/gorilla/mux"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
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
	TemplateID        string   `json:"template_id,omitempty"`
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
	modelName := flag.String("model", "gpt-6.3-astra", "model used for the real Chat call")
	reasoning := flag.String("reasoning", "max", "reasoning effort")
	budgetTokens := flag.Int("budget-tokens", 120000, "prompt/turn budget for Chat; multi-step tool use needs enough budget for the follow-up prompt")
	maxSteps := flag.Int("max-steps", 8, "maximum ReAct steps")
	timeout := flag.Duration("timeout", 3*time.Minute, "overall smoke timeout")
	keepTemp := flag.Bool("keep-temp", false, "keep the isolated temporary Team database for inspection")
	debugLLM := flag.Bool("debug-llm", false, "log provider requests, tool calls, and stream progress")
	flag.Parse()

	if err := run(*configPath, strings.TrimSpace(*providerName), strings.TrimSpace(*modelName),
		strings.TrimSpace(*reasoning), *budgetTokens, *maxSteps, *timeout, *keepTemp, *debugLLM); err != nil {
		fmt.Fprintln(os.Stderr, "team-chat-live-e2e:", err)
		os.Exit(1)
	}
}

func run(configPath, providerName, modelName, reasoning string, budgetTokens, maxSteps int, timeout time.Duration, keepTemp, debugLLM bool) error {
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
	var runtimeProvider llm.Provider = provider
	if debugLLM {
		wrapper, ok := provider.(*llm.ProviderWrapper)
		if !ok {
			return fmt.Errorf("provider %q returned %T, cannot attach debug wrapper", providerName, provider)
		}
		runtimeProvider = &chatDebugLLMProvider{ProviderWrapper: wrapper}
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
			"content": "Use the published Team Template in available_teams to create an inert Team Run draft for this goal: verify the real provider Chat-to-Team-Run integration. Call team_run_create exactly once. Do not call team_run_start, do not call any other tools, and do not run shell commands. After the team_run_create tool result, briefly report the run id and preflight status, then stop.",
		}},
		"provider":         providerName,
		"model":            modelName,
		"reasoning_effort": reasoning,
		"permission_mode":  "dont_ask",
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
		TemplateID:       definition.ID,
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
			if len(responseBody) > 8000 {
				fmt.Fprintln(os.Stderr, "response_tail:", responseBody[len(responseBody)-4000:])
			} else {
				fmt.Fprintln(os.Stderr, "response_tail:", responseBody[4000:])
			}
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

func seedPublishedBlueprint(ctx context.Context, store *team.SQLiteStore) (*team.TeamTemplate, error) {
	role := agentdef.RoleSpec{
		SchemaVersion: agentdef.RoleSpecSchemaVersion,
		Name:          "Live Smoke Reviewer",
		RolePrompt:    "Review the requested work and report a concise outcome.",
	}
	templateConfig, err := json.Marshal(team.TeamTemplateConfig{
		SchemaVersion: 1,
		TemplateKey:   "live-smoke-review-team",
		Name:          "Live Smoke Review Team",
		Description:   "A temporary published Team Template for a real Chat tool-call smoke test.",
		GoalTemplate:  "{{user_goal}}",
		Lead:          role,
		Members: []team.TeamTemplateMember{{
			MemberKey:   "reviewer",
			DisplayName: "Reviewer",
			Role:        role,
			Capacity:    1,
			Enabled:     true,
		}},
		Limits: team.TeamTemplateLimits{MaxTeammates: 1, MaxTasks: 8, MaxReplanCycles: 0},
	})
	if err != nil {
		return nil, err
	}
	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: smokeOwnerID, WorkspaceID: smokeWorkspaceID, Name: "Live Smoke Review Team",
		Description: "Temporary real-provider Chat smoke fixture.", Config: templateConfig,
	})
	if err != nil {
		return nil, err
	}
	if _, _, err = store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: smokeOwnerID, WorkspaceID: smokeWorkspaceID, TemplateID: definition.ID,
		ExpectedVersion: 1, CreatedBy: smokeOwnerID,
	}); err != nil {
		return nil, err
	}
	return definition, nil
}

type chatDebugLLMProvider struct {
	*llm.ProviderWrapper
}

var chatDebugRequestSeq atomic.Uint64

func (p *chatDebugLLMProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	seq := chatDebugRequestSeq.Add(1)
	chatLogDebugRequest(seq, "Call", req)
	started := time.Now()
	resp, err := p.ProviderWrapper.Call(ctx, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "debug-llm[%d] Call error after %s: %v\n", seq, time.Since(started).Round(time.Millisecond), err)
		return resp, err
	}
	if resp != nil {
		toolCalls := make([]string, 0, len(resp.ToolCalls))
		for _, call := range resp.ToolCalls {
			argsJSON, _ := json.Marshal(call.Args)
			fmt.Fprintf(os.Stderr, "debug-llm[%d] tool_call name=%s args=%s\n",
				seq, call.Name, clipChatDebugText(string(argsJSON), 800))
			toolCalls = append(toolCalls, call.Name)
		}
		fmt.Fprintf(os.Stderr, "debug-llm[%d] Call ok after %s model=%s content_chars=%d tool_calls=%v finish=%s\n",
			seq, time.Since(started).Round(time.Millisecond), resp.Model, len(resp.Content), toolCalls, resp.FinishReason)
	}
	return resp, err
}

func (p *chatDebugLLMProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	seq := chatDebugRequestSeq.Add(1)
	chatLogDebugRequest(seq, "Stream", req)
	started := time.Now()
	stream, err := p.ProviderWrapper.Stream(ctx, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream error after %s: %v\n", seq, time.Since(started).Round(time.Millisecond), err)
		return stream, err
	}
	fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream opened after %s\n", seq, time.Since(started).Round(time.Millisecond))
	if stream == nil {
		return stream, nil
	}
	out := make(chan llm.StreamChunk)
	go func() {
		defer close(out)
		chunks := 0
		toolNames := make([]string, 0, 4)
		lastChunkAt := time.Now()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case chunk, ok := <-stream:
				if !ok {
					fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream closed chunks=%d tools=%v after %s last_chunk_age=%s\n",
						seq, chunks, toolNames, time.Since(started).Round(time.Millisecond), time.Since(lastChunkAt).Round(time.Millisecond))
					return
				}
				chunks++
				lastChunkAt = time.Now()
				if chunk.Error != "" {
					fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream chunk error: %s\n", seq, chunk.Error)
				}
				if chunk.Type == llm.EventTypeToolCall || chunk.Type == llm.EventTypeToolStart || chunk.Type == llm.EventTypeToolEnd {
					name := ""
					if chunk.ToolCall != nil {
						name = chunk.ToolCall.Name
					} else if chunk.Delta != nil {
						name = chunk.Delta.Name
					}
					if name != "" {
						toolNames = append(toolNames, name)
						fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream tool event type=%s name=%s\n", seq, chunk.Type, name)
					}
				}
				select {
				case out <- chunk:
				case <-ctx.Done():
					fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream consumer stopped after %s chunks=%d: %v\n",
						seq, time.Since(started).Round(time.Millisecond), chunks, ctx.Err())
					return
				}
			case <-ticker.C:
				fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream waiting chunks=%d last_chunk_age=%s ctx_err=%v\n",
					seq, chunks, time.Since(lastChunkAt).Round(time.Millisecond), ctx.Err())
			case <-ctx.Done():
				fmt.Fprintf(os.Stderr, "debug-llm[%d] Stream context done after %s chunks=%d: %v\n",
					seq, time.Since(started).Round(time.Millisecond), chunks, ctx.Err())
				return
			}
		}
	}()
	return out, nil
}

func chatLogDebugRequest(seq uint64, op string, req *llm.LLMRequest) {
	if req == nil {
		fmt.Fprintf(os.Stderr, "debug-llm[%d] %s nil request\n", seq, op)
		return
	}
	tools := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		tools = append(tools, tool.Name)
	}
	fmt.Fprintf(os.Stderr, "debug-llm[%d] %s provider=%s model=%s stream=%v max_tokens=%d reasoning=%q msgs=%d tools=%d\n",
		seq, op, req.Provider, req.Model, req.Stream, req.MaxTokens, req.ReasoningEffort, len(req.Messages), len(tools))
	if len(tools) > 0 {
		fmt.Fprintf(os.Stderr, "debug-llm[%d] tools=%s\n", seq, strings.Join(tools, ","))
	}
	if n := len(req.Messages); n > 0 {
		last := req.Messages[n-1]
		fmt.Fprintf(os.Stderr, "debug-llm[%d] last_message role=%s content=%q\n",
			seq, last.Role, clipChatDebugText(last.Content, 700))
	}
}

func clipChatDebugText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}
