//go:build ignore

// Command team-composer-live-e2e invokes the Team Composer HTTP surface with a
// real configured provider against an isolated Team store. It proves that the
// tool-free adapter produces a structurally valid, reference-resolvable
// Team Template proposal without mutating the target template or creating Runs.
//
// From backend/:
//
//	go run ./scripts/team-composer-live-e2e.go --provider mdkj --model gpt-6.3-astra --reasoning medium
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
	runtimeapi "github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const (
	composerLiveOwnerID     = "team-composer-live-owner"
	composerLiveWorkspaceID = "team-composer-live-workspace"
	composerLiveAPIKey      = "team-composer-live-key"
	composerLiveWorkflowKey = "feature-delivery"
	composerLiveRequestID   = "team-composer-live-e2e"
)

type composerLiveResult struct {
	Provider         string                         `json:"provider"`
	Model            string                         `json:"model"`
	Reasoning        string                         `json:"reasoning"`
	HTTPStatus       int                            `json:"http_status"`
	Valid            bool                           `json:"valid"`
	Findings         []team.ComposerProposalFinding `json:"findings,omitempty"`
	TemplateKey      string                         `json:"template_key,omitempty"`
	TemplateName     string                         `json:"template_name,omitempty"`
	MemberCount      int                            `json:"member_count,omitempty"`
	EmbeddedWorkflow string                         `json:"embedded_workflow,omitempty"`
	ContentHash      string                         `json:"content_hash,omitempty"`
	TemplateVersion  int64                          `json:"template_version"`
	RunCount         int                            `json:"run_count"`
	ElapsedMS        int64                          `json:"elapsed_ms"`
	Outcome          string                         `json:"outcome"`
}

type composerLiveResponse struct {
	Proposal        team.ComposerProposal          `json:"proposal"`
	Valid           bool                           `json:"valid"`
	Findings        []team.ComposerProposalFinding `json:"findings"`
	TemplateID      string                         `json:"template_id"`
	ExpectedVersion int64                          `json:"expected_version"`
	Provenance      team.ComposerProvenance        `json:"provenance"`
	Composer        map[string]interface{}         `json:"composer"`
	RequestID       string                         `json:"request_id"`
}

func main() {
	configPath := flag.String("config", strings.TrimSpace(os.Getenv("AICLI_CONFIG")), "aicli config path (default: normal config search)")
	providerName := flag.String("provider", "mdkj", "provider used for Team Composer")
	modelName := flag.String("model", "gpt-6.3-astra", "model used for Team Composer")
	reasoning := flag.String("reasoning", "medium", "reasoning effort")
	prompt := flag.String("prompt", "Propose a small team for backend code review: a lead and one backend reviewer. Embed complete RoleSpecs for every role, keep the scope bounded, and explain any gaps.", "user request passed to Team Composer")
	timeout := flag.Duration("timeout", 3*time.Minute, "overall timeout")
	keepTemp := flag.Bool("keep-temp", false, "keep the isolated Team database")
	flag.Parse()
	if err := run(*configPath, strings.TrimSpace(*providerName), strings.TrimSpace(*modelName), strings.TrimSpace(*reasoning), strings.TrimSpace(*prompt), *timeout, *keepTemp); err != nil {
		fmt.Fprintln(os.Stderr, "team-composer-live-e2e:", err)
		os.Exit(1)
	}
}

