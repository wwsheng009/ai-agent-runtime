package commands

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/providercompat"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
	"github.com/wwsheng009/ai-agent-runtime/internal/providerops"
	"github.com/wwsheng009/ai-agent-runtime/internal/siteaccount"
)

const (
	providerAuthModeAPIKey = "api_key"
	providerAuthModeOAuth  = "oauth"

	providerLoginProtocolAuto        = "auto"
	providerLoginProtocolOpenAIImage = "openai_image"

	// loginProviderPageSize controls how many providers are shown per page
	// during interactive login selection.
	loginProviderPageSize = 15
)

type providerLoginPrompter interface {
	PromptText(label, current string, required bool) (string, error)
	PromptSecret(label, currentMasked string, required bool) (string, error)
	PrintLine(line string)
}

// providerLoginSelectPrompter is the optional searchable-picker extension of
// providerLoginPrompter. Prompters that implement it (the unified chat
// prompter) let the login flow replace the numbered text picker with the
// full-screen instant-search + up/down-navigation picker shared with /model.
// The default fallback keeps working for CLI/TUI/test prompters.
//
// PromptSelect returns:
//   - the chosen option and cancelled=false on success;
//   - cancelled=true when the user aborts (Esc/q/interrupt);
//   - ui.ErrFullScreenUnavailable when the environment cannot host the
//     full-screen list, in which case the caller must fall back to the
//     numbered text picker.
//
// allowCreate prepends a leading "create new" row (used for providers: the
// user may type a brand-new provider name that is not in the list yet).
type providerLoginSelectPrompter interface {
	providerLoginPrompter
	PromptSelect(label, kind string, options []string, current string, allowCreate bool) (string, bool, error)
}

// providerLoginSelectRawPrompter is the optional extension for prompters that
// can host a full-screen picker over a caller-built item list (used by the
// template/custom choice, whose rows come from preset templates rather than
// from an options slice). Prompters without it fall back to the numbered text
// list rendered by the caller.
type providerLoginSelectRawPrompter interface {
	PromptSelectRaw(label, kind string, items []ui.FullScreenListItem) (index int, cancelled bool, err error)
}

// errChatLoginPickerCancelled reports that the user aborted a full-screen
// login selection. It maps to a neutral "已取消" result instead of an error.
var errChatLoginPickerCancelled = errors.New("login picker cancelled")

type providerLoginRequest struct {
	Context       context.Context
	Config        *config.Config
	ConfigPath    string
	ProviderName  string
	LoginProtocol string
	AuthMode      string
	BaseURL       string
	APIKey        string
	ModelsPath    string
	DefaultModel  string
	SetDefault    bool
	DryRun        bool
	Yes           bool
	Interactive   bool
	Timeout       time.Duration
	Prompter      providerLoginPrompter

	AuthRef       string
	AuthStorePath string
	OAuthIssuer   string
	OAuthClientID string
	OAuthTimeout  time.Duration

	ModelCardCatalogPath string
	DisableModelCards    bool
	ModelCardsStrict     bool
	SkipModelProbe       bool

	// Site type / account snapshot options (best-effort unless RequireAccount).
	SiteType       string
	SkipSiteDetect bool
	SkipAccount    bool
	RequireAccount bool

	// Optional New-API account credentials (system access token + subject user id).
	// Token is never written to config.yaml; it is stored via account_auth_ref.
	NewAPIAccessToken string
	NewAPIUserID      string

	// ProviderTemplate, when set on a NEW provider, pre-fills protocol /
	// base URL / models path from a preset-extracted template before the
	// interactive prompts run. The user then only confirms the pre-filled
	// fields and supplies the API key. Ignored when the provider already
	// exists (updating keeps the user's own configuration).
	ProviderTemplate *config.ProviderLoginTemplate
}

type providerLoginResult struct {
	ProviderName            string                                    `json:"provider"`
	Protocol                string                                    `json:"protocol"`
	LoginProtocol           string                                    `json:"login_protocol"`
	AuthMode                string                                    `json:"auth_mode"`
	AuthRef                 string                                    `json:"auth_ref,omitempty"`
	APIKeyRef               string                                    `json:"api_key_ref,omitempty"`
	BaseURL                 string                                    `json:"base_url"`
	ModelsPath              string                                    `json:"models_path"`
	ModelsEndpoint          string                                    `json:"models_endpoint"`
	ModelsVerifiedAt        string                                    `json:"models_verified_at"`
	SupportedModels         []string                                  `json:"supported_models"`
	DefaultModel            string                                    `json:"default_model"`
	Models                  []providerModelInfo                       `json:"models,omitempty"`
	ProviderConfigs         []providerLoginGeneratedProviderInfo      `json:"provider_configs,omitempty"`
	ModelsSkippedByProtocol []providerLoginModelSkippedByProtocolInfo `json:"models_skipped_by_protocol,omitempty"`
	ModelCardsApplied       []providerLoginModelCardAppliedInfo       `json:"model_cards_applied,omitempty"`
	ModelCardsSkipped       []providerLoginModelCardSkippedInfo       `json:"model_cards_skipped,omitempty"`
	ModelCardWarnings       []providerLoginModelCardWarning           `json:"model_card_warnings,omitempty"`
	ModelProbes             []providerops.ModelProbeMatrix            `json:"model_probes,omitempty"`
	ModelProbeWarnings      []string                                  `json:"model_probe_warnings,omitempty"`
	Created                 bool                                      `json:"created"`
	Updated                 bool                                      `json:"updated"`
	DryRun                  bool                                      `json:"dry_run"`
	ConfigPath              string                                    `json:"config_path,omitempty"`
	AuthStorePath           string                                    `json:"auth_store_path,omitempty"`
	APIKeyMasked            string                                    `json:"api_key_masked,omitempty"`
	SetDefault              bool                                      `json:"set_default"`
	SiteType                string                                    `json:"site_type,omitempty"`
	SiteTypeConfidence      string                                    `json:"site_type_confidence,omitempty"`
	SiteTypeDetectedAt      string                                    `json:"site_type_detected_at,omitempty"`
	SiteTypeScores          map[string]int                            `json:"site_type_scores,omitempty"`
	Account                 *config.ProviderAccountSnapshot           `json:"account,omitempty"`
	AccountView             *siteaccount.AccountView                  `json:"account_view,omitempty"`
	AccountAuthRef          string                                    `json:"account_auth_ref,omitempty"`
	BalanceLine             string                                    `json:"balance_line,omitempty"`
	SiteAccountWarnings     []string                                  `json:"site_account_warnings,omitempty"`
}

type providerLoginModelCardAppliedInfo struct {
	Model  string   `json:"model"`
	CardID string   `json:"card_id"`
	Fields []string `json:"fields,omitempty"`
}

type providerLoginGeneratedProviderInfo struct {
	ProviderName     string   `json:"provider"`
	Protocol         string   `json:"protocol"`
	LoginProtocol    string   `json:"login_protocol"`
	ProviderTemplate string   `json:"provider_template,omitempty"`
	DefaultModel     string   `json:"default_model"`
	SupportedModels  []string `json:"supported_models"`
	Created          bool     `json:"created"`
	Updated          bool     `json:"updated"`
}

type providerLoginModelCardSkippedInfo struct {
	Model  string `json:"model"`
	Reason string `json:"reason"`
}

type providerLoginModelSkippedByProtocolInfo struct {
	Model                       string `json:"model"`
	CurrentProtocol             string `json:"current_protocol,omitempty"`
	CurrentProviderTemplate     string `json:"current_provider_template,omitempty"`
	RecommendedProtocol         string `json:"recommended_protocol,omitempty"`
	RecommendedProviderTemplate string `json:"recommended_provider_template,omitempty"`
	Reason                      string `json:"reason"`
}

