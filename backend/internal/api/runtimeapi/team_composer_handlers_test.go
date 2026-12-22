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
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type teamComposerAPIProvider struct {
	mu       sync.Mutex
	requests []*llm.LLMRequest
	content  string
	err      error
}

func (p *teamComposerAPIProvider) Name() string { return "composer-api-provider" }

func (p *teamComposerAPIProvider) setContent(content string) {
	p.mu.Lock()
	p.content = content
	p.mu.Unlock()
}

func (p *teamComposerAPIProvider) setError(err error) {
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
}

func (p *teamComposerAPIProvider) Call(_ context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	content, err := p.content, p.err
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &llm.LLMResponse{Content: content, Model: req.Model}, nil
}

func (p *teamComposerAPIProvider) Stream(context.Context, *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, errors.New("unexpected stream call")
}

func (p *teamComposerAPIProvider) CountTokens(text string) int { return len(text) / 4 }

func (p *teamComposerAPIProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{MaxContextTokens: 128000, SupportsStreaming: true}
}

func (p *teamComposerAPIProvider) CheckHealth(context.Context) error { return nil }

func (p *teamComposerAPIProvider) capturedRequests() []*llm.LLMRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*llm.LLMRequest(nil), p.requests...)
}

type teamComposerAPIFixture struct {
	store      *team.SQLiteStore
	definition *team.TeamTemplate
	handler    *Handler
	router     *mux.Router
	provider   *teamComposerAPIProvider
}

func newTeamComposerAPIFixture(t *testing.T) *teamComposerAPIFixture {
	t.Helper()
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-composer-api.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "alice", WorkspaceID: "workspace-a", Name: "Composer Target",
		Description: "Draft definition composed through the Team Composer API.",
		Config:      runtimeTemplateConfigWithWorkflow("feature-delivery"),
	})
	require.NoError(t, err)

	provider := &teamComposerAPIProvider{}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: provider.Name(),
		DefaultModel:    "composer-model",
		MaxRetries:      0,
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
	return &teamComposerAPIFixture{
		store: store, definition: definition, handler: handler, router: router, provider: provider,
	}
}

func (f *teamComposerAPIFixture) do(t *testing.T, method, path, apiKey, requestID, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	request.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		request.Header.Set("X-API-Key", apiKey)
	}
	if requestID != "" {
		request.Header.Set("X-Request-ID", requestID)
	}
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func composerAPIProposalContent(t *testing.T, blueprint json.RawMessage) string {
	t.Helper()
	raw, err := json.Marshal(map[string]interface{}{
		"template": blueprint,
		"role_suggestions": []map[string]interface{}{{
			"role":         "backend",
			"member_key":   "backend",
			"display_name": "Backend Engineer",
			"rationale":    "Owns the bounded implementation work.",
		}},
		"risks": []map[string]string{{
			"path": "template.limits", "code": "single_member", "message": "Only one member is proposed.", "severity": "info",
		}},
	})
	require.NoError(t, err)
	return string(raw)
}