func run(configPath, providerName, modelName, reasoning, prompt string, timeout time.Duration, keepTemp bool) error {
	if providerName == "" || modelName == "" || reasoning == "" || prompt == "" {
		return errors.New("provider, model, reasoning and prompt must be non-empty")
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
	providerConfig := runtimeserver.BuildRuntimeProviderConfigs(cfg)[providerName]
	if providerConfig == nil {
		return fmt.Errorf("provider %q is not enabled in the selected config", providerName)
	}
	provider, err := llm.NewProvider(providerConfig)
	if err != nil {
		return fmt.Errorf("initialize provider %q: %w", providerName, err)
	}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: providerName, DefaultModel: modelName, DefaultTimeout: timeout, MaxRetries: 0,
	})
	if err := llmRuntime.RegisterProvider(providerName, provider); err != nil {
		return fmt.Errorf("register provider %q: %w", providerName, err)
	}

	root, err := os.MkdirTemp("", "team-composer-live-e2e-")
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
	definition, err := seedComposerLiveTeam(ctx, store)
	if err != nil {
		return fmt.Errorf("seed Composer fixture: %w", err)
	}

	handler := runtimeapi.NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetLLMRuntime(llmRuntime)
	handler.SetScopeResolverConfig(runtimeapi.ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]runtimeapi.UsageScope{
			composerLiveAPIKey: {UserID: composerLiveOwnerID, WorkspaceID: composerLiveWorkspaceID},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	body, err := json.Marshal(map[string]interface{}{
		"prompt":           prompt,
		"provider":         providerName,
		"model":            modelName,
		"reasoning_effort": reasoning,
		"lead_session_id":  "team-composer-live-session",
	})
	if err != nil {
		return fmt.Errorf("encode compose request: %w", err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/runtime/team-templates/"+definition.ID+"/compose", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-API-Key", composerLiveAPIKey)
	request.Header.Set("X-Request-ID", composerLiveRequestID)
	recorder := httptest.NewRecorder()
	started := time.Now()
	router.ServeHTTP(recorder, request)

	result := composerLiveResult{
		Provider: providerName, Model: modelName, Reasoning: reasoning,
		HTTPStatus: recorder.Code, ElapsedMS: time.Since(started).Milliseconds(), TemplateVersion: definition.Version,
	}
	runs, listErr := store.ListTeamRuns(context.Background(), composerLiveOwnerID, composerLiveWorkspaceID, 10)
	if listErr != nil {
		return listErr
	}
	result.RunCount = len(runs)
	if recorder.Code != http.StatusOK {
		fmt.Fprintln(os.Stderr, "compose response excerpt:", clipComposerText(recorder.Body.String(), 4000))
		result.Outcome = "http_error"
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return fmt.Errorf("Team Composer API returned HTTP %d", recorder.Code)
	}
	var response composerLiveResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		return fmt.Errorf("decode compose response: %w", err)
	}
	result.Valid = response.Valid
	result.Findings = response.Findings
	result.TemplateKey = response.Proposal.Template.TemplateKey
	result.TemplateName = response.Proposal.Template.Name
	result.MemberCount = len(response.Proposal.Template.Members)
	if workflow := response.Proposal.Template.Workflow; workflow != nil {
		result.EmbeddedWorkflow = workflow.WorkflowKey
	}
	result.ContentHash = response.Proposal.ContentHash
	unchanged, err := store.GetTeamTemplate(context.Background(), composerLiveOwnerID, definition.ID)
	if err != nil {
		return err
	}
	if unchanged.Version != definition.Version || string(unchanged.Config) != string(definition.Config) {
		result.Outcome = "template_mutated_by_compose"
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return errors.New("compose unexpectedly mutated the target template")
	}
	if len(runs) != 0 {
		result.Outcome = "compose_created_run"
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return errors.New("compose unexpectedly created a Team Run")
	}
	if response.Provenance.Adapter != "llm-tool-free-v1" || response.Provenance.RequestID != composerLiveRequestID {
		result.Outcome = "unexpected_provenance"
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return fmt.Errorf("unexpected provenance: %+v", response.Provenance)
	}
	if !response.Valid {
		result.Outcome = "invalid_proposal"
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return fmt.Errorf("real provider proposal is not valid: %+v", response.Findings)
	}
	result.Outcome = "compose_proposal_ready"
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return err
	}
	return nil
}

func seedComposerLiveTeam(ctx context.Context, store *team.SQLiteStore) (*team.TeamTemplate, error) {
	role := agentdef.RoleSpec{
		SchemaVersion: agentdef.RoleSpecSchemaVersion,
		Name:          "Engineering",
		Description:   "General engineering role for bounded backend review work.",
		RolePrompt:    "Review the requested backend scope and report concise, evidence-based findings.",
	}

	workflow := team.TeamWorkflowConfig{
		SchemaVersion: team.TeamWorkflowSchemaVersion,
		WorkflowKey:   composerLiveWorkflowKey,
		Name:          "Feature Delivery",
		Description:   "A bounded feature review workflow.",
		Phases: []team.TeamWorkflowPhase{{
			PhaseKey: "review",
			Name:     "Review",
			TaskTemplates: []team.TeamWorkflowTaskTemplate{{
				TaskKey:      "inspect",
				Role:         "backend",
				GoalTemplate: "Review the requested backend scope for {{user_goal}} and report actionable findings.",
				Deliverables: []string{"review_notes"},
				Required:     true,
			}},
		}},
		Limits: team.TeamWorkflowLimits{MaxFixCycles: 1, MaxDynamicTasks: 2},
	}

	templateConfig, err := json.Marshal(team.TeamTemplateConfig{
		SchemaVersion: 1,
		TemplateKey:   "composer-live-target",
		Name:          "Composer Live Target",
		Description:   "Draft target for the live Composer verification.",
		GoalTemplate:  "{{user_goal}}",
		Lead:          role,
		Members: []team.TeamTemplateMember{{
			MemberKey: "backend", DisplayName: "Backend Engineer",
			Role:     role,
			Capacity: 1, TaskAssignmentMode: "role-match", Enabled: true,
		}},
		Workflow: &workflow,
		Limits:   team.TeamTemplateLimits{MaxTeammates: 2, MaxTasks: 10, MaxReplanCycles: 0},
	})
	if err != nil {
		return nil, err
	}
	return store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: composerLiveOwnerID, WorkspaceID: composerLiveWorkspaceID,
		Name: "Composer Live Target", Description: "Draft target for the live Composer verification.", Config: templateConfig,
	})
}

func clipComposerText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}