type providerLoginModelCardWarning struct {
	Source  string `json:"source,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func runProviderLogin(req providerLoginRequest) (*providerLoginResult, error) {
	ctx := req.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg := req.Config
	if cfg == nil {
		cfg = &config.Config{}
	}
	if cfg.Providers.Items == nil {
		cfg.Providers.Items = make(map[string]config.Provider)
	}
	configPath := strings.TrimSpace(req.ConfigPath)
	if configPath == "" && cfg != nil {
		configPath = strings.TrimSpace(cfg.ConfigFilePath)
	}

	providerName, err := resolveLoginProviderNameWithTemplates(&req, cfg)
	if err != nil {
		return nil, err
	}
	existing, exists := cfg.Providers.Items[providerName]

	// Preset template prefill (new providers only): the template supplies
	// protocol / base URL / models path so the interactive prompts below act
	// as confirmations with the preset values as defaults. Updating an
	// existing provider keeps the user's own configuration untouched.
	if !exists && req.ProviderTemplate != nil {
		tmpl := req.ProviderTemplate
		if strings.TrimSpace(req.LoginProtocol) == "" {
			req.LoginProtocol = tmpl.Protocol
		}
		if strings.TrimSpace(req.BaseURL) == "" {
			req.BaseURL = tmpl.BaseURL
		}
		if strings.TrimSpace(req.ModelsPath) == "" {
			req.ModelsPath = tmpl.ModelsPath
		}
		if req.Interactive && req.Prompter != nil && strings.TrimSpace(tmpl.PresetName) != "" {
			req.Prompter.PrintLine(fmt.Sprintf("使用 preset 模板 %s：protocol=%s base_url=%s", tmpl.PresetName, tmpl.Protocol, tmpl.BaseURL))
		}
	}

	loginProtocol, authMode, err := resolveLoginProtocolAndMode(req, existing, exists)
	if err != nil {
		return nil, err
	}
	runtimeProtocol := runtimeProtocolForLoginProtocol(loginProtocol)
	candidate := existing
	candidate.Enabled = true
	candidate.Protocol = runtimeProtocol
	candidate.AuthMode = authMode

	if baseURL, err := resolveLoginBaseURL(req, existing, exists); err != nil {
		return nil, err
	} else {
		candidate.BaseURL = baseURL
	}

	resolvedAPIKey := ""
	apiKeyRef := ""
	var oauthRecord *config.ProviderAuthRecord
	if authMode == providerAuthModeOAuth {
		record, authRef, err := runCodexOAuthDeviceLogin(ctx, req, providerName)
		if err != nil {
			return nil, err
		}
		oauthRecord = record
		candidate.APIKey = record.AccessToken
		candidate.AuthMode = providerAuthModeOAuth
		candidate.AuthRef = authRef
		candidate.APIKeyRef = ""
	} else {
		apiKey, err := resolveLoginAPIKey(req, existing, exists)
		if err != nil {
			return nil, err
		}
		resolvedAPIKey = apiKey
		candidate.APIKey = apiKey
		candidate.AuthMode = providerAuthModeAPIKey
		candidate.AuthRef = ""
		apiKeyRef = resolveLoginAPIKeyRef(existing, exists, providerName)
		candidate.APIKeyRef = apiKeyRef
	}

	modelsTimeout := req.Timeout
	if modelsTimeout <= 0 {
		modelsTimeout = 60 * time.Second
	}
	// Model-list validation and protocol probing are one discovery operation.
	// Sharing a deadline prevents a slow /models response from being followed
	// by a second full probe budget, which otherwise makes login latency vary
	// substantially with the number of protocol fallbacks.
	modelsCtx, cancelModels := context.WithTimeout(ctx, modelsTimeout)
	defer cancelModels()
	modelsResult, modelsPath, validationLoginProtocol, err := validateProviderLoginModels(modelsCtx, cfg, providerName, candidate, loginProtocol, req.ModelsPath, modelsTimeout)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fallbackResult, fallbackPath, fallbackProtocol, fallbackErr := resolveProviderLoginModelsManually(req, candidate, loginProtocol, err)
		if fallbackErr != nil {
			return nil, fallbackErr
		}
		modelsResult = fallbackResult
		modelsPath = fallbackPath
		validationLoginProtocol = fallbackProtocol
	}
	candidate.ModelsPath = modelsPath

	modelCardCatalog, modelCardWarnings, err := loadProviderLoginModelCardCatalog(req, cfg)
	if err != nil {
		return nil, err
	}
	modelsResult.Models = normalizeProviderLoginModelsForProtocol(modelsResult.Models, validationLoginProtocol)
	groupingProtocol := loginProtocol
	if isAutoLoginProtocol(groupingProtocol) {
		groupingProtocol = validationLoginProtocol
	}
	var modelProbes []providerops.ModelProbeMatrix
	var modelProbeWarnings []string
	if isAutoLoginProtocol(loginProtocol) && authMode == providerAuthModeAPIKey && !req.SkipModelProbe {
		if req.Interactive && req.Prompter != nil {
			req.Prompter.PrintLine("自动协议识别：对缺少协议映射的模型发送最小补全探测（可能产生少量费用；--skip-model-probe 可跳过）。")
		}
		probeProvider := candidate
		if exists && strings.TrimSpace(existing.Protocol) != "" {
			// /models may validate as openai even for a saved Codex provider.
			// Keep its custom completion path attached to its original protocol.
			probeProvider.Protocol = existing.Protocol
		}
		discovery, err := providerops.ProbeUnclassifiedLoginModels(modelsCtx, providerops.LoginProbeRequest{
			Config: cfg, ProviderName: providerName, LoginProtocol: groupingProtocol,
			Provider: probeProvider, Models: modelsResult.Models, Catalog: modelCardCatalog,
			DefaultModel: firstNonEmptyText(req.DefaultModel, candidate.DefaultModel), Timeout: modelsTimeout,
		})
		if err != nil {
			return nil, fmt.Errorf("auto protocol probe: %w", err)
		}
		modelCardCatalog, modelsResult.Models = discovery.Catalog, discovery.Models
		modelProbes, modelProbeWarnings = discovery.Probes, discovery.Warnings
		if len(modelsResult.Models) == 0 {
			return nil, fmt.Errorf("no models remain after auto protocol probes: %s", strings.Join(modelProbeWarnings, "; "))
		}
	}
	modelGroups := groupProviderLoginModelsByProviderTemplate(providerName, groupingProtocol, loginProtocol, candidate, modelsResult.Models, modelCardCatalog, authMode)
	modelGroups = ensureExplicitProviderLoginModelGroup(loginProtocol, candidate, modelsResult.Models, modelGroups, modelCardCatalog, authMode)
	primaryGroupIndex := selectPrimaryProviderLoginModelGroup(modelGroups, loginProtocol, candidate, modelCardCatalog)
	if primaryGroupIndex < 0 {
		return nil, fmt.Errorf("models endpoint returned no supported models")
	}
	// Discovery may move the requested default out of the largest fallback
	// group. In auto mode prefer a group that actually supports that default.
	if isAutoLoginProtocol(loginProtocol) && strings.TrimSpace(req.DefaultModel) != "" &&
		!stringInListFold(req.DefaultModel, providerModelIDs(modelGroups[primaryGroupIndex].Models)) {
		for i, group := range modelGroups {
			if stringInListFold(req.DefaultModel, providerModelIDs(group.Models)) {
				primaryGroupIndex = i
				break
			}
		}
	}
	primaryGroup := modelGroups[primaryGroupIndex]
	loginProtocol = primaryGroup.LoginProtocol
	runtimeProtocol = primaryGroup.RuntimeProtocol
	candidate.Protocol = runtimeProtocol
	modelsForLogin := primaryGroup.Models
	if primaryGroup.HasTemplate {
		previousProviderTemplate, hasPreviousProviderTemplate := resolveProviderLoginPreviousProviderTemplate(modelCardCatalog, existing, exists)
		previousDefaults := providerLoginTemplateDefaults{}
		if hasPreviousProviderTemplate {
			previousDefaults = providerLoginProviderTemplateDefaults(existing, previousProviderTemplate)
		}
		applyProviderLoginProviderTemplateDefaults(&candidate, primaryGroup.ProviderTemplate, previousDefaults, hasPreviousProviderTemplate)
	}
	if len(modelsForLogin) == 0 {
		return nil, fmt.Errorf("models endpoint returned no supported models for protocol %q", loginProtocol)
	}

	supportedModels := providerModelIDs(modelsForLogin)
	defaultModel, err := resolveLoginDefaultModel(req, candidate, supportedModels)
	if err != nil {
		return nil, err
	}
	candidate.SupportedModels = supportedModels
	candidate.DefaultModel = defaultModel
	candidate.ModelsVerifiedAt = modelsResult.VerifiedAt
	discoveredCapabilities, modelCardsApplied, modelCardsSkipped := buildProviderLoginModelCapabilitiesForLogin(providerName, loginProtocol, candidate, modelsForLogin, modelCardCatalog)
	if len(discoveredCapabilities) > 0 {
		candidate.ModelCapabilities = discoveredCapabilities
	}
	additionalProviders, additionalModelCardsApplied, additionalModelCardsSkipped, err := buildProviderLoginAdditionalGroupedProviders(
		req,
		cfg,
		providerName,
		candidate,
		modelGroups,
		primaryGroupIndex,
		modelCardCatalog,
		modelsResult.VerifiedAt,
		authMode,
	)
	if err != nil {
		return nil, err
	}
	modelCardsApplied = append(modelCardsApplied, additionalModelCardsApplied...)
	modelCardsSkipped = append(modelCardsSkipped, additionalModelCardsSkipped...)
	providerConfigs := providerLoginGeneratedProviderInfos(providerName, candidate, primaryGroup, exists, additionalProviders)

	siteAccount, err := enrichProviderLoginSiteAccount(ctx, req, providerName, &candidate, resolvedAPIKey, authMode)
	if err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !req.DryRun {
		resolvedConfigPath, err := ensureWritableAICLIConfigPath(cfg, configPath)
		if err != nil {
			return nil, fmt.Errorf("无法保存配置: %w", err)
		}
		configPath = resolvedConfigPath
		if authMode == providerAuthModeAPIKey {
			if strings.TrimSpace(resolvedAPIKey) == "" {
				return nil, fmt.Errorf("api key is missing for auth store write")
			}
			if strings.TrimSpace(apiKeyRef) == "" {
				apiKeyRef = resolveLoginAPIKeyRef(existing, exists, providerName)
			}
			record := config.ProviderAuthRecord{
				KeyType:  config.AuthKeyTypeAPIKey,
				APIKey:   resolvedAPIKey,
				AuthMode: providerAuthModeAPIKey,
			}
			authStorePath := authStorePathForResult(req, authMode)
			if err := config.SaveProviderAuthToPath(authStorePath, apiKeyRef, record); err != nil {
				return nil, err
			}
			candidate.APIKey = ""
			if strings.TrimSpace(candidate.APIKeyRef) == "" {
				candidate.APIKeyRef = apiKeyRef
			}
			for i := range additionalProviders {
				additionalProviders[i].Provider.APIKey = ""
				additionalProviders[i].Provider.APIKeyRef = candidate.APIKeyRef
			}
		}
		if authMode == providerAuthModeOAuth {
			if oauthRecord == nil {
				return nil, fmt.Errorf("oauth auth record is missing")
			}
			authStorePath := authStorePathForResult(req, authMode)
			if err := config.SaveProviderAuthToPath(authStorePath, candidate.AuthRef, *oauthRecord); err != nil {
				return nil, err
			}
		}
		if siteAccount.AccountAuthRecord != nil {
			accountAuthRef := strings.TrimSpace(siteAccount.AccountAuthRef)
			if accountAuthRef == "" {
				accountAuthRef = strings.TrimSpace(candidate.AccountAuthRef)
			}
			if accountAuthRef == "" {
				return nil, fmt.Errorf("account auth ref is missing for new-api account token write")
			}
			authStorePath := authStorePathForResult(req, authMode)
			if strings.TrimSpace(authStorePath) == "" {
				authStorePath = config.DefaultAuthStorePath()
			}
			if err := config.SaveProviderAuthToPath(authStorePath, accountAuthRef, *siteAccount.AccountAuthRecord); err != nil {
				return nil, err
			}
			candidate.AccountAuthRef = accountAuthRef
		}
		update := buildProviderPersistenceUpdate(providerName, candidate, loginProtocol, authMode, supportedModels, req.SetDefault, modelsResult.VerifiedAt)
		persisted, err := config.UpdateProviderConfig(configPath, update)
		if err != nil {
			return nil, err
		}
		if persisted != nil {
			candidate = *persisted
		}
		applyProviderLoginConfigUpdate(cfg, providerName, candidate, req.SetDefault)
		for i := range additionalProviders {
			grouped := additionalProviders[i]
			update := buildProviderPersistenceUpdate(grouped.Name, grouped.Provider, grouped.LoginProtocol, grouped.Provider.AuthMode, grouped.SupportedModels, false, modelsResult.VerifiedAt)
			persisted, err := config.UpdateProviderConfig(configPath, update)
			if err != nil {
				return nil, err
			}
			if persisted != nil {
				grouped.Provider = *persisted
			}
			additionalProviders[i] = grouped
			applyProviderLoginConfigUpdate(cfg, grouped.Name, grouped.Provider, false)
		}
		providerConfigs = providerLoginGeneratedProviderInfos(providerName, candidate, primaryGroup, exists, additionalProviders)
	}

	return &providerLoginResult{
		ProviderName:            providerName,
		Protocol:                runtimeProtocol,
		LoginProtocol:           loginProtocol,
		AuthMode:                authMode,
		AuthRef:                 candidate.AuthRef,
		APIKeyRef:               candidate.APIKeyRef,
		BaseURL:                 candidate.BaseURL,
		ModelsPath:              modelsPath,
		ModelsEndpoint:          modelsResult.Endpoint,
		ModelsVerifiedAt:        modelsResult.VerifiedAt,
		SupportedModels:         supportedModels,
		DefaultModel:            defaultModel,
		Models:                  modelsForLogin,
		ProviderConfigs:         providerConfigs,
		ModelsSkippedByProtocol: nil,
		ModelCardsApplied:       modelCardsApplied,
		ModelCardsSkipped:       modelCardsSkipped,
		ModelCardWarnings:       modelCardWarnings,
		ModelProbes:             modelProbes,
		ModelProbeWarnings:      modelProbeWarnings,
		Created:                 !exists,
		Updated:                 exists,
		DryRun:                  req.DryRun,
		ConfigPath:              configPath,
		AuthStorePath:           authStorePathForResult(req, authMode),
		APIKeyMasked:            maskAPIKeyForDisplay(resolvedAPIKey),
		SetDefault:              req.SetDefault,
		SiteType:                firstNonEmptyText(candidate.SiteType, siteAccount.SiteType),
		SiteTypeConfidence:      firstNonEmptyText(candidate.SiteTypeConfidence, siteAccount.SiteTypeConfidence),
		SiteTypeDetectedAt:      firstNonEmptyText(candidate.SiteTypeDetectedAt, siteAccount.SiteTypeDetectedAt),
		SiteTypeScores:          firstNonNilStringIntMap(candidate.SiteTypeScores, siteAccount.SiteTypeScores),
		Account:                 firstNonNilProviderAccount(candidate.Account, siteAccount.Account),
		AccountView:             siteAccount.AccountView,
		AccountAuthRef:          firstNonEmptyText(candidate.AccountAuthRef, siteAccount.AccountAuthRef),
		BalanceLine:             siteAccount.BalanceLine,
		SiteAccountWarnings:     append([]string(nil), siteAccount.Warnings...),
	}, nil
}

func firstNonNilStringIntMap(values ...map[string]int) map[string]int {
	for _, value := range values {
		if len(value) > 0 {
			return value
		}
	}
	return nil
}

func firstNonNilProviderAccount(values ...*config.ProviderAccountSnapshot) *config.ProviderAccountSnapshot {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// resolveLoginProviderNameWithTemplates wraps resolveLoginProviderName with
// the preset-template choice: when the login is interactive, targets a NEW
// provider, and no explicit template was requested, the user first picks
// between "start from a preset template" (protocol/base URL prefilled) and
// "fully custom" (plain flow). Explicit --provider requests skip the choice.
func resolveLoginProviderNameWithTemplates(req *providerLoginRequest, cfg *config.Config) (string, error) {
	if strings.TrimSpace(req.ProviderName) != "" || !req.Interactive || req.Prompter == nil || req.ProviderTemplate != nil {
		return resolveLoginProviderName(*req, cfg)
	}
	name, template, err := chooseProviderLoginTemplate(req, cfg)
	if err != nil {
		return "", err
	}
	if template != nil {
		req.ProviderTemplate = template
	}
	if strings.TrimSpace(name) != "" {
		return name, nil
	}
	return resolveLoginProviderName(*req, cfg)
}

// chooseProviderLoginTemplate presents the template/custom choice for a
// brand-new interactive login. It returns the provider name (the template
// name when a template is chosen, empty when the generic name picker should
// run for the fully-custom path), the chosen template (nil for the
// fully-custom path), or an error. Cancellation maps to the neutral login
// cancel error.
func chooseProviderLoginTemplate(req *providerLoginRequest, cfg *config.Config) (string, *config.ProviderLoginTemplate, error) {
	templates := config.LoadPresetProviderTemplates(hostForLoginTemplates())
	if len(templates) == 0 {
		return "", nil, nil
	}

	items := make([]ui.FullScreenListItem, 0, len(templates)+1)
	for _, template := range templates {
		detail := fmt.Sprintf("template | protocol=%s | host=%s", template.Protocol, loginTemplateHost(template.BaseURL))
		if template.PresetName != "" {
			detail += " | preset=" + template.PresetName
		}
		items = append(items, ui.FullScreenListItem{
			Title:      template.Name,
			Detail:     detail,
			SearchText: template.Name + " template 模板 " + template.Protocol + " " + template.BaseURL + " " + template.PresetName,
		})
	}
	customRow := ui.FullScreenListItem{
		Title:      chatLoginTemplateCustomRowTitle,
		Detail:     "custom | 完全自定义 protocol / base URL",
		SearchText: "custom 完全自定义 新建 create manual",
	}
	items = append(items, customRow)

	if rawPrompter, ok := req.Prompter.(providerLoginSelectRawPrompter); ok {
		index, cancelled, err := rawPrompter.PromptSelectRaw("新建方式", "template", items)
		switch {
		case err == nil && cancelled:
			return "", nil, errChatLoginPickerCancelled
		case err == nil:
			return templateChoiceFromIndex(items, templates, index)
		case !errors.Is(err, ui.ErrFullScreenUnavailable):
			return "", nil, err
		}
		// ErrFullScreenUnavailable → numbered text fallback below.
	}

	req.Prompter.PrintLine("选择新建方式：")
	for i, item := range items {
		req.Prompter.PrintLine(fmt.Sprintf("  [%d] %s  %s", i+1, item.Title, item.Detail))
	}
	// Bounded retry: this is a required prompt, so an empty answer means "no
	// picker input" (EOF, a non-interactive stream, or a scripted prompter
	// without an answer for this label) and cancels instead of spinning. An
	// earlier revision retried here forever, so a prompter that kept answering
	// "" drove the process heap to multiple GB: every round appended another
	// "无效的选择" line to an unbounded transcript. Non-empty but invalid
	// answers still retry — a few times, with a single hint line.
	invalidNoticeShown := false
	for attempts := 0; attempts < loginTemplateChoiceMaxAttempts; attempts++ {
		value, err := req.Prompter.PromptText("请输入选项", "", true)
		if err != nil {
			return "", nil, err
		}
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return "", nil, errChatLoginPickerCancelled
		}
		num, convErr := strconv.Atoi(trimmed)
		if convErr != nil || num < 1 || num > len(items) {
			if !invalidNoticeShown {
				req.Prompter.PrintLine("无效的选择，请重新输入")
				invalidNoticeShown = true
			}
			continue
		}
		return templateChoiceFromIndex(items, templates, num-1)
	}
	return "", nil, errChatLoginPickerCancelled
}

// loginTemplateChoiceMaxAttempts bounds the numbered fallback for the
// template/custom choice (see chooseProviderLoginTemplate).
const loginTemplateChoiceMaxAttempts = 5

// templateChoiceFromIndex maps a confirmed row back to the template choice.
// A template row returns the template's own provider name so the user goes
// straight to credential entry; the custom row defers to the generic name
// picker.
func templateChoiceFromIndex(items []ui.FullScreenListItem, templates []config.ProviderLoginTemplate, index int) (string, *config.ProviderLoginTemplate, error) {
	if index < 0 || index >= len(items) {
		return "", nil, fmt.Errorf("invalid template selection %d", index)
	}
	selected := items[index]
	if selected.Title == chatLoginTemplateCustomRowTitle {
		return "", nil, nil
	}
	for i := range templates {
		if templates[i].Name == selected.Title {
			return templates[i].Name, &templates[i], nil
		}
	}
	return "", nil, fmt.Errorf("invalid template selection %q", selected.Title)
}

func hostForLoginTemplates() string {
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	return host
}

func loginTemplateHost(baseURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return baseURL
	}
	if host := strings.TrimSpace(parsed.Host); host != "" {
		return host
	}
	return baseURL
}

const chatLoginTemplateCustomRowTitle = "＋ 完全自定义（手动输入 protocol / base URL）"

func resolveLoginProviderName(req providerLoginRequest, cfg *config.Config) (string, error) {
	name := strings.TrimSpace(req.ProviderName)
	if name != "" {
		return name, nil
	}
	if !req.Interactive || req.Prompter == nil {
		return "", fmt.Errorf("provider is required")
	}
	configuredDefault := ""
	if cfg != nil {
		configuredDefault = strings.TrimSpace(cfg.Providers.DefaultProvider)
	}
	options := loginProviderSelectionOptions(cfg)
	current := resolveLoginProviderDefault(cfg, options)

	// Full-screen searchable picker (instant search + up/down navigation,
	// shared with /model) when the prompter supports it and there is at least
	// one existing provider to browse. With zero providers the picker would
	// only offer the "create new" row, so keep the direct text prompt instead.
	if len(options) > 0 {
		if selectPrompter, ok := req.Prompter.(providerLoginSelectPrompter); ok {
			selected, cancelled, selectErr := selectPrompter.PromptSelect("Provider", "provider", options, current, true)
			switch {
			case selectErr == nil && cancelled:
				return "", errChatLoginPickerCancelled
			case selectErr == nil:
				return selected, nil
			case !errors.Is(selectErr, ui.ErrFullScreenUnavailable):
				return "", selectErr
			}
			// ErrFullScreenUnavailable → fall back to the numbered text picker.
		}
	}

	state := loginProviderPickerState{
		Options:  options,
		Current:  current,
		PageSize: loginProviderPageSize,
	}
	printLoginProviderPicker(req.Prompter, state, configuredDefault, true)
	promptLabel := "Provider 名称/编号/搜索（/关键词, n下一页, p上一页）"
	for {
		value, err := req.Prompter.PromptText(promptLabel, state.Current, true)
		if err != nil {
			return "", err
		}
		next, result := applyLoginProviderPickerInput(state, value)
		state = next
		if result.Message != "" {
			req.Prompter.PrintLine(result.Message)
		}
		if result.Done {
			return result.Selected, nil
		}
		if result.Redraw {
			printLoginProviderPicker(req.Prompter, state, configuredDefault, false)
		}
	}
}

func printLoginProviderPicker(prompter providerLoginPrompter, state loginProviderPickerState, configuredDefault string, first bool) {
	if prompter == nil {
		return
	}
	if len(state.Options) == 0 {
		if configuredDefault != "" {
			prompter.PrintLine(fmt.Sprintf("提示: 配置的 default_provider=%s 不在 providers.items 中；请输入要新建或登录的 provider 名称", configuredDefault))
		} else if first {
			prompter.PrintLine("当前没有已配置的 provider，请输入要新建的 provider 名称")
		}
		return
	}
	pageItems, page, pageCount, filteredTotal := state.pageWindow()
	// Build the whole picker block and submit it as a single PrintLine. In the
	// unified chat surface every PrintLine becomes one independent transcript
	// cell separated by a gap row (boundary.ResolveGap), so per-line calls
	// would render a blank line between every provider row. A single
	// multi-line cell stays dense while the block itself keeps one gap before
	// and after it.
	var block strings.Builder
	header := fmt.Sprintf("现有 providers（共 %d", len(state.Options))
	if strings.TrimSpace(state.Filter) != "" {
		header += fmt.Sprintf("，过滤 %q 匹配 %d", state.Filter, filteredTotal)
	}
	if pageCount > 1 {
		header += fmt.Sprintf("，第 %d/%d 页", page+1, pageCount)
	}
	header += "）:"
	block.WriteString(header)
	if filteredTotal == 0 {
		block.WriteString("\n  （无匹配项，输入 / 清除过滤，或直接输入新 provider 名称）")
	} else {
		for i, option := range pageItems {
			marker := ""
			if state.Current != "" && strings.EqualFold(option, state.Current) {
				marker = " (默认)"
			}
			block.WriteString("\n")
			block.WriteString(fmt.Sprintf("  [%d] %s%s", i+1, option, marker))
		}
	}
	if first {
		block.WriteString("\n提示: 输入编号选择当前页；输入名称精确选择/新建；/关键词 模糊搜索；n/p 翻页；c 清除过滤；+名称 强制新建；回车使用默认")
		if configuredDefault != "" && state.Current == "" {
			block.WriteString(fmt.Sprintf("\n提示: 配置的 default_provider=%s 不在 providers.items 中，回车不会自动使用它", configuredDefault))
		}
	}
	prompter.PrintLine(block.String())
}

func loginProviderSelectionOptions(cfg *config.Config) []string {
	seen := make(map[string]struct{})
	options := make([]string, 0)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		options = append(options, value)
	}
	if cfg != nil {
		for name := range cfg.Providers.Items {
			add(name)
		}
	}
	sort.Strings(options)
	return options
}

func resolveLoginProviderDefault(cfg *config.Config, options []string) string {
	if cfg == nil {
		return ""
	}
	current := strings.TrimSpace(cfg.Providers.DefaultProvider)
	if current == "" {
		return ""
	}
	for _, option := range options {
		if strings.EqualFold(option, current) {
			return option
		}
	}
	// Prefer an exact items lookup so case matches the configured key.
	if _, ok := cfg.Providers.Items[current]; ok {
		return current
	}
	return ""
}

func resolveLoginProviderSelection(input, current string, options []string) (string, bool, string) {
	input = strings.TrimSpace(input)
	if input == "" {
		if strings.TrimSpace(current) != "" {
			return strings.TrimSpace(current), true, ""
		}
		return "", false, "请输入 provider 编号或名称"
	}
	state := loginProviderPickerState{
		Options:  options,
		Current:  current,
		PageSize: loginProviderPageSize,
	}
	_, result := applyLoginProviderPickerInput(state, input)
	if result.Done {
		return result.Selected, true, ""
	}
	if result.Message != "" {
		return "", false, result.Message
	}
	return "", false, "请输入 provider 编号或名称"
}

type loginProviderPickerState struct {
	Options  []string
	Current  string
	Filter   string
	Page     int
	PageSize int
}

type loginProviderPickerResult struct {
	Selected string
	Done     bool
	Message  string
	Redraw   bool
}

func (s loginProviderPickerState) normalizedPageSize() int {
	if s.PageSize <= 0 {
		return loginProviderPageSize
	}
	return s.PageSize
}

func (s loginProviderPickerState) filteredOptions() []string {
	return filterLoginProviders(s.Options, s.Filter)
}

func (s loginProviderPickerState) pageWindow() (items []string, page, pageCount, total int) {
	filtered := s.filteredOptions()
	total = len(filtered)
	pageSize := s.normalizedPageSize()
	if total == 0 {
		return nil, 0, 1, 0
	}
	pageCount = (total + pageSize - 1) / pageSize
	page = s.Page
	if page < 0 {
		page = 0
	}
	if page >= pageCount {
		page = pageCount - 1
	}
	start := page * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	return filtered[start:end], page, pageCount, total
}

func applyLoginProviderPickerInput(state loginProviderPickerState, input string) (loginProviderPickerState, loginProviderPickerResult) {
	input = strings.TrimSpace(input)
	if input == "" {
		if strings.TrimSpace(state.Current) != "" {
			return state, loginProviderPickerResult{Selected: strings.TrimSpace(state.Current), Done: true}
		}
		return state, loginProviderPickerResult{Message: "请输入 provider 编号、名称，或 /关键词 搜索"}
	}

	// Exact match always wins, including reserved command names that happen to
	// be real provider ids.
	for _, option := range state.Options {
		if strings.EqualFold(input, option) {
			return state, loginProviderPickerResult{Selected: option, Done: true}
		}
	}

	// "+name" forces create/select by literal name, bypassing reserved commands
	// and fuzzy filtering (useful for names like "next" / "help").
	// A bare "+" remains a next-page command below.
	if strings.HasPrefix(input, "+") && strings.TrimSpace(input) != "+" {
		name := strings.TrimSpace(strings.TrimPrefix(input, "+"))
		if name == "" {
			return state, loginProviderPickerResult{Message: "请在 + 后输入 provider 名称"}
		}
		for _, option := range state.Options {
			if strings.EqualFold(name, option) {
				return state, loginProviderPickerResult{Selected: option, Done: true}
			}
		}
		return state, loginProviderPickerResult{Selected: name, Done: true}
	}

	lower := strings.ToLower(input)
	switch lower {
	case "n", "next", ">", "+":
		return moveLoginProviderPickerPage(state, 1)
	case "p", "prev", "previous", "<", "-":
		return moveLoginProviderPickerPage(state, -1)
	case "c", "clear":
		if state.Filter == "" && state.Page == 0 {
			return state, loginProviderPickerResult{Message: "当前没有过滤条件"}
		}
		state.Filter = ""
		state.Page = 0
		return state, loginProviderPickerResult{Message: "已清除过滤", Redraw: true}
	case "h", "help", "?":
		return state, loginProviderPickerResult{
			Message: "用法: 编号=当前页选择; 名称=精确选择/新建; /关键词=模糊搜索; n/p=翻页; c=清除过滤; +名称=强制新建; 回车=默认",
		}
	}

	if strings.HasPrefix(input, "/") {
		query := strings.TrimSpace(strings.TrimPrefix(input, "/"))
		state.Filter = query
		state.Page = 0
		if query == "" {
			return state, loginProviderPickerResult{Message: "已清除过滤", Redraw: true}
		}
		matched := filterLoginProviders(state.Options, query)
		if len(matched) == 0 {
			return state, loginProviderPickerResult{
				Message: fmt.Sprintf("没有匹配 %q 的 provider，可继续输入新名称创建", query),
				Redraw:  true,
			}
		}
		return state, loginProviderPickerResult{
			Message: fmt.Sprintf("已按 %q 过滤，匹配 %d 项", query, len(matched)),
			Redraw:  true,
		}
	}

	if num, err := strconv.Atoi(input); err == nil {
		pageItems, _, _, total := state.pageWindow()
		if total == 0 {
			return state, loginProviderPickerResult{Message: "当前没有可选 provider 编号，请直接输入 provider 名称或 /关键词"}
		}
		if num >= 1 && num <= len(pageItems) {
			return state, loginProviderPickerResult{Selected: pageItems[num-1], Done: true}
		}
		return state, loginProviderPickerResult{
			Message: fmt.Sprintf("无效编号 %d，请输入当前页 1-%d，或使用 /关键词 搜索", num, len(pageItems)),
		}
	}

	// Bare query acts as fuzzy search when it matches existing providers.
	matched := filterLoginProviders(state.Options, input)
	switch len(matched) {
	case 0:
		// Allow creating a brand-new provider by typing a non-numeric name.
		return state, loginProviderPickerResult{Selected: input, Done: true}
	case 1:
		return state, loginProviderPickerResult{Selected: matched[0], Done: true}
	default:
		state.Filter = input
		state.Page = 0
		return state, loginProviderPickerResult{
			Message: fmt.Sprintf("匹配到 %d 个 provider，已过滤；请输入编号选择，或继续缩小关键词", len(matched)),
			Redraw:  true,
		}
	}
}

func moveLoginProviderPickerPage(state loginProviderPickerState, delta int) (loginProviderPickerState, loginProviderPickerResult) {
	_, page, pageCount, total := state.pageWindow()
	if total == 0 || pageCount <= 1 {
		return state, loginProviderPickerResult{Message: "当前只有一页，无需翻页"}
	}
	next := page + delta
	if next < 0 {
		return state, loginProviderPickerResult{Message: "已经是第一页"}
	}
	if next >= pageCount {
		return state, loginProviderPickerResult{Message: "已经是最后一页"}
	}
	state.Page = next
	return state, loginProviderPickerResult{
		Message: fmt.Sprintf("第 %d/%d 页", state.Page+1, pageCount),
		Redraw:  true,
	}
}

func filterLoginProviders(options []string, query string) []string {
	query = strings.TrimSpace(query)
	if query == "" {
		out := append([]string(nil), options...)
		return out
	}
	type scored struct {
		name  string
		score int
	}
	tokens := strings.Fields(strings.ToLower(query))
	ranked := make([]scored, 0, len(options))
	for _, option := range options {
		score, ok := loginProviderMatchScore(option, tokens)
		if !ok {
			continue
		}
		ranked = append(ranked, scored{name: option, score: score})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return strings.ToLower(ranked[i].name) < strings.ToLower(ranked[j].name)
	})
	out := make([]string, 0, len(ranked))
	for _, item := range ranked {
		out = append(out, item.name)
	}
	return out
}

func loginProviderMatchScore(name string, tokens []string) (int, bool) {
	if len(tokens) == 0 {
		return 0, true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return 0, false
	}
	total := 0
	for _, token := range tokens {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		switch {
		case lower == token:
			total += 1000
		case strings.HasPrefix(lower, token):
			// Prefer shorter provider names on prefix matches.
			total += 800 - minInt(len([]rune(lower)), 100)
		case strings.Contains(lower, token):
			idx := strings.Index(lower, token)
			total += 600 - minInt(idx, 100) - minInt(len([]rune(lower))/4, 50)
		case strings.Contains(token, "*"):
			// Explicit wildcard: '*' matches any run of characters.
			score, ok := loginProviderWildcardScore(lower, token)
			if !ok {
				return 0, false
			}
			total += score
		default:
			// Without an explicit wildcard a token must appear as a
			// contiguous substring; split/order-preserving character
			// matching is not performed.
			return 0, false
		}
	}
	return total, true
}

// loginProviderWildcardScore matches name against token as a glob pattern
// where '*' matches any run of characters. Matching is containment-style:
// the pattern may match any substring of name. Contiguous matches
// (contains) still rank above wildcard hits.
func loginProviderWildcardScore(name, pattern string) (int, bool) {
	if !strings.Contains(pattern, "*") || !loginProviderGlobMatch(name, "*"+pattern+"*") {
		return 0, false
	}
	score := 400 - minInt(len([]rune(name))/4, 50)
	literalPrefix := pattern[:strings.Index(pattern, "*")]
	score += minInt(len([]rune(literalPrefix))*10, 100)
	if score > 599 {
		score = 599
	}
	return score, true
}

// loginProviderGlobMatch reports whether s matches pattern, where '*'
// matches any run of characters (including the empty run).
func loginProviderGlobMatch(s, pattern string) bool {
	sRunes := []rune(s)
	pRunes := []rune(pattern)
	if len(pRunes) == 0 {
		return len(sRunes) == 0
	}
	dp := make([][]bool, len(pRunes)+1)
	for i := range dp {
		dp[i] = make([]bool, len(sRunes)+1)
	}
	dp[0][0] = true
	for i := 1; i <= len(pRunes); i++ {
		if pRunes[i-1] == '*' {
			dp[i][0] = dp[i-1][0]
		}
	}
	for i := 1; i <= len(pRunes); i++ {
		for j := 1; j <= len(sRunes); j++ {
			if pRunes[i-1] == '*' {
				dp[i][j] = dp[i-1][j] || dp[i][j-1]
			} else {
				dp[i][j] = dp[i-1][j-1] && pRunes[i-1] == sRunes[j-1]
			}
		}
	}
	return dp[len(pRunes)][len(sRunes)]
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func resolveLoginProtocolAndMode(req providerLoginRequest, existing config.Provider, exists bool) (string, string, error) {
	mode := strings.TrimSpace(req.AuthMode)
	protocol := strings.TrimSpace(req.LoginProtocol)
	if protocol == "" && exists {
		protocol = loginProtocolFromProvider(existing, mode)
	}
	if protocol == "" {
		if !req.Interactive || req.Prompter == nil {
			return "", "", fmt.Errorf("protocol is required for a new provider")
		}
		selected, err := promptLoginProtocol(req.Prompter)
		if err != nil {
			return "", "", err
		}
		protocol = selected
	}
	protocol = normalizeLoginProtocol(protocol, mode)
	if !isSupportedLoginProtocol(protocol) {
		return "", "", fmt.Errorf("unsupported login protocol %q", protocol)
	}
	if mode == "" {
		if protocol == "codex-oauth" {
			mode = providerAuthModeOAuth
		} else {
			mode = providerAuthModeAPIKey
		}
	}
	mode = normalizeProviderAuthMode(mode)
	if mode == providerAuthModeOAuth && protocol != "codex-oauth" {
		return "", "", fmt.Errorf("oauth mode is currently supported only by codex-oauth")
	}
	return protocol, mode, nil
}

func resolveLoginBaseURL(req providerLoginRequest, existing config.Provider, exists bool) (string, error) {
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" && exists {
		baseURL = strings.TrimSpace(existing.BaseURL)
	}
	if strings.TrimSpace(req.BaseURL) == "" && req.Interactive && req.Prompter != nil {
		value, err := req.Prompter.PromptText("Base URL", baseURL, true)
		if err != nil {
			return "", err
		}
		baseURL = value
	}
	if baseURL == "" {
		return "", fmt.Errorf("base-url is required")
	}
	return baseURL, nil
}

func resolveLoginAPIKey(req providerLoginRequest, existing config.Provider, exists bool) (string, error) {
	if strings.TrimSpace(req.APIKey) != "" {
		return strings.TrimSpace(req.APIKey), nil
	}
	current := ""
	if exists {
		current = strings.TrimSpace(existing.APIKey)
		if current == "" && strings.TrimSpace(existing.APIKeyRef) != "" {
			if secret, err := config.LoadProviderAuthSecret(strings.TrimSpace(existing.APIKeyRef), config.AuthKeyTypeAPIKey); err == nil && strings.TrimSpace(secret) != "" {
				current = strings.TrimSpace(secret)
			}
		}
	}
	if req.Interactive && req.Prompter != nil {
		required := current == ""
		value, err := req.Prompter.PromptSecret("API key", maskAPIKeyForDisplay(current), required)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value), nil
		}
	}
	if current == "" {
		return "", fmt.Errorf("api-key is required")
	}
	return current, nil
}

func resolveLoginDefaultModel(req providerLoginRequest, provider config.Provider, supported []string) (string, error) {
	requested := strings.TrimSpace(req.DefaultModel)
	if requested != "" {
		if !stringInListFold(requested, supported) {
			return "", fmt.Errorf("default model %q is not in returned models", requested)
		}
		return canonicalStringFromList(requested, supported), nil
	}
	if strings.TrimSpace(provider.DefaultModel) != "" && stringInListFold(provider.DefaultModel, supported) {
		return canonicalStringFromList(provider.DefaultModel, supported), nil
	}
	if len(supported) == 0 {
		return "", fmt.Errorf("models endpoint returned no supported models")
	}
	return supported[0], nil
}

func loadProviderLoginModelCardCatalog(req providerLoginRequest, cfg *config.Config) (*modelcard.Catalog, []providerLoginModelCardWarning, error) {
	// 与 runtime server / refresh-model-cards 共用同一分层加载实现（内置 →
	// builtin_path → 用户目录 → 工作区目录 → 请求级目录）。
	catalog, warnings, err := providerops.LoadModelCardCatalogRaw(cfg, providerops.CatalogOptions{
		Disable:     req.DisableModelCards,
		CatalogPath: req.ModelCardCatalogPath,
		Strict:      req.ModelCardsStrict,
	})
	if err != nil {
		return nil, providerLoginModelCardWarnings(warnings), err
	}
	return catalog, providerLoginModelCardWarnings(warnings), nil
}

func providerLoginModelCardWarnings(input []modelcard.Warning) []providerLoginModelCardWarning {
	if len(input) == 0 {
		return nil
	}
	output := make([]providerLoginModelCardWarning, 0, len(input))
	for _, warning := range input {
		output = append(output, providerLoginModelCardWarning{
			Source:  warning.Source,
			Code:    warning.Code,
			Message: warning.Message,
		})
	}
	return output
}

func validateProviderLoginModels(
	ctx context.Context,
	cfg *config.Config,
	providerName string,
	provider config.Provider,
	loginProtocol string,
	modelsPath string,
	timeout time.Duration,
) (*providerModelsValidationResult, string, string, error) {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	// A provider may have a rotating key pool. Keep all protocol fallback
	// attempts in this validation run on one credential; otherwise an auth
	// failure on one randomly selected key can be mistaken for protocol failure.
	provider.APIKey = providerops.APIKey(provider)
	if !isAutoLoginProtocol(loginProtocol) {
		resolvedPath := resolveProviderModelsPath(loginProtocol, provider, modelsPath)
		result, err := providerops.FetchModels(ctx, providerModelsValidationRequest{
			Config:        cfg,
			ProviderName:  providerName,
			Provider:      provider,
			LoginProtocol: loginProtocol,
			ModelsPath:    resolvedPath,
			Timeout:       timeout,
		})
		return result, resolvedPath, loginProtocol, err
	}

	attempts := providerLoginAutoValidationProtocols(provider)
	errors := make([]string, 0, len(attempts))
	validationCtx := ctx
	var cancel context.CancelFunc
	validationCtx, cancel = context.WithTimeout(ctx, timeout)
	defer cancel()
	for _, attempt := range attempts {
		if err := validationCtx.Err(); err != nil {
			return nil, "", "", err
		}
		attemptTimeout := timeout
		if deadline, ok := validationCtx.Deadline(); ok {
			attemptTimeout = time.Until(deadline)
			if attemptTimeout <= 0 {
				return nil, "", "", context.DeadlineExceeded
			}
		}
		candidate := provider
		candidate.Protocol = runtimeProtocolForLoginProtocol(attempt)
		resolvedPath := resolveProviderModelsPath(attempt, candidate, modelsPath)
		result, err := providerops.FetchModels(validationCtx, providerModelsValidationRequest{
			Config:        cfg,
			ProviderName:  providerName,
			Provider:      candidate,
			LoginProtocol: attempt,
			ModelsPath:    resolvedPath,
			Timeout:       attemptTimeout,
		})
		if err == nil {
			return result, resolvedPath, attempt, nil
		}
		errors = append(errors, fmt.Sprintf("%s: %v", attempt, err))
		if validationCtx.Err() != nil {
			return nil, "", "", validationCtx.Err()
		}
	}
	return nil, "", "", fmt.Errorf("auto protocol models validation failed; attempts: %s", strings.Join(errors, " | "))
}

func resolveProviderLoginModelsManually(
	req providerLoginRequest,
	provider config.Provider,
	loginProtocol string,
	validationErr error,
) (*providerModelsValidationResult, string, string, error) {
	if !req.Interactive || req.Prompter == nil {
		if isAutoLoginProtocol(loginProtocol) {
			return nil, "", "", fmt.Errorf("auto protocol is not supported when the models endpoint does not return a valid model list; specify --protocol and --default-model manually, or provide a working --models-path: %w", validationErr)
		}
		return nil, "", "", validationErr
	}

	req.Prompter.PrintLine(fmt.Sprintf("模型列表自动校验失败: %v", validationErr))
	if isAutoLoginProtocol(loginProtocol) {
		req.Prompter.PrintLine("auto 协议依赖可解析的 models endpoint；当前服务无法自动识别协议，请改用显式协议并手动填写模型。")
		selected, err := promptExplicitLoginProtocol(req.Prompter)
		if err != nil {
			return nil, "", "", err
		}
		loginProtocol = selected
	}

	models, err := promptProviderLoginManualModels(req.Prompter, req.DefaultModel, provider.DefaultModel)
	if err != nil {
		return nil, "", "", err
	}
	resolvedPath := resolveProviderModelsPath(loginProtocol, provider, req.ModelsPath)
	endpoint, _ := buildProviderModelsURL(provider, resolvedPath)
	return &providerModelsValidationResult{
		Endpoint: endpoint,
		Models:   models,
	}, resolvedPath, loginProtocol, nil
}

func promptExplicitLoginProtocol(prompter providerLoginPrompter) (string, error) {
	options := make([]string, 0, len(loginProtocolOptions()))
	for _, option := range loginProtocolOptions() {
		if !isAutoLoginProtocol(option) {
			options = append(options, option)
		}
	}
	if selectPrompter, ok := prompter.(providerLoginSelectPrompter); ok {
		selected, cancelled, selectErr := selectPrompter.PromptSelect("显式登录协议", "protocol", options, "openai", false)
		switch {
		case selectErr == nil && cancelled:
			return "", errChatLoginPickerCancelled
		case selectErr == nil:
			return selected, nil
		case !errors.Is(selectErr, ui.ErrFullScreenUnavailable):
			return "", selectErr
		}
		// ErrFullScreenUnavailable → fall back to the numbered text picker.
	}
	printLoginProtocolOptions(prompter, "请选择显式登录协议:", options)
	for {
		value, err := prompter.PromptText("协议编号或名称", "openai", true)
		if err != nil {
			return "", err
		}
		value = strings.TrimSpace(value)
		for i, option := range options {
			if value == fmt.Sprintf("%d", i+1) || strings.EqualFold(value, option) {
				return option, nil
			}
		}
		if value == "" {
			return "openai", nil
		}
		prompter.PrintLine("无效协议，请重新输入")
	}
}

func promptProviderLoginManualModels(prompter providerLoginPrompter, requestedDefault, existingDefault string) ([]providerModelInfo, error) {
	current := strings.TrimSpace(requestedDefault)
	if current == "" {
		current = strings.TrimSpace(existingDefault)
	}
	value, err := prompter.PromptText("模型列表（逗号分隔）", current, true)
	if err != nil {
		return nil, err
	}
	ids := splitProviderLoginManualModelIDs(value)
	if len(ids) == 0 {
		return nil, fmt.Errorf("manual model list is empty")
	}
	models := make([]providerModelInfo, 0, len(ids))
	for _, id := range ids {
		models = append(models, providerModelInfo{ID: id, DisplayName: id})
	}
	return models, nil
}

func splitProviderLoginManualModelIDs(value string) []string {
	fields := strings.FieldsFunc(value, func(r rune) bool {
		switch r {
		case ',', '\n', '\r', '\t', ' ':
			return true
		default:
			return false
		}
	})
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		id := strings.TrimSpace(field)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, id)
	}
	return out
}

func providerLoginAutoValidationProtocols(provider config.Provider) []string {
	if strings.EqualFold(provider.AuthMode, providerAuthModeOAuth) {
		return []string{"codex-oauth"}
	}
	if strings.Contains(strings.ToLower(strings.TrimSpace(provider.BaseURL)), "chatgpt.com") {
		return []string{"codex-apikey", "openai", "anthropic", "gemini"}
	}
	return []string{"openai", "anthropic", "gemini", "codex-apikey"}
}

func isAutoLoginProtocol(protocol string) bool {
	return strings.EqualFold(strings.TrimSpace(protocol), providerLoginProtocolAuto)
}

func normalizeProviderLoginModelsForProtocol(models []providerModelInfo, loginProtocol string) []providerModelInfo {
	if len(models) == 0 {
		return nil
	}
	out := make([]providerModelInfo, 0, len(models))
	for _, model := range models {
		model.ID = normalizeProviderModelID(model.ID, loginProtocol)
		if strings.TrimSpace(model.DisplayName) == "" {
			model.DisplayName = model.ID
		}
		if strings.TrimSpace(model.ID) != "" {
			out = append(out, model)
		}
	}
	return dedupeProviderModels(out)
}

type providerLoginModelGroup struct {
	Key              string
	LoginProtocol    string
	RuntimeProtocol  string
	ProviderTemplate modelcard.ProviderTemplate
	HasTemplate      bool
	Models           []providerModelInfo
}

type providerLoginGroupedProvider struct {
	Name             string
	LoginProtocol    string
	RuntimeProtocol  string
	ProviderTemplate string
	Provider         config.Provider
	SupportedModels  []string
	DefaultModel     string
	Created          bool
	Updated          bool
}

func groupProviderLoginModelsByProviderTemplate(
	providerName, loginProtocol, requestedLoginProtocol string,
	provider config.Provider,
	models []providerModelInfo,
	catalog *modelcard.Catalog,
	authMode string,
) []providerLoginModelGroup {
	if len(models) == 0 {
		return nil
	}
	runtimeProtocol := runtimeProtocolForLoginProtocol(loginProtocol)
	currentTemplate, hasCurrentTemplate := resolveProviderLoginProviderTemplate(catalog, runtimeProtocol, provider)
	ctx := modelcard.Context{
		ProviderName:     providerName,
		LoginProtocol:    loginProtocol,
		RuntimeProtocol:  runtimeProtocol,
		BaseURL:          provider.BaseURL,
		ProviderTemplate: strings.TrimSpace(currentTemplate.ID),
	}
	groups := make([]providerLoginModelGroup, 0)
	indexByKey := make(map[string]int)
	for _, model := range models {
		modelID := strings.TrimSpace(model.ID)
		if modelID == "" {
			continue
		}
		recommendations := catalog.RecommendedProviderTemplates(ctx, modelID)
		if imageTemplate, ok := providerLoginAutoImageModelTemplate(catalog, requestedLoginProtocol, modelID, recommendations); ok {
			recommendations = []modelcard.RecommendedProviderTemplateMatch{{
				Template: imageTemplate,
			}}
		}
		if len(recommendations) == 0 && hasCurrentTemplate {
			recommendations = []modelcard.RecommendedProviderTemplateMatch{{
				Template: currentTemplate,
			}}
		}
		if len(recommendations) == 0 {
			recommendations = []modelcard.RecommendedProviderTemplateMatch{{}}
		}
		for _, recommendation := range recommendations {
			template := recommendation.Template
			hasTemplate := strings.TrimSpace(template.ID) != "" || strings.TrimSpace(template.Protocol) != ""
			groupLoginProtocol := loginProtocolForProviderTemplate(template, hasTemplate, loginProtocol, authMode)
			groupRuntimeProtocol := runtimeProtocolForLoginProtocol(groupLoginProtocol)
			groupKey := providerLoginModelGroupKey(groupRuntimeProtocol, template, hasTemplate)
			groupModel := model
			groupModel.ID = normalizeProviderModelID(groupModel.ID, groupLoginProtocol)
			if strings.TrimSpace(groupModel.ID) == "" {
				continue
			}
			index, ok := indexByKey[groupKey]
			if !ok {
				index = len(groups)
				indexByKey[groupKey] = index
				groups = append(groups, providerLoginModelGroup{
					Key:              groupKey,
					LoginProtocol:    groupLoginProtocol,
					RuntimeProtocol:  groupRuntimeProtocol,
					ProviderTemplate: template,
					HasTemplate:      hasTemplate,
				})
			}
			groups[index].Models = append(groups[index].Models, groupModel)
		}
	}
	for i := range groups {
		groups[i].Models = dedupeProviderModels(groups[i].Models)
	}
	return groups
}

func ensureExplicitProviderLoginModelGroup(
	requestedLoginProtocol string,
	provider config.Provider,
	models []providerModelInfo,
	groups []providerLoginModelGroup,
	catalog *modelcard.Catalog,
	authMode string,
) []providerLoginModelGroup {
	if isAutoLoginProtocol(requestedLoginProtocol) || len(models) == 0 {
		return groups
	}
	runtimeProtocol := runtimeProtocolForLoginProtocol(requestedLoginProtocol)
	if strings.EqualFold(runtimeProtocol, "openai") {
		return groups
	}
	template, hasTemplate := resolveProviderLoginProviderTemplate(catalog, runtimeProtocol, provider)
	if providerLoginModelGroupsContainExplicitProtocol(groups, runtimeProtocol, template, hasTemplate) {
		return groups
	}
	loginProtocol := loginProtocolForProviderTemplate(template, hasTemplate, requestedLoginProtocol, authMode)
	groupRuntimeProtocol := runtimeProtocolForLoginProtocol(loginProtocol)
	group := providerLoginModelGroup{
		Key:              providerLoginModelGroupKey(groupRuntimeProtocol, template, hasTemplate),
		LoginProtocol:    loginProtocol,
		RuntimeProtocol:  groupRuntimeProtocol,
		ProviderTemplate: template,
		HasTemplate:      hasTemplate,
	}
	for _, model := range models {
		groupModel := model
		groupModel.ID = normalizeProviderModelID(groupModel.ID, loginProtocol)
		if strings.TrimSpace(groupModel.DisplayName) == "" {
			groupModel.DisplayName = groupModel.ID
		}
		if strings.TrimSpace(groupModel.ID) != "" {
			group.Models = append(group.Models, groupModel)
		}
	}
	group.Models = dedupeProviderModels(group.Models)
	if len(group.Models) == 0 {
		return groups
	}
	return []providerLoginModelGroup{group}
}

func providerLoginModelGroupsContainExplicitProtocol(groups []providerLoginModelGroup, runtimeProtocol string, template modelcard.ProviderTemplate, hasTemplate bool) bool {
	for _, group := range groups {
		if hasTemplate && group.HasTemplate && sameProviderLoginTemplateID(group.ProviderTemplate, template) {
			return true
		}
		if strings.EqualFold(group.RuntimeProtocol, runtimeProtocol) {
			return true
		}
	}
	return false
}

func providerLoginAutoImageModelTemplate(catalog *modelcard.Catalog, requestedLoginProtocol, modelID string, recommendations []modelcard.RecommendedProviderTemplateMatch) (modelcard.ProviderTemplate, bool) {
	if !isAutoLoginProtocol(requestedLoginProtocol) || !providerLoginModelIDContainsImageKeyword(modelID) {
		return modelcard.ProviderTemplate{}, false
	}
	if providerLoginRecommendationsHaveNonFallback(recommendations) {
		return modelcard.ProviderTemplate{}, false
	}
	return catalog.ProviderTemplateForProtocol(providerLoginProtocolOpenAIImage)
}

func providerLoginModelIDContainsImageKeyword(modelID string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(modelID)), "image")
}

func providerLoginRecommendationsHaveNonFallback(recommendations []modelcard.RecommendedProviderTemplateMatch) bool {
	for _, recommendation := range recommendations {
		if len(recommendation.Applied) == 0 {
			// Template-only recommendation without applied cards is treated as non-fallback.
			if strings.TrimSpace(recommendation.Template.ID) != "" || strings.TrimSpace(recommendation.Template.Protocol) != "" {
				return true
			}
			continue
		}
		for _, item := range recommendation.Applied {
			if !item.Fallback {
				return true
			}
		}
	}
	return false
}

func loginProtocolForProviderTemplate(template modelcard.ProviderTemplate, hasTemplate bool, fallbackLoginProtocol, authMode string) string {
	if hasTemplate {
		protocol := strings.ToLower(strings.TrimSpace(template.Protocol))
		if protocol == "codex" {
			if normalizeProviderAuthMode(authMode) == providerAuthModeOAuth && strings.EqualFold(fallbackLoginProtocol, "codex-oauth") {
				return "codex-oauth"
			}
			return "codex-apikey"
		}
		if protocol != "" {
			return protocol
		}
	}
	if isAutoLoginProtocol(fallbackLoginProtocol) {
		return "openai"
	}
	return normalizeLoginProtocol(fallbackLoginProtocol, authMode)
}

func providerLoginModelGroupKey(runtimeProtocol string, template modelcard.ProviderTemplate, hasTemplate bool) string {
	if hasTemplate && strings.TrimSpace(template.ID) != "" {
		return strings.ToLower(strings.TrimSpace(template.ID))
	}
	runtimeProtocol = strings.ToLower(strings.TrimSpace(runtimeProtocol))
	if runtimeProtocol == "" {
		return "openai"
	}
	return runtimeProtocol
}

func selectPrimaryProviderLoginModelGroup(groups []providerLoginModelGroup, requestedLoginProtocol string, provider config.Provider, catalog *modelcard.Catalog) int {
	if len(groups) == 0 {
		return -1
	}
	if !isAutoLoginProtocol(requestedLoginProtocol) {
		runtimeProtocol := runtimeProtocolForLoginProtocol(requestedLoginProtocol)
		if template, ok := resolveProviderLoginProviderTemplate(catalog, runtimeProtocol, provider); ok {
			for i, group := range groups {
				if group.HasTemplate && sameProviderLoginTemplateID(group.ProviderTemplate, template) {
					return i
				}
			}
		}
		for i, group := range groups {
			if strings.EqualFold(group.RuntimeProtocol, runtimeProtocol) {
				return i
			}
		}
	}
	best := 0
	for i := 1; i < len(groups); i++ {
		if len(groups[i].Models) > len(groups[best].Models) {
			best = i
			continue
		}
		if len(groups[i].Models) == len(groups[best].Models) && providerLoginProtocolRank(groups[i].RuntimeProtocol) < providerLoginProtocolRank(groups[best].RuntimeProtocol) {
			best = i
		}
	}
	return best
}

func providerLoginProtocolRank(protocol string) int {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "openai":
		return 0
	case providerLoginProtocolOpenAIImage:
		return 1
	case "codex":
		return 2
	case "anthropic":
		return 3
	case "gemini":
		return 4
	default:
		return 10
	}
}

func buildProviderLoginAdditionalGroupedProviders(
	req providerLoginRequest,
	cfg *config.Config,
	baseProviderName string,
	baseProvider config.Provider,
	groups []providerLoginModelGroup,
	primaryGroupIndex int,
	catalog *modelcard.Catalog,
	verifiedAt string,
	authMode string,
) ([]providerLoginGroupedProvider, []providerLoginModelCardAppliedInfo, []providerLoginModelCardSkippedInfo, error) {
	if normalizeProviderAuthMode(authMode) == providerAuthModeOAuth || len(groups) <= 1 {
		return nil, nil, nil, nil
	}
	additional := make([]providerLoginGroupedProvider, 0, len(groups)-1)
	applied := make([]providerLoginModelCardAppliedInfo, 0)
	skipped := make([]providerLoginModelCardSkippedInfo, 0)
	usedNames := map[string]struct{}{strings.ToLower(strings.TrimSpace(baseProviderName)): {}}
	for i, group := range groups {
		if i == primaryGroupIndex {
			continue
		}
		name := providerLoginGroupedProviderName(baseProviderName, group, usedNames)
		existing, exists := config.Provider{}, false
		if cfg != nil && cfg.Providers.Items != nil {
			existing, exists = cfg.Providers.Items[name]
		}
		provider := buildProviderLoginProviderForGroup(baseProvider, existing, exists, group, catalog)
		provider.ModelsVerifiedAt = verifiedAt
		supportedModels := providerModelIDs(group.Models)
		defaultModel := resolveProviderLoginGroupedDefaultModel(req.DefaultModel, provider, supportedModels)
		provider.SupportedModels = supportedModels
		provider.DefaultModel = defaultModel
		capabilities, groupApplied, groupSkipped := buildProviderLoginModelCapabilitiesForLogin(name, group.LoginProtocol, provider, group.Models, catalog)
		if len(capabilities) > 0 {
			provider.ModelCapabilities = capabilities
		}
		applied = append(applied, groupApplied...)
		skipped = append(skipped, groupSkipped...)
		additional = append(additional, providerLoginGroupedProvider{
			Name:             name,
			LoginProtocol:    group.LoginProtocol,
			RuntimeProtocol:  group.RuntimeProtocol,
			ProviderTemplate: providerLoginGroupTemplateID(group),
			Provider:         provider,
			SupportedModels:  supportedModels,
			DefaultModel:     defaultModel,
			Created:          !exists,
			Updated:          exists,
		})
	}
	return additional, applied, skipped, nil
}

func buildProviderLoginProviderForGroup(baseProvider, existing config.Provider, exists bool, group providerLoginModelGroup, catalog *modelcard.Catalog) config.Provider {
	provider := existing
	if !exists {
		provider = config.Provider{}
	}
	provider.Enabled = true
	provider.Protocol = group.RuntimeProtocol
	provider.BaseURL = baseProvider.BaseURL
	provider.APIKey = baseProvider.APIKey
	provider.APIKeyRef = baseProvider.APIKeyRef
	provider.AuthMode = providerAuthModeAPIKey
	provider.AuthRef = ""
	provider.ModelsPath = baseProvider.ModelsPath
	if group.HasTemplate {
		previousTemplate, hasPreviousTemplate := resolveProviderLoginPreviousProviderTemplate(catalog, existing, exists)
		previousDefaults := providerLoginTemplateDefaults{}
		if hasPreviousTemplate {
			previousDefaults = providerLoginProviderTemplateDefaults(existing, previousTemplate)
		}
		applyProviderLoginProviderTemplateDefaults(&provider, group.ProviderTemplate, previousDefaults, hasPreviousTemplate)
	}
	return provider
}

func resolveProviderLoginGroupedDefaultModel(requested string, provider config.Provider, supported []string) string {
	requested = strings.TrimSpace(requested)
	if requested != "" && stringInListFold(requested, supported) {
		return canonicalStringFromList(requested, supported)
	}
	if strings.TrimSpace(provider.DefaultModel) != "" && stringInListFold(provider.DefaultModel, supported) {
		return canonicalStringFromList(provider.DefaultModel, supported)
	}
	if len(supported) == 0 {
		return ""
	}
	return supported[0]
}

func providerLoginGroupedProviderName(baseProviderName string, group providerLoginModelGroup, used map[string]struct{}) string {
	baseProviderName = strings.TrimSpace(baseProviderName)
	if baseProviderName == "" {
		baseProviderName = "provider"
	}
	suffix := strings.ToLower(strings.TrimSpace(group.RuntimeProtocol))
	if suffix == "" {
		suffix = "openai"
	}
	candidate := providerLoginSanitizeProviderName(baseProviderName + "_" + suffix)
	if _, ok := used[strings.ToLower(candidate)]; !ok {
		used[strings.ToLower(candidate)] = struct{}{}
		return candidate
	}
	if group.HasTemplate {
		templateSuffix := providerLoginProviderTemplateNameSuffix(group.ProviderTemplate)
		if templateSuffix != "" && templateSuffix != suffix {
			candidate = providerLoginSanitizeProviderName(baseProviderName + "_" + templateSuffix)
			if _, ok := used[strings.ToLower(candidate)]; !ok {
				used[strings.ToLower(candidate)] = struct{}{}
				return candidate
			}
		}
	}
	for n := 2; ; n++ {
		next := fmt.Sprintf("%s_%d", candidate, n)
		if _, ok := used[strings.ToLower(next)]; !ok {
			used[strings.ToLower(next)] = struct{}{}
			return next
		}
	}
}

func providerLoginProviderTemplateNameSuffix(template modelcard.ProviderTemplate) string {
	id := strings.ToLower(strings.TrimSpace(template.ID))
	if id == "" {
		return ""
	}
	parts := strings.Split(id, ".")
	if len(parts) == 1 {
		return providerLoginSanitizeProviderName(parts[0])
	}
	if parts[0] == strings.ToLower(strings.TrimSpace(template.Protocol)) && len(parts) > 1 {
		return providerLoginSanitizeProviderName(strings.Join(parts, "_"))
	}
	return providerLoginSanitizeProviderName(strings.Join(parts, "_"))
}

func providerLoginSanitizeProviderName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	lastUnderscore := false
	for _, r := range value {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "provider"
	}
	return out
}

func providerLoginGroupTemplateID(group providerLoginModelGroup) string {
	if !group.HasTemplate {
		return ""
	}
	return strings.TrimSpace(group.ProviderTemplate.ID)
}

func providerLoginGeneratedProviderInfos(
	primaryName string,
	primaryProvider config.Provider,
	primaryGroup providerLoginModelGroup,
	primaryExists bool,
	additional []providerLoginGroupedProvider,
) []providerLoginGeneratedProviderInfo {
	if len(additional) == 0 {
		return nil
	}
	infos := make([]providerLoginGeneratedProviderInfo, 0, len(additional)+1)
	infos = append(infos, providerLoginGeneratedProviderInfo{
		ProviderName:     primaryName,
		Protocol:         primaryProvider.Protocol,
		LoginProtocol:    primaryGroup.LoginProtocol,
		ProviderTemplate: providerLoginGroupTemplateID(primaryGroup),
		DefaultModel:     primaryProvider.DefaultModel,
		SupportedModels:  append([]string(nil), primaryProvider.SupportedModels...),
		Created:          !primaryExists,
		Updated:          primaryExists,
	})
	for _, item := range additional {
		infos = append(infos, providerLoginGeneratedProviderInfo{
			ProviderName:     item.Name,
			Protocol:         item.RuntimeProtocol,
			LoginProtocol:    item.LoginProtocol,
			ProviderTemplate: item.ProviderTemplate,
			DefaultModel:     item.DefaultModel,
			SupportedModels:  append([]string(nil), item.SupportedModels...),
			Created:          item.Created,
			Updated:          item.Updated,
		})
	}
	return infos
}

func filterProviderLoginModelsByProviderTemplate(
	providerName, loginProtocol string,
	provider config.Provider,
	models []providerModelInfo,
	catalog *modelcard.Catalog,
) ([]providerModelInfo, modelcard.ProviderTemplate, bool, []providerLoginModelSkippedByProtocolInfo) {
	if catalog == nil || len(models) == 0 {
		return models, modelcard.ProviderTemplate{}, false, nil
	}
	runtimeProtocol := runtimeProtocolForLoginProtocol(loginProtocol)
	currentTemplate, ok := resolveProviderLoginProviderTemplate(catalog, runtimeProtocol, provider)
	if !ok {
		return models, modelcard.ProviderTemplate{}, false, nil
	}
	ctx := modelcard.Context{
		ProviderName:     providerName,
		LoginProtocol:    loginProtocol,
		RuntimeProtocol:  runtimeProtocol,
		ProviderTemplate: strings.TrimSpace(currentTemplate.ID),
		BaseURL:          provider.BaseURL,
	}
	filtered := make([]providerModelInfo, 0, len(models))
	skipped := make([]providerLoginModelSkippedByProtocolInfo, 0)
	for _, model := range models {
		modelID := strings.TrimSpace(model.ID)
		if modelID == "" {
			continue
		}
		recommendations := catalog.RecommendedProviderTemplates(ctx, modelID)
		if len(recommendations) == 0 {
			filtered = append(filtered, model)
			continue
		}
		keep := false
		recommended := recommendations[0].Template
		for _, recommendation := range recommendations {
			if sameProviderLoginTemplateID(currentTemplate, recommendation.Template) {
				keep = true
				break
			}
		}
		if keep {
			filtered = append(filtered, model)
			continue
		}
		skipped = append(skipped, providerLoginModelSkippedByProtocolInfo{
			Model:                       modelID,
			CurrentProtocol:             strings.TrimSpace(currentTemplate.Protocol),
			CurrentProviderTemplate:     strings.TrimSpace(currentTemplate.ID),
			RecommendedProtocol:         strings.TrimSpace(recommended.Protocol),
			RecommendedProviderTemplate: strings.TrimSpace(recommended.ID),
			Reason:                      "recommended_provider_template_mismatch",
		})
	}
	return filtered, currentTemplate, true, skipped
}

func resolveProviderLoginProviderTemplate(catalog *modelcard.Catalog, runtimeProtocol string, provider config.Provider) (modelcard.ProviderTemplate, bool) {
	if catalog == nil {
		return modelcard.ProviderTemplate{}, false
	}
	runtimeProtocol = strings.TrimSpace(runtimeProtocol)
	for _, template := range catalog.ProviderTemplateList() {
		if !strings.EqualFold(strings.TrimSpace(template.Protocol), runtimeProtocol) {
			continue
		}
		if providerLoginConfiguredProviderMatchesTemplate(provider, template) {
			return template, true
		}
	}
	return catalog.ProviderTemplateForProtocol(runtimeProtocol)
}

func resolveProviderLoginPreviousProviderTemplate(catalog *modelcard.Catalog, provider config.Provider, exists bool) (modelcard.ProviderTemplate, bool) {
	if !exists || catalog == nil {
		return modelcard.ProviderTemplate{}, false
	}
	if template, ok := resolveProviderLoginConfiguredProviderTemplate(catalog, "", provider); ok {
		return template, true
	}
	if protocol := provider.GetProtocol(); strings.TrimSpace(protocol) != "" {
		return catalog.ProviderTemplateForProtocol(protocol)
	}
	return modelcard.ProviderTemplate{}, false
}

func resolveProviderLoginConfiguredProviderTemplate(catalog *modelcard.Catalog, runtimeProtocol string, provider config.Provider) (modelcard.ProviderTemplate, bool) {
	if catalog == nil {
		return modelcard.ProviderTemplate{}, false
	}
	templates := catalog.ProviderTemplateList()
	for _, template := range templates {
		if !providerLoginProviderTemplateProtocolMatches(template, runtimeProtocol) {
			continue
		}
		if providerLoginConfiguredPathMatchesAny(provider.APIPath, providerLoginProviderTemplateAPIPathCandidates(provider, template)) {
			return template, true
		}
	}
	for _, template := range templates {
		if !providerLoginProviderTemplateProtocolMatches(template, runtimeProtocol) {
			continue
		}
		if providerLoginConfiguredPathMatchesAny(provider.ForwardURL, providerLoginProviderTemplateForwardURLCandidates(provider, template)) {
			return template, true
		}
	}
	return modelcard.ProviderTemplate{}, false
}

func providerLoginProviderTemplateProtocolMatches(template modelcard.ProviderTemplate, runtimeProtocol string) bool {
	runtimeProtocol = strings.TrimSpace(runtimeProtocol)
	return runtimeProtocol == "" || strings.EqualFold(strings.TrimSpace(template.Protocol), runtimeProtocol)
}

func providerLoginConfiguredProviderMatchesTemplate(provider config.Provider, template modelcard.ProviderTemplate) bool {
	return providerLoginConfiguredPathMatchesAny(provider.APIPath, providerLoginProviderTemplateAPIPathCandidates(provider, template)) ||
		providerLoginConfiguredPathMatchesAny(provider.ForwardURL, providerLoginProviderTemplateForwardURLCandidates(provider, template))
}

func providerLoginConfiguredPathMatchesAny(configured string, templates []string) bool {
	configured = normalizeProviderLoginTemplatePath(configured)
	if configured == "" {
		return false
	}
	for _, template := range templates {
		if configured == normalizeProviderLoginTemplatePath(template) && configured != "" {
			return true
		}
	}
	return false
}

func normalizeProviderLoginTemplatePath(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	if parsed, err := url.Parse(value); err == nil && parsed.IsAbs() {
		value = parsed.Path
		if parsed.RawQuery != "" {
			value += "?" + parsed.RawQuery
		}
	}
	return strings.TrimRight(value, "/")
}

func sameProviderLoginTemplateID(left, right modelcard.ProviderTemplate) bool {
	return strings.EqualFold(strings.TrimSpace(left.ID), strings.TrimSpace(right.ID))
}

type providerLoginTemplateDefaults struct {
	APIPath                  string
	APIPathCandidates        []string
	ForwardURL               string
	ForwardURLCandidates     []string
	SupportTypes             []string
	MaxTokensLimit           int
	MaxTokensLimitCandidates []int
}

func providerLoginProviderTemplateDefaults(provider config.Provider, template modelcard.ProviderTemplate) providerLoginTemplateDefaults {
	defaults := providerLoginTemplateDefaults{
		APIPath:        strings.TrimSpace(template.APIPath),
		ForwardURL:     strings.TrimSpace(template.ForwardURL),
		SupportTypes:   append([]string(nil), template.SupportTypes...),
		MaxTokensLimit: template.MaxTokensLimit,
	}
	if strings.EqualFold(strings.TrimSpace(template.ID), "codex.responses") {
		if codexPath, ok := providerLoginCodexResponsesPathForBaseURL(provider.BaseURL); ok {
			defaults.APIPath = codexPath
			defaults.ForwardURL = codexPath
		}
	}
	defaults.APIPathCandidates = providerLoginProviderTemplatePathCandidates(template, defaults.APIPath, template.APIPath)
	defaults.ForwardURLCandidates = providerLoginProviderTemplatePathCandidates(template, defaults.ForwardURL, template.ForwardURL)
	defaults.MaxTokensLimitCandidates = providerLoginProviderTemplateMaxTokensLimitCandidates(template, defaults.MaxTokensLimit)
	return defaults
}

func providerLoginProviderTemplateAPIPathCandidates(provider config.Provider, template modelcard.ProviderTemplate) []string {
	return providerLoginProviderTemplateDefaults(provider, template).APIPathCandidates
}

func providerLoginProviderTemplateForwardURLCandidates(provider config.Provider, template modelcard.ProviderTemplate) []string {
	return providerLoginProviderTemplateDefaults(provider, template).ForwardURLCandidates
}

func providerLoginProviderTemplatePathCandidates(template modelcard.ProviderTemplate, values ...string) []string {
	out := make([]string, 0, len(values)+3)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		normalized := normalizeProviderLoginTemplatePath(value)
		for _, existing := range out {
			if normalizeProviderLoginTemplatePath(existing) == normalized {
				return
			}
		}
		out = append(out, value)
	}
	for _, value := range values {
		add(value)
	}
	if strings.EqualFold(strings.TrimSpace(template.ID), "codex.responses") {
		add("/v1/responses")
		add("/responses")
		add("/backend-api/codex/responses")
	}
	return out
}

func applyProviderLoginProviderTemplateDefaults(provider *config.Provider, template modelcard.ProviderTemplate, previous providerLoginTemplateDefaults, hasPrevious bool) {
	if provider == nil || strings.TrimSpace(template.ID) == "" {
		return
	}
	current := providerLoginProviderTemplateDefaults(*provider, template)
	provider.APIPath = providerLoginMergedTemplatePath(provider.APIPath, current.APIPath, previous.APIPathCandidates, hasPrevious)
	provider.ForwardURL = providerLoginMergedTemplatePath(provider.ForwardURL, current.ForwardURL, previous.ForwardURLCandidates, hasPrevious)
	provider.SupportTypes = providerLoginMergedTemplateSupportTypes(provider.SupportTypes, current.SupportTypes, previous.SupportTypes, hasPrevious)
	provider.MaxTokensLimit = providerLoginMergedTemplateMaxTokensLimit(provider.MaxTokensLimit, current.MaxTokensLimit, previous.MaxTokensLimitCandidates, hasPrevious)
}

func providerLoginMergedTemplatePath(configured, currentDefault string, previousDefaults []string, hasPrevious bool) string {
	if strings.TrimSpace(configured) == "" {
		return strings.TrimSpace(currentDefault)
	}
	if hasPrevious && providerLoginConfiguredPathMatchesAny(configured, previousDefaults) {
		return strings.TrimSpace(currentDefault)
	}
	return configured
}

func providerLoginMergedTemplateSupportTypes(configured, currentDefault, previousDefault []string, hasPrevious bool) []string {
	if len(configured) == 0 {
		return append([]string(nil), currentDefault...)
	}
	if hasPrevious && providerLoginStringSlicesEqualFold(configured, previousDefault) {
		return append([]string(nil), currentDefault...)
	}
	return configured
}

func providerLoginProviderTemplateMaxTokensLimitCandidates(template modelcard.ProviderTemplate, values ...int) []int {
	out := make([]int, 0, len(values)+2)
	add := func(value int) {
		if value <= 0 {
			return
		}
		for _, existing := range out {
			if existing == value {
				return
			}
		}
		out = append(out, value)
	}
	for _, value := range values {
		add(value)
	}
	// Keep historical template defaults so protocol switches still rewrite
	// providers that were provisioned before the catalog limit changed.
	switch strings.ToLower(strings.TrimSpace(template.ID)) {
	case "openai.chat", "codex.responses":
		add(10000)
		add(128000)
	case "anthropic.messages":
		add(10000)
		add(131072)
	}
	return out
}

func providerLoginMergedTemplateMaxTokensLimit(configured, currentDefault int, previousDefaults []int, hasPrevious bool) int {
	if configured <= 0 {
		return currentDefault
	}
	if hasPrevious && providerLoginConfiguredMaxTokensLimitMatchesAny(configured, previousDefaults) {
		return currentDefault
	}
	return configured
}

func providerLoginConfiguredMaxTokensLimitMatchesAny(configured int, previousDefaults []int) bool {
	if configured <= 0 {
		return false
	}
	for _, previous := range previousDefaults {
		if previous > 0 && configured == previous {
			return true
		}
	}
	return false
}

func providerLoginStringSlicesEqualFold(left, right []string) bool {
	left = providerLoginNormalizedStringSlice(left)
	right = providerLoginNormalizedStringSlice(right)
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func providerLoginNormalizedStringSlice(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		out = append(out, value)
	}
	return out
}

func providerLoginCodexResponsesPathForBaseURL(baseURL string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(baseURL))
	if !strings.Contains(lower, "chatgpt.com") {
		return "", false
	}
	if strings.Contains(lower, "/backend-api/codex") {
		return "/responses", true
	}
	return "/backend-api/codex/responses", true
}

func providerLoginAllModelsFilteredError(skipped []providerLoginModelSkippedByProtocolInfo) error {
	if len(skipped) == 0 {
		return fmt.Errorf("models endpoint returned no supported models after provider-template filtering")
	}
	return fmt.Errorf("models endpoint returned only models for other provider templates; first skipped models: %s", providerLoginSkippedByProtocolSummary(skipped, 5))
}

func providerLoginSkippedByProtocolSummary(skipped []providerLoginModelSkippedByProtocolInfo, limit int) string {
	if len(skipped) == 0 {
		return ""
	}
	if limit <= 0 || limit > len(skipped) {
		limit = len(skipped)
	}
	parts := make([]string, 0, limit+1)
	for _, item := range skipped[:limit] {
		model := strings.TrimSpace(item.Model)
		recommended := strings.TrimSpace(item.RecommendedProviderTemplate)
		if recommended == "" {
			recommended = strings.TrimSpace(item.RecommendedProtocol)
		}
		if recommended == "" {
			parts = append(parts, model)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s -> %s", model, recommended))
	}
	if len(skipped) > limit {
		parts = append(parts, fmt.Sprintf("... (%d more)", len(skipped)-limit))
	}
	return strings.Join(parts, ", ")
}

func buildProviderPersistenceUpdate(providerName string, candidate config.Provider, loginProtocol, authMode string, supportedModels []string, setDefault bool, verifiedAt string) config.ProviderConfigUpdate {
	update := config.ProviderConfigUpdate{
		Name:               providerName,
		SetDefaultProvider: setDefault,
		Enabled:            providerLoginBoolValuePtr(candidate.Enabled),
		Protocol:           providerLoginStringValuePtr(candidate.Protocol),
		BaseURL:            providerLoginStringValuePtr(candidate.BaseURL),
		APIKeyRef:          providerLoginStringValuePtr(candidate.APIKeyRef),
		AuthMode:           providerLoginStringValuePtr(authMode),
		ModelsPath:         providerLoginStringValuePtr(candidate.ModelsPath),
		ModelsVerifiedAt:   providerLoginStringValuePtr(verifiedAt),
		SupportedModels:    &supportedModels,
		DefaultModel:       providerLoginStringValuePtr(candidate.DefaultModel),
	}
	update.APIPath = providerLoginStringValuePtr(candidate.APIPath)
	update.ForwardURL = providerLoginStringValuePtr(candidate.ForwardURL)
	supportTypes := append([]string(nil), candidate.SupportTypes...)
	update.SupportTypes = &supportTypes
	maxTokensLimit := candidate.MaxTokensLimit
	update.MaxTokensLimit = &maxTokensLimit
	if len(candidate.ModelCapabilities) > 0 {
		capabilities := cloneProviderLoginModelCapabilities(candidate.ModelCapabilities)
		update.ModelCapabilities = &capabilities
	}
	if authMode == providerAuthModeOAuth {
		update.APIKey = providerLoginStringValuePtr("")
		update.AuthRef = providerLoginStringValuePtr(candidate.AuthRef)
	} else {
		update.APIKey = providerLoginStringValuePtr("")
		update.AuthRef = providerLoginStringValuePtr("")
	}
	if strings.TrimSpace(candidate.SiteType) != "" {
		update.SiteType = providerLoginStringValuePtr(candidate.SiteType)
	}
	if strings.TrimSpace(candidate.SiteTypeConfidence) != "" {
		update.SiteTypeConfidence = providerLoginStringValuePtr(candidate.SiteTypeConfidence)
	}
	if strings.TrimSpace(candidate.SiteTypeDetectedAt) != "" {
		update.SiteTypeDetectedAt = providerLoginStringValuePtr(candidate.SiteTypeDetectedAt)
	}
	if len(candidate.SiteTypeScores) > 0 {
		scores := cloneStringIntMap(candidate.SiteTypeScores)
		update.SiteTypeScores = &scores
	}
	if strings.TrimSpace(candidate.AccountAuthRef) != "" {
		update.AccountAuthRef = providerLoginStringValuePtr(candidate.AccountAuthRef)
	}
	if candidate.Account != nil {
		accountCopy := *candidate.Account
		if candidate.Account.Usage != nil {
			usageCopy := *candidate.Account.Usage
			accountCopy.Usage = &usageCopy
		}
		if len(candidate.Account.Subscriptions) > 0 {
			accountCopy.Subscriptions = append([]config.ProviderAccountSubscription(nil), candidate.Account.Subscriptions...)
		}
		update.Account = &accountCopy
	}
	_ = loginProtocol
	return update
}

func buildProviderLoginModelCapabilities(providerName, loginProtocol string, provider config.Provider, models []providerModelInfo) map[string]config.ModelCapabilitySpec {
	defaultEfforts := defaultProviderLoginReasoningEfforts(providerName, loginProtocol, provider, models)
	capabilities := make(map[string]config.ModelCapabilitySpec)

	for _, model := range models {
		modelID := strings.TrimSpace(model.ID)
		if modelID == "" {
			continue
		}
		spec := providerLoginModelCapabilitySpec(model)
		if len(spec.ReasoningEfforts) == 0 && providerLoginModelUsesDefaultReasoningEfforts(modelID, providerName, loginProtocol, provider) {
			spec.ReasoningEfforts = append([]string(nil), defaultEfforts...)
			spec.ReasoningModel = len(spec.ReasoningEfforts) > 0
		}
		if !providerLoginModelCapabilityIsEmpty(spec) {
			capabilities[modelID] = spec
		}
	}

	if providerLoginUsesWildcardReasoningEfforts(loginProtocol, provider) && len(defaultEfforts) > 0 {
		spec := capabilities["*"]
		if len(spec.ReasoningEfforts) == 0 {
			spec.ReasoningEfforts = append([]string(nil), defaultEfforts...)
			spec.ReasoningModel = true
			capabilities["*"] = spec
		}
	}
	if len(capabilities) == 0 {
		return nil
	}
	return capabilities
}

func providerLoginModelCapabilitySpec(model providerModelInfo) config.ModelCapabilitySpec {
	spec := config.ModelCapabilitySpec{}
	if len(model.InputModalities) > 0 {
		spec.InputModalities = dedupeProviderStringOptions(model.InputModalities)
	}
	if len(model.ReasoningEfforts) > 0 {
		spec.ReasoningEfforts = dedupeProviderStringOptions(model.ReasoningEfforts)
		spec.ReasoningModel = true
	}
	// 端点显式声明的 reasoning 标记（无档位列表时同样生效）。
	if model.ReasoningModel {
		spec.ReasoningModel = true
	}
	if effort := strings.TrimSpace(model.DefaultReasoningEffort); effort != "" {
		spec.DefaultReasoningEffort = effort
	}
	if model.MaxContextTokens > 0 {
		spec.MaxContextTokens = model.MaxContextTokens
	}
	if model.MaxTokens > 0 {
		spec.MaxTokens = model.MaxTokens
	}
	if model.SupportsRemoteCodex {
		spec.SupportsRemoteCompact = true
	}
	return spec
}

func defaultProviderLoginReasoningEfforts(providerName, loginProtocol string, provider config.Provider, models []providerModelInfo) []string {
	return providercompat.DefaultLoginReasoningEfforts(providercompat.Context{
		ProviderName: providerName,
		Protocol:     runtimeProtocolForLoginProtocol(loginProtocol),
		BaseURL:      provider.BaseURL,
		Model:        providerLoginCompatModelHint(providerName, loginProtocol, provider, models),
	})
}

func providerLoginModelUsesDefaultReasoningEfforts(modelID, providerName, loginProtocol string, provider config.Provider) bool {
	return providercompat.LoginModelUsesDefaultReasoningEfforts(providercompat.Context{
		ProviderName: providerName,
		Protocol:     runtimeProtocolForLoginProtocol(loginProtocol),
		BaseURL:      provider.BaseURL,
		Model:        modelID,
	}, modelID)
}

func providerLoginUsesWildcardReasoningEfforts(loginProtocol string, provider config.Provider) bool {
	return providercompat.LoginUsesWildcardReasoningEfforts(providercompat.Context{
		Protocol: runtimeProtocolForLoginProtocol(loginProtocol),
		BaseURL:  provider.BaseURL,
	})
}

func providerLoginCompatModelHint(providerName, loginProtocol string, provider config.Provider, models []providerModelInfo) string {
	modelIDs := make([]string, 0, len(models))
	for _, model := range models {
		if modelID := strings.TrimSpace(model.ID); modelID != "" {
			modelIDs = append(modelIDs, modelID)
		}
	}
	return providercompat.LoginModelHint(providercompat.Context{
		ProviderName: providerName,
		Protocol:     runtimeProtocolForLoginProtocol(loginProtocol),
		BaseURL:      provider.BaseURL,
	}, modelIDs)
}

func buildProviderLoginModelCapabilitiesForLogin(
	providerName, loginProtocol string,
	provider config.Provider,
	models []providerModelInfo,
	catalog *modelcard.Catalog,
) (map[string]config.ModelCapabilitySpec, []providerLoginModelCardAppliedInfo, []providerLoginModelCardSkippedInfo) {
	merged := cloneProviderLoginModelCapabilities(provider.ModelCapabilities)
	if merged == nil {
		merged = make(map[string]config.ModelCapabilitySpec)
	}
	defaultEfforts := defaultProviderLoginReasoningEfforts(providerName, loginProtocol, provider, models)
	ctx := modelcard.Context{
		ProviderName:    providerName,
		LoginProtocol:   loginProtocol,
		RuntimeProtocol: runtimeProtocolForLoginProtocol(loginProtocol),
		BaseURL:         provider.BaseURL,
	}
	if catalog != nil {
		if template, ok := resolveProviderLoginProviderTemplate(catalog, runtimeProtocolForLoginProtocol(loginProtocol), provider); ok {
			ctx.ProviderTemplate = strings.TrimSpace(template.ID)
		}
	}
	applied := make([]providerLoginModelCardAppliedInfo, 0)
	skipped := make([]providerLoginModelCardSkippedInfo, 0)

	for _, model := range models {
		modelID := strings.TrimSpace(model.ID)
		if modelID == "" {
			continue
		}
		existing := merged[modelID]
		remote := providerLoginModelCapabilitySpec(model)
		compat := providerLoginCompatModelCapabilitySpec(modelID, providerName, loginProtocol, provider, defaultEfforts)
		cardCapability := config.ModelCapabilitySpec{}
		cardApplied := []modelcard.AppliedCard(nil)
		if catalog != nil {
			cardCapability, cardApplied = catalog.Resolve(ctx, modelID)
			if len(cardApplied) == 0 {
				skipped = append(skipped, providerLoginModelCardSkippedInfo{Model: modelID, Reason: "no_matching_card"})
			}
			for _, item := range cardApplied {
				applied = append(applied, providerLoginModelCardAppliedInfo{
					Model:  modelID,
					CardID: item.CardID,
					Fields: append([]string(nil), item.Fields...),
				})
			}
		}
		spec := modelcard.MergeCapability(existing, remote, cardCapability, compat)
		if !providerLoginModelCapabilityIsEmpty(spec) {
			merged[modelID] = spec
		}
	}

	if providerLoginUsesWildcardReasoningEfforts(loginProtocol, provider) && len(defaultEfforts) > 0 {
		compat := config.ModelCapabilitySpec{
			ReasoningModel:   true,
			ReasoningEfforts: append([]string(nil), defaultEfforts...),
		}
		spec := modelcard.MergeCapability(merged["*"], config.ModelCapabilitySpec{}, config.ModelCapabilitySpec{}, compat)
		if !providerLoginModelCapabilityIsEmpty(spec) {
			merged["*"] = spec
		}
	}
	if len(merged) == 0 {
		return nil, applied, skipped
	}
	return merged, applied, skipped
}

func providerLoginCompatModelCapabilitySpec(modelID, providerName, loginProtocol string, provider config.Provider, defaultEfforts []string) config.ModelCapabilitySpec {
	if len(defaultEfforts) == 0 {
		return config.ModelCapabilitySpec{}
	}
	if !providerLoginModelUsesDefaultReasoningEfforts(modelID, providerName, loginProtocol, provider) {
		return config.ModelCapabilitySpec{}
	}
	return config.ModelCapabilitySpec{
		ReasoningModel:   true,
		ReasoningEfforts: append([]string(nil), defaultEfforts...),
	}
}

func mergeProviderLoginModelCapabilities(existing, discovered map[string]config.ModelCapabilitySpec) map[string]config.ModelCapabilitySpec {
	if len(discovered) == 0 {
		return cloneProviderLoginModelCapabilities(existing)
	}
	merged := cloneProviderLoginModelCapabilities(existing)
	if merged == nil {
		merged = make(map[string]config.ModelCapabilitySpec, len(discovered))
	}
	for model, spec := range discovered {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		merged[model] = mergeProviderLoginModelCapabilitySpec(merged[model], spec)
	}
	return merged
}

func mergeProviderLoginModelCapabilitySpec(base, update config.ModelCapabilitySpec) config.ModelCapabilitySpec {
	if len(update.InputModalities) > 0 {
		base.InputModalities = append([]string(nil), update.InputModalities...)
	}
	if update.NativeTools.ImageGeneration {
		base.NativeTools.ImageGeneration = true
	}
	if update.NativeTools.ImagesGenerationsAPI {
		base.NativeTools.ImagesGenerationsAPI = true
	}
	if update.ReasoningModel {
		base.ReasoningModel = true
	}
	if len(update.ReasoningEfforts) > 0 {
		base.ReasoningEfforts = append([]string(nil), update.ReasoningEfforts...)
	}
	if effort := strings.TrimSpace(update.DefaultReasoningEffort); effort != "" {
		base.DefaultReasoningEffort = effort
	}
	if update.MaxContextTokens > 0 {
		base.MaxContextTokens = update.MaxContextTokens
	}
	if update.MaxTokens > 0 {
		base.MaxTokens = update.MaxTokens
	}
	if update.SupportsRemoteCompact {
		base.SupportsRemoteCompact = true
	}
	return base
}

func cloneProviderLoginModelCapabilities(input map[string]config.ModelCapabilitySpec) map[string]config.ModelCapabilitySpec {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]config.ModelCapabilitySpec, len(input))
	for key, value := range input {
		if strings.TrimSpace(key) == "" {
			continue
		}
		if len(value.InputModalities) > 0 {
			value.InputModalities = append([]string(nil), value.InputModalities...)
		}
		if len(value.ReasoningEfforts) > 0 {
			value.ReasoningEfforts = append([]string(nil), value.ReasoningEfforts...)
		}
		if len(value.ReasoningEffortBudgets) > 0 {
			budgets := make(map[string]int, len(value.ReasoningEffortBudgets))
			for budgetKey, budgetValue := range value.ReasoningEffortBudgets {
				budgets[budgetKey] = budgetValue
			}
			value.ReasoningEffortBudgets = budgets
		}
		if value.InlineReasoning != nil {
			value.InlineReasoning = config.CloneInlineReasoningConfig(value.InlineReasoning)
		}
		output[strings.TrimSpace(key)] = value
	}
	return output
}

func providerLoginModelCapabilityIsEmpty(spec config.ModelCapabilitySpec) bool {
	return len(spec.InputModalities) == 0 &&
		!spec.NativeTools.ImageGeneration &&
		!spec.NativeTools.ImagesGenerationsAPI &&
		!spec.ReasoningModel &&
		spec.ReplayReasoningContent == nil &&
		config.InlineReasoningConfigIsEmpty(spec.InlineReasoning) &&
		len(spec.ReasoningEfforts) == 0 &&
		len(spec.ReasoningEffortBudgets) == 0 &&
		strings.TrimSpace(spec.DefaultReasoningEffort) == "" &&
		spec.MaxContextTokens == 0 &&
		spec.MaxTokens == 0 &&
		spec.AutoCompactRatio == 0 &&
		spec.AutoCompactTokenLimit == 0 &&
		strings.TrimSpace(spec.AutoCompactMode) == "" &&
		!spec.SupportsRemoteCompact &&
		strings.TrimSpace(spec.CompactReasoningEffort) == ""
}

func applyProviderLoginConfigUpdate(cfg *config.Config, providerName string, provider config.Provider, setDefault bool) {
	if cfg == nil {
		return
	}
	if cfg.Providers.Items == nil {
		cfg.Providers.Items = make(map[string]config.Provider)
	}
	cfg.Providers.Items[providerName] = provider
	if setDefault {
		cfg.Providers.DefaultProvider = providerName
	}
}

func loginProtocolFromProvider(provider config.Provider, mode string) string {
	protocol := provider.GetProtocol()
	if protocol == "codex" {
		if normalizeProviderAuthMode(mode) == providerAuthModeOAuth || strings.EqualFold(provider.AuthMode, providerAuthModeOAuth) {
			return "codex-oauth"
		}
		return "codex-apikey"
	}
	return protocol
}

func normalizeLoginProtocol(protocol, mode string) string {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	mode = normalizeProviderAuthMode(mode)
	if protocol == providerLoginProtocolAuto {
		return providerLoginProtocolAuto
	}
	if protocol == "openai-image" {
		return providerLoginProtocolOpenAIImage
	}
	if protocol == "codex" {
		if mode == providerAuthModeOAuth {
			return "codex-oauth"
		}
		return "codex-apikey"
	}
	if protocol == "codex-api-key" || protocol == "codex-apikey" {
		return "codex-apikey"
	}
	return protocol
}

func normalizeProviderAuthMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "", "apikey", "api-key", "key":
		return providerAuthModeAPIKey
	case "oauth", "chatgpt", "device-code", "device_code":
		return providerAuthModeOAuth
	default:
		return mode
	}
}

func runtimeProtocolForLoginProtocol(protocol string) string {
	switch normalizeLoginProtocol(protocol, "") {
	case "codex-apikey", "codex-oauth":
		return "codex"
	case providerLoginProtocolAuto:
		return "openai"
	default:
		return normalizeLoginProtocol(protocol, "")
	}
}

func isSupportedLoginProtocol(protocol string) bool {
	switch normalizeLoginProtocol(protocol, "") {
	case providerLoginProtocolAuto, "openai", providerLoginProtocolOpenAIImage, "anthropic", "gemini", "codex-apikey", "codex-oauth":
		return true
	default:
		return false
	}
}

func loginProtocolOptions() []string {
	return []string{providerLoginProtocolAuto, "openai", providerLoginProtocolOpenAIImage, "codex-apikey", "anthropic", "gemini", "codex-oauth"}
}

// printLoginProtocolOptions submits the protocol list as a single PrintLine
// block. In the unified chat surface every PrintLine becomes an independent
// transcript cell separated by a gap row (boundary.ResolveGap), so per-line
// calls would render a blank line between every protocol row. A single
// multi-line cell stays dense while the block itself keeps one gap before
// and after it.
func printLoginProtocolOptions(prompter providerLoginPrompter, title string, options []string) {
	if prompter == nil {
		return
	}
	var block strings.Builder
	block.WriteString(title)
	for i, option := range options {
		block.WriteString("\n")
		block.WriteString(fmt.Sprintf("  [%d] %s", i+1, option))
	}
	prompter.PrintLine(block.String())
}

func promptLoginProtocol(prompter providerLoginPrompter) (string, error) {
	options := loginProtocolOptions()
	if selectPrompter, ok := prompter.(providerLoginSelectPrompter); ok {
		selected, cancelled, selectErr := selectPrompter.PromptSelect("登录协议", "protocol", options, providerLoginProtocolAuto, false)
		switch {
		case selectErr == nil && cancelled:
			return "", errChatLoginPickerCancelled
		case selectErr == nil:
			return selected, nil
		case !errors.Is(selectErr, ui.ErrFullScreenUnavailable):
			return "", selectErr
		}
		// ErrFullScreenUnavailable → fall back to the numbered text picker.
	}
	printLoginProtocolOptions(prompter, "请选择登录协议:", options)
	for {
		value, err := prompter.PromptText("协议编号或名称", "auto", true)
		if err != nil {
			return "", err
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return providerLoginProtocolAuto, nil
		}
		for i, option := range options {
			if value == fmt.Sprintf("%d", i+1) || strings.EqualFold(value, option) {
				return option, nil
			}
		}
		prompter.PrintLine("无效协议，请重新输入")
	}
}

func authStorePathForResult(req providerLoginRequest, authMode string) string {
	if authMode != providerAuthModeOAuth && authMode != providerAuthModeAPIKey {
		return ""
	}
	if strings.TrimSpace(req.AuthStorePath) != "" {
		return strings.TrimSpace(req.AuthStorePath)
	}
	return config.DefaultAuthStorePath()
}

func resolveLoginAPIKeyRef(existing config.Provider, exists bool, providerName string) string {
	if exists && strings.TrimSpace(existing.APIKeyRef) != "" {
		return strings.TrimSpace(existing.APIKeyRef)
	}
	if strings.TrimSpace(providerName) != "" {
		return strings.TrimSpace(providerName)
	}
	return ""
}

func stringInListFold(value string, list []string) bool {
	value = strings.TrimSpace(value)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), value) {
			return true
		}
	}
	return false
}

func canonicalStringFromList(value string, list []string) string {
	value = strings.TrimSpace(value)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), value) {
			return strings.TrimSpace(item)
		}
	}
	return value
}

func maskSecretForDisplay(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ""
	}
	if len(secret) <= 8 {
		return "****"
	}
	return secret[:4] + "..." + secret[len(secret)-4:]
}

// maskAPIKeyForDisplay 返回 API key 的掩码回显：保留密钥标识前缀（第一个
// "-" 及其之前，如 sk- / sk-proj- / sk-or-）并连同前缀后 4 字符与尾部 4
// 字符一起保留，便于识别是哪一把 key（如 sk-proj...f456）。无分隔符或
// 前缀后不足 4 个可显示字符时退化为 前4 + "..." + 后4；<=8 字符整段打码。
func maskAPIKeyForDisplay(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ""
	}
	if len(secret) <= 8 {
		return "****"
	}
	idx := strings.Index(secret, "-")
	if idx < 0 || idx+1 >= len(secret)-4 {
		return secret[:4] + "..." + secret[len(secret)-4:]
	}
	midEnd := idx + 5
	if midEnd > len(secret)-4 {
		midEnd = len(secret) - 4
	}
	return secret[:idx+1] + secret[idx+1:midEnd] + "..." + secret[len(secret)-4:]
}

func providerLoginStringValuePtr(value string) *string {
	value = strings.TrimSpace(value)
	return &value
}

func providerLoginBoolValuePtr(value bool) *bool {
	return &value
}