func TestTeamComposerAPIProposesAndAppliesDraftWithoutExecuting(t *testing.T) {
	f := newTeamComposerAPIFixture(t)
	f.provider.setContent(composerAPIProposalContent(t, runtimeTemplateConfigWithWorkflow("feature-delivery")))

	composeBody := `{"prompt":"Design a focused backend review team.","provider":"composer-api-provider","model":"composer-model","reasoning_effort":"medium","lead_session_id":"lead-session-1"}`
	compose := f.do(t, http.MethodPost, "/api/runtime/team-templates/"+f.definition.ID+"/compose", "alice-a", "composer-request-1", composeBody)
	require.Equal(t, http.StatusOK, compose.Code, compose.Body.String())
	var payload struct {
		Proposal        team.ComposerProposal          `json:"proposal"`
		Canonical       json.RawMessage                `json:"canonical_proposal"`
		Valid           bool                           `json:"valid"`
		Findings        []team.ComposerProposalFinding `json:"findings"`
		TemplateID      string                         `json:"template_id"`
		ExpectedVersion int64                          `json:"expected_version"`
		Provenance      team.ComposerProvenance        `json:"provenance"`
		Capabilities    map[string]string              `json:"capabilities"`
		Composer        map[string]interface{}         `json:"composer"`
		RequestID       string                         `json:"request_id"`
	}
	require.NoError(t, json.Unmarshal(compose.Body.Bytes(), &payload))
	require.True(t, payload.Valid, compose.Body.String())
	require.Empty(t, payload.Findings)
	require.NotEmpty(t, payload.Canonical)
	require.Equal(t, f.definition.ID, payload.TemplateID)
	require.Equal(t, int64(1), payload.ExpectedVersion)
	require.Equal(t, "composer-request-1", payload.RequestID)
	require.Equal(t, team.ComposerProvenance{
		RequestID:       "composer-request-1",
		Adapter:         runtimehost.ComposerAdapterLLM,
		LeadSessionID:   "lead-session-1",
		Provider:        "composer-api-provider",
		Model:           "composer-model",
		ReasoningEffort: "medium",
	}, payload.Provenance)
	require.Equal(t, payload.Provenance, payload.Proposal.Provenance)
	require.Equal(t, team.ComposerProposalContentHash(payload.Proposal), payload.Proposal.ContentHash)
	require.Equal(t, "supported", payload.Capabilities["template_compose"])
	require.Equal(t, runtimehost.ComposerAdapterLLM, payload.Composer["adapter"])
	require.Equal(t, false, payload.Composer["tools_enabled"])
	require.Equal(t, false, payload.Composer["skills_enabled"])
	require.Equal(t, false, payload.Composer["persisted"])

	requests := f.provider.capturedRequests()
	require.Len(t, requests, 1)
	llmRequest := requests[0]
	require.Empty(t, llmRequest.Tools, "Composer requests must be tool-free")
	require.True(t, llmRequest.Stream)
	require.Equal(t, "composer-api-provider", llmRequest.Provider)
	require.Equal(t, "composer-model", llmRequest.Model)
	require.Len(t, llmRequest.Messages, 2)
	userMessage := llmRequest.Messages[1].Content
	require.Contains(t, userMessage, "Design a focused backend review team.")
	require.Contains(t, userMessage, `"name":"Engineering Lead"`)
	require.Contains(t, userMessage, `"workflow_key":"feature-delivery"`)

	// Composition is proposal-only: the definition and Team resources are
	// unchanged until a separate, explicit draft update.
	unchanged, err := f.store.GetTeamTemplate(context.Background(), "alice", f.definition.ID)
	require.NoError(t, err)
	require.NotNil(t, unchanged)
	require.Equal(t, int64(1), unchanged.Version)
	require.Equal(t, f.definition.Config, unchanged.Config)
	runs, err := f.store.ListTeamRuns(context.Background(), "alice", "workspace-a", 10)
	require.NoError(t, err)
	require.Empty(t, runs)

	// The normal definition PATCH is the explicit save confirmation. It remains
	// a draft and does not publish or start a Run.
	updateBody, err := json.Marshal(map[string]interface{}{
		"expected_version": payload.ExpectedVersion,
		"name":             "Composed Backend Review Team",
		"description":      "Saved from the reviewed Composer proposal.",
		"config":           payload.Proposal.Template,
	})
	require.NoError(t, err)
	update := f.do(t, http.MethodPatch, "/api/runtime/team-templates/"+f.definition.ID, "alice-a", "composer-save-1", string(updateBody))
	require.Equal(t, http.StatusOK, update.Code, update.Body.String())
	var saved struct {
		Template team.TeamTemplate `json:"template"`
	}
	require.NoError(t, json.Unmarshal(update.Body.Bytes(), &saved))
	require.Equal(t, int64(2), saved.Template.Version)
	require.Equal(t, team.TeamTemplateStatusDraft, saved.Template.Status)
	require.Equal(t, "Composed Backend Review Team", saved.Template.Name)
	runs, err = f.store.ListTeamRuns(context.Background(), "alice", "workspace-a", 10)
	require.NoError(t, err)
	require.Empty(t, runs)
}

