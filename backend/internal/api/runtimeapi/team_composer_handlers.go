package runtimeapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gorilla/mux"

	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const (
	composerUserPromptLimit         = 4096
	composerDefinitionExcerptLimit  = 2000
	composerCombinedPromptRuneLimit = 16000
)

type composeTeamTemplateAPIRequest struct {
	Prompt          string `json:"prompt"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	LeadSessionID   string `json:"lead_session_id,omitempty"`
}

// ComposeTeamTemplate asks the configured LLM, through the tool-free
// ComposerSession adapter, for a reviewable Template proposal. It never
// mutates the definition, publishes a version, or creates a Team Run. The
// caller persists an approved proposal through the normal draft update CAS.
func (h *Handler) ComposeTeamTemplate(w http.ResponseWriter, r *http.Request) {
	h.composeTeamTemplate(w, r, strings.TrimSpace(mux.Vars(r)["id"]))
}

// ComposeNewTeamTemplate asks the configured LLM for a reviewable Team Template
// proposal for a new draft. It targets no existing template and persists
// nothing; the caller saves an approved proposal through the normal create
// endpoint.
func (h *Handler) ComposeNewTeamTemplate(w http.ResponseWriter, r *http.Request) {
	h.composeTeamTemplate(w, r, "")
}

func (h *Handler) composeTeamTemplate(w http.ResponseWriter, r *http.Request, templateID string) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	if h.llmRuntime == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_COMPOSER_UNAVAILABLE",
			"Team Composer requires a configured LLM runtime", "unavailable", true)
		return
	}
	var definition *team.TeamTemplate
	if templateID != "" {
		current, err := store.GetTeamTemplate(r.Context(), identity.OwnerID, templateID)
		if err != nil {
			writeTeamProductStoreError(w, r, err)
			return
		}
		if current == nil || current.WorkspaceID != identity.WorkspaceID {
			writeTeamProductError(w, r, http.StatusNotFound, "TEAM_TEMPLATE_NOT_FOUND",
				"Team Template not found", "not_found", false)
			return
		}
		if current.ArchivedAt != nil || current.Status == team.TeamTemplateStatusArchived {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_TEMPLATE_ARCHIVED",
				"Archived Team Templates cannot be composed", "conflict", false)
			return
		}
		definition = current
	}

	var request composeTeamTemplateAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	userPrompt := strings.TrimSpace(request.Prompt)
	if userPrompt == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_INVALID",
			"prompt is required", "validation", false)
		return
	}
	if utf8.RuneCountInString(userPrompt) > composerUserPromptLimit {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_INVALID",
			fmt.Sprintf("prompt must be at most %d characters", composerUserPromptLimit), "validation", false)
		return
	}

	provider, model, reasoningEffort, ok := h.resolveComposerRoute(w, r, request)
	if !ok {
		return
	}

	prompt := buildTeamComposerPrompt(userPrompt, definition)
	if utf8.RuneCountInString(prompt) > composerCombinedPromptRuneLimit {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_PROMPT_TOO_LARGE",
			"Team Composer prompt exceeds the supported size after adding catalog context", "validation", false)
		return
	}

	requestID := teamProductRequestID(w, r)
	leadSessionID := firstNonEmptyAPIString(
		request.LeadSessionID,
		strings.TrimSpace(r.Header.Get("X-Session-ID")),
		"team-composer-"+requestID,
	)
	sessionRequest := team.ComposerSessionRequest{
		Adapter:         runtimehost.ComposerAdapterLLM,
		RequestID:       requestID,
		LeadSessionID:   leadSessionID,
		Prompt:          prompt,
		Provider:        provider,
		Model:           model,
		ReasoningEffort: reasoningEffort,
		Boundary: team.ComposerSessionBoundary{
			PermissionMode: team.ComposerSessionPermissionModeNone,
		},
	}
	if err := team.ValidateComposerSessionRequest(sessionRequest); err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_INVALID",
			"Team Composer session request is invalid: "+truncateComposerError(err), "validation", false)
		return
	}

	adapter := runtimehost.NewLLMComposerSession(h.llmRuntime)
	sessionResponse, err := adapter.Generate(r.Context(), sessionRequest)
	if err != nil {
		if errors.Is(err, team.ErrComposerSessionContractInvalid) {
			writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_COMPOSER_RESPONSE_INVALID",
				"Team Composer model response violated the session contract: "+truncateComposerError(err), "validation", false)
			return
		}
		target := "new"
		if definition != nil {
			target = definition.ID
		}
		logger.Warnf("team composer generation failed target=%s request=%s: %v", target, requestID, err)
		writeTeamProductError(w, r, http.StatusBadGateway, "TEAM_COMPOSER_GENERATION_FAILED",
			"Team Composer model generation failed", "unavailable", true)
		return
	}
	if err := team.ValidateComposerSessionResponse(sessionRequest, sessionResponse); err != nil {
		writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_COMPOSER_RESPONSE_INVALID",
			"Team Composer model response violated the session contract: "+truncateComposerError(err), "validation", false)
		return
	}

	canonical, proposal, findings := team.ParseComposerProposalText(sessionResponse.Text, sessionResponse.Provenance)
	if findings == nil {
		findings = []team.ComposerProposalFinding{}
	}
	valid := canonical != nil
	for _, finding := range findings {
		if finding.Severity == "error" {
			valid = false
		}
	}
	payload := map[string]interface{}{
		"proposal":     proposal,
		"valid":        valid,
		"findings":     findings,
		"provenance":   sessionResponse.Provenance,
		"capabilities": h.teamTemplateCapabilities(store),
		"composer": map[string]interface{}{
			"adapter":        runtimehost.ComposerAdapterLLM,
			"tools_enabled":  false,
			"skills_enabled": false,
			"persisted":      false,
		},
		"request_id": requestID,
	}
	if definition != nil {
		payload["template_id"] = definition.ID
		payload["expected_version"] = definition.Version
	}
	if len(canonical) > 0 {
		payload["canonical_proposal"] = canonical
	}
	writeTeamProductJSON(w, http.StatusOK, payload)
}

func (h *Handler) resolveComposerRoute(w http.ResponseWriter, r *http.Request, request composeTeamTemplateAPIRequest) (string, string, string, bool) {
	runtimeConfig := h.resolveRuntimeConfig(UsageScope{})
	provider := strings.TrimSpace(request.Provider)
	model := strings.TrimSpace(request.Model)
	reasoningEffort := strings.TrimSpace(request.ReasoningEffort)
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
	if strings.TrimSpace(provider) == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_ROUTE_UNAVAILABLE",
			"provider is required when no default provider is configured", "validation", false)
		return "", "", "", false
	}
	resolvedProvider := strings.TrimSpace(catalog.ResolveProviderName(provider))
	if resolvedProvider == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_ROUTE_UNAVAILABLE",
			fmt.Sprintf("provider %q is not configured", provider), "validation", false)
		return "", "", "", false
	}
	provider = resolvedProvider
	if model == "" {
		model = strings.TrimSpace(catalog.DefaultModel(provider))
	}
	if model == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_ROUTE_UNAVAILABLE",
			fmt.Sprintf("provider %q has no model for Team Composer", provider), "validation", false)
		return "", "", "", false
	}
	if supported, known := catalog.SupportsModel(provider, model); known && !supported {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_COMPOSER_ROUTE_UNAVAILABLE",
			fmt.Sprintf("model %q is not available for provider %q", model, provider), "validation", false)
		return "", "", "", false
	}
	return provider, model, reasoningEffort, true
}

func buildTeamComposerPrompt(userPrompt string, definition *team.TeamTemplate) string {
	templateID := ""
	templateName := ""
	templateDescription := ""
	templateConfig := ""
	if definition != nil {
		templateID = strings.TrimSpace(definition.ID)
		templateName = composerPromptText(definition.Name, 200)
		templateDescription = composerPromptText(definition.Description, 500)
		templateConfig = composerPromptText(string(definition.Config), composerDefinitionExcerptLimit)
	}
	lines := []string{"<user_request>", userPrompt, "</user_request>", ""}
	if definition != nil {
		lines = append(lines,
			"<current_template>",
			"template_id: "+templateID,
			"name: "+templateName,
			"description: "+templateDescription,
			"config_excerpt: "+templateConfig,
			"</current_template>",
			"",
		)
	}
	lines = append(lines,
		"Return exactly one Team Composer proposal JSON object using only the schema and rules in the system instruction.",
	)
	return strings.Join(lines, "\n")
}

func composerPromptText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "..."
}

func truncateComposerError(err error) string {
	if err == nil {
		return ""
	}
	message := strings.Join(strings.Fields(err.Error()), " ")
	runes := []rune(message)
	if len(runes) <= 240 {
		return message
	}
	return string(runes[:240]) + "..."
}