func TestTeamComposerAPIReportsInvalidEmbeddedRoleWithoutPersisting(t *testing.T) {
	f := newTeamComposerAPIFixture(t)
	var blueprint map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(runtimeTemplateConfigWithWorkflow("feature-delivery"), &blueprint))
	blueprint["lead"] = json.RawMessage(`{"schema_version":1,"name":""}`)
	invalidBlueprint, err := json.Marshal(blueprint)
	require.NoError(t, err)
	f.provider.setContent(composerAPIProposalContent(t, invalidBlueprint))

	compose := f.do(t, http.MethodPost, "/api/runtime/team-templates/"+f.definition.ID+"/compose", "alice-a", "composer-request-2",
		`{"prompt":"Design a team with an invalid role.","provider":"composer-api-provider","model":"composer-model","reasoning_effort":"medium"}`)
	require.Equal(t, http.StatusOK, compose.Code, compose.Body.String())
	var payload struct {
		Valid    bool                           `json:"valid"`
		Findings []team.ComposerProposalFinding `json:"findings"`
	}
	require.NoError(t, json.Unmarshal(compose.Body.Bytes(), &payload))
	require.False(t, payload.Valid)
	require.NotEmpty(t, payload.Findings)
	found := false
	for _, finding := range payload.Findings {
		if finding.Code == "invalid_role" && finding.Path == "template.lead.name" {
			found = true
			require.Equal(t, "error", finding.Severity)
		}
	}
	require.True(t, found, "invalid embedded RoleSpec must be reported: %+v", payload.Findings)

	unchanged, err := f.store.GetTeamTemplate(context.Background(), "alice", f.definition.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), unchanged.Version)
}

func TestTeamComposerAPIHandlesInvalidModelTextAndProviderFailures(t *testing.T) {
	f := newTeamComposerAPIFixture(t)
	f.provider.setContent("not a JSON proposal")
	compose := f.do(t, http.MethodPost, "/api/runtime/team-templates/"+f.definition.ID+"/compose", "alice-a", "composer-invalid-json",
		`{"prompt":"Design a review team.","provider":"composer-api-provider","model":"composer-model"}`)
	require.Equal(t, http.StatusOK, compose.Code, compose.Body.String())
	var payload struct {
		Valid    bool                           `json:"valid"`
		Findings []team.ComposerProposalFinding `json:"findings"`
	}
	require.NoError(t, json.Unmarshal(compose.Body.Bytes(), &payload))
	require.False(t, payload.Valid)
	require.NotEmpty(t, payload.Findings)
	require.Equal(t, "invalid_object", payload.Findings[0].Code)

	f.provider.setContent("   ")
	empty := f.do(t, http.MethodPost, "/api/runtime/team-templates/"+f.definition.ID+"/compose", "alice-a", "composer-empty",
		`{"prompt":"Design a review team.","provider":"composer-api-provider","model":"composer-model"}`)
	require.Equal(t, http.StatusUnprocessableEntity, empty.Code, empty.Body.String())
	require.Contains(t, empty.Body.String(), "TEAM_COMPOSER_RESPONSE_INVALID")

	f.provider.setError(errors.New("synthetic composer upstream failure"))
	failed := f.do(t, http.MethodPost, "/api/runtime/team-templates/"+f.definition.ID+"/compose", "alice-a", "composer-provider-error",
		`{"prompt":"Design a review team.","provider":"composer-api-provider","model":"composer-model"}`)
	require.Equal(t, http.StatusBadGateway, failed.Code, failed.Body.String())
	require.Contains(t, failed.Body.String(), "TEAM_COMPOSER_GENERATION_FAILED")
}

func TestTeamComposerAPIRejectsUnauthenticatedBadRequestsAndWrongScope(t *testing.T) {
	f := newTeamComposerAPIFixture(t)
	validBody := `{"prompt":"Design a review team.","provider":"composer-api-provider","model":"composer-model"}`
	path := "/api/runtime/team-templates/" + f.definition.ID + "/compose"

	unauthenticated := f.do(t, http.MethodPost, path, "", "composer-unauth", validBody)
	require.Equal(t, http.StatusUnauthorized, unauthenticated.Code, unauthenticated.Body.String())

	unknownField := f.do(t, http.MethodPost, path, "alice-a", "composer-unknown-field",
		`{"prompt":"Design a review team.","provider":"composer-api-provider","model":"composer-model","unexpected":true}`)
	require.Equal(t, http.StatusBadRequest, unknownField.Code, unknownField.Body.String())

	missingPrompt := f.do(t, http.MethodPost, path, "alice-a", "composer-missing-prompt",
		`{"provider":"composer-api-provider","model":"composer-model"}`)
	require.Equal(t, http.StatusBadRequest, missingPrompt.Code, missingPrompt.Body.String())

	badProvider := f.do(t, http.MethodPost, path, "alice-a", "composer-bad-provider",
		`{"prompt":"Design a review team.","provider":"missing-provider","model":"composer-model"}`)
	require.Equal(t, http.StatusBadRequest, badProvider.Code, badProvider.Body.String())
	require.Contains(t, badProvider.Body.String(), "TEAM_COMPOSER_ROUTE_UNAVAILABLE")

	wrongWorkspace := f.do(t, http.MethodPost, path, "alice-b", "composer-wrong-scope", validBody)
	require.Equal(t, http.StatusNotFound, wrongWorkspace.Code, wrongWorkspace.Body.String())

	require.Empty(t, f.provider.capturedRequests(), "invalid requests must not call the model")
}

func TestTeamComposerAPICreateModeProposesAndSavesNewDraft(t *testing.T) {
	f := newTeamComposerAPIFixture(t)
	f.provider.setContent(composerAPIProposalContent(t, runtimeTemplateConfigWithWorkflow("feature-delivery")))

	compose := f.do(t, http.MethodPost, "/api/runtime/team-templates/compose", "alice-a", "composer-create-1",
		`{"prompt":"Create a focused backend review team.","provider":"composer-api-provider","model":"composer-model","reasoning_effort":"medium"}`)
	require.Equal(t, http.StatusOK, compose.Code, compose.Body.String())

	var rawPayload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(compose.Body.Bytes(), &rawPayload))
	require.NotContains(t, rawPayload, "template_id", "new-composition responses target no existing Definition")
	require.NotContains(t, rawPayload, "expected_version")
	var payload struct {
		Proposal     team.ComposerProposal          `json:"proposal"`
		Valid        bool                           `json:"valid"`
		Findings     []team.ComposerProposalFinding `json:"findings"`
		Provenance   team.ComposerProvenance        `json:"provenance"`
		Capabilities map[string]string              `json:"capabilities"`
		RequestID    string                         `json:"request_id"`
	}
	require.NoError(t, json.Unmarshal(compose.Body.Bytes(), &payload))
	require.True(t, payload.Valid, compose.Body.String())
	require.Empty(t, payload.Findings)
	require.Equal(t, "composer-create-1", payload.RequestID)
	require.Equal(t, "team-composer-composer-create-1", payload.Provenance.LeadSessionID)
	require.Equal(t, team.ComposerProposalContentHash(payload.Proposal), payload.Proposal.ContentHash)
	require.Equal(t, "supported", payload.Capabilities["template_compose"])

	requests := f.provider.capturedRequests()
	require.Len(t, requests, 1)
	require.Empty(t, requests[0].Tools)
	require.True(t, requests[0].Stream)
	userMessage := requests[0].Messages[1].Content
	require.Contains(t, userMessage, "Create a focused backend review team.")
	require.NotContains(t, userMessage, "<current_template>")
	require.NotContains(t, userMessage, "<published_profiles>")

	definitions, err := f.store.ListTeamTemplates(context.Background(), "alice", "workspace-a", 20)
	require.NoError(t, err)
	require.Len(t, definitions, 1, "composition alone must not create a Template")
	runs, err := f.store.ListTeamRuns(context.Background(), "alice", "workspace-a", 20)
	require.NoError(t, err)
	require.Empty(t, runs)

	createBody, err := json.Marshal(map[string]interface{}{
		"name":        "Composed Backend Review Team",
		"description": "Created from the reviewed AI Composer proposal.",
		"config":      payload.Proposal.Template,
	})
	require.NoError(t, err)
	created := f.do(t, http.MethodPost, "/api/runtime/team-templates", "alice-a", "composer-create-save-1", string(createBody))
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var saved struct {
		Template     team.TeamTemplate `json:"template"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &saved))
	require.Equal(t, "Composed Backend Review Team", saved.Template.Name)
	require.Equal(t, team.TeamTemplateStatusDraft, saved.Template.Status)
	require.Equal(t, int64(1), saved.Template.Version)
	require.Equal(t, "supported", saved.Capabilities["template_compose"])
	runs, err = f.store.ListTeamRuns(context.Background(), "alice", "workspace-a", 20)
	require.NoError(t, err)
	require.Empty(t, runs)
}
