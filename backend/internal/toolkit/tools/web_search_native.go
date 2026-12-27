package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/searchconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// ---------------------------------------------------------------------------
// Provider/model-native web search (P2-5b/c).
//
// The native chain member uses a separate Messages or Responses request.
// A model preference overrides the default unless adapters_only is enforced.
// Advertising support alone does not opt an unconfigured user into paid search.
// ---------------------------------------------------------------------------

const (
	webSearchNativeName = "native"

	defaultNativeMaxUses    = 5
	defaultNativeAPIKeyEnv  = "DEEPSEEK_API_KEY"
	defaultNativeBaseURL    = "https://api.deepseek.com/anthropic/v1"
	defaultNativeAPIVersion = "2023-06-01"
	defaultNativeMaxTokens  = 4096
)

// webSearchNativeConfig is the resolved native-search configuration (runtime
// config + built-in defaults). Zero/absent config fields resolve to defaults,
// so NewWebSearchTool() keeps the historical behavior.
type webSearchNativeConfig struct {
	mode       string
	allow      []string
	provider   string
	model      string
	maxUses    int
	apiKey     string
	apiKeyEnv  string
	baseURL    string
	apiVersion string
	maxTokens  int
}

// enabled reports whether the native member may participate in the chain at all.
func (c webSearchNativeConfig) enabled() bool {
	return c.mode == searchconfig.NativeModePrefer || c.mode == searchconfig.NativeModeForce
}

// resolveWebSearchNativeConfig resolves the native-search configuration. An
// unknown mode fails safe to "off": a typo must never silently enable native
// routing.
func resolveWebSearchNativeConfig(cfg *runtimecfg.RuntimeConfig) webSearchNativeConfig {
	resolved := webSearchNativeConfig{
		mode:       searchconfig.NativeModeOff,
		apiKeyEnv:  defaultNativeAPIKeyEnv,
		apiVersion: defaultNativeAPIVersion,
		maxUses:    defaultNativeMaxUses,
		maxTokens:  defaultNativeMaxTokens,
	}
	if cfg == nil {
		return resolved
	}
	native := cfg.WebSearch.Native
	resolved.mode = searchconfig.NormalizeNativeMode(native.Mode)
	for _, pattern := range native.Allow {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			resolved.allow = append(resolved.allow, trimmed)
		}
	}
	resolved.provider = strings.TrimSpace(native.Provider)
	resolved.model = strings.TrimSpace(native.Model)
	if native.MaxUses > 0 {
		resolved.maxUses = native.MaxUses
	}
	if native.MaxTokens > 0 {
		resolved.maxTokens = native.MaxTokens
	}
	resolved.apiKey = strings.TrimSpace(native.APIKey)
	if env := strings.TrimSpace(native.APIKeyEnv); env != "" {
		resolved.apiKeyEnv = env
	}
	resolved.baseURL = strings.TrimSpace(native.BaseURL)
	if version := strings.TrimSpace(native.APIVersion); version != "" {
		resolved.apiVersion = version
	}
	return resolved
}

// webSearchProvidersFromConfig returns the runtime-config chain order (the
// legacy WEB_SEARCH_PROVIDERS env var still wins when set).
func webSearchProvidersFromConfig(cfg *runtimecfg.RuntimeConfig) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.WebSearch.Providers)
}

// nativeSearchTarget is the resolved, validated native-search target.
type nativeSearchTarget struct {
	responses bool
	provider  string
	model     string
	endpoint  string
	apiKey    string
}

// searchProviderUnavailableError marks a native-routing configuration failure
// (mode=force) so the chain classifier can stamp SEARCH_PROVIDER_UNAVAILABLE.
type searchProviderUnavailableError struct{ reason string }

func (e *searchProviderUnavailableError) Error() string {
	return "搜索后端不可用: " + e.reason
}

// Resolve the current turn, not the process default. Rebuild on a private
// copy: one tool instance can serve different models at the same time.
func (w *WebSearchTool) forSearchRoute(ctx context.Context) *WebSearchTool {
	// buildProviders already removed native, even from WEB_SEARCH_PROVIDERS.
	// Do not consult model preferences or credentials under the global lock.
	if w.native.mode == searchconfig.NativeModeAdaptersOnly || w.providerConfig == nil {
		return w
	}
	route := toolctx.CurrentSearchRoute(ctx)
	global := w.providerConfig()
	if route.Provider == "" && global != nil {
		if global.AICLI != nil && global.AICLI.Chat != nil {
			route.Provider = global.AICLI.Chat.DefaultProvider
			if route.Model == "" {
				route.Model = global.AICLI.Chat.DefaultModel
			}
		}
		if route.Provider == "" {
			route.Provider = global.Providers.DefaultProvider
		}
	}
	if route.Provider == "" {
		return w
	}
	next := *w
	next.providerConfig = func() *agentconfig.Config { return global }
	var enabled *bool
	if p := lookupAgentProvider(global, route.Provider); p != nil {
		if route.Model == "" {
			route.Model = p.DefaultModel
		}
		spec, _ := agentconfig.ResolveModelCapabilitySpec(route.Model, p.ModelCapabilities)
		enabled = spec.EffectiveNativeWebSearch().Enabled
	}
	switch {
	case enabled != nil && *enabled:
		next.native.mode = searchconfig.NativeModePrefer
		next.native.provider, next.native.model = route.Provider, route.Model
		// A model opt-in uses that model's endpoint/key, never a pinned
		// auxiliary search account or a different provider's environment.
		next.native.baseURL, next.native.apiKey, next.native.apiKeyEnv = "", "", ""
	case enabled != nil:
		next.native.mode = searchconfig.NativeModeOff
	case !w.native.enabled() || w.native.provider != "" || w.native.model != "" ||
		w.native.baseURL != "" || w.native.apiKey != "" || w.native.apiKeyEnv != defaultNativeAPIKeyEnv:
		// A legacy auxiliary account must not follow a change of session origin.
		return w
	default:
		next.native.provider, next.native.model = route.Provider, route.Model
	}
	if target, err := next.resolveNativeSearchTarget(); err == nil {
		next.nativeTarget = &target
	}
	next.providers = next.buildProviders()
	return &next
}

// resolveNativeSearchTarget resolves the target provider/model, validates the
// capability bit (P2-5a), the allowlist, the endpoint, and the credential. It
// performs local checks only (no network I/O).
func (w *WebSearchTool) resolveNativeSearchTarget() (nativeSearchTarget, error) {
	if w.nativeTarget != nil {
		return *w.nativeTarget, nil
	}
	target := nativeSearchTarget{}
	cfg := w.native
	if !cfg.enabled() {
		return target, fmt.Errorf("webSearch.native.mode 为 %s", cfg.mode)
	}

	providerName := cfg.provider
	modelName := cfg.model
	global := w.providerConfig()
	if global != nil {
		if global.AICLI != nil && global.AICLI.Chat != nil {
			if providerName == "" {
				providerName = strings.TrimSpace(global.AICLI.Chat.DefaultProvider)
			}
			if modelName == "" {
				modelName = strings.TrimSpace(global.AICLI.Chat.DefaultModel)
			}
		}
		if providerName == "" {
			providerName = strings.TrimSpace(global.Providers.DefaultProvider)
		}
	}
	if providerName == "" {
		return target, fmt.Errorf("未指定目标 provider（webSearch.native.provider 与会话默认均为空）")
	}
	provider := lookupAgentProvider(global, providerName)
	if provider == nil {
		return target, fmt.Errorf("目标 provider %q 未在 agent 配置中注册", providerName)
	}
	if modelName == "" {
		modelName = strings.TrimSpace(provider.DefaultModel)
	}
	if modelName == "" {
		return target, fmt.Errorf("目标 provider %q 没有可用模型（webSearch.native.model 为空且未配置默认模型）", providerName)
	}
	if !nativeAllowMatches(cfg.allow, providerName, modelName) {
		return target, fmt.Errorf("目标 %s/%s 不在 allowlist 中", providerName, modelName)
	}

	capability, ok := agentconfig.ResolveModelCapabilitySpec(modelName, provider.ModelCapabilities)
	search := capability.EffectiveNativeWebSearch()
	if !ok || !search.Supported || (search.Enabled != nil && !*search.Enabled) {
		return target, fmt.Errorf("模型 %q 未声明原生搜索能力（model capability native_tools.web_search / supports_search_tool）", modelName)
	}

	protocol := strings.ToLower(search.Protocol)
	target.responses = protocol == "responses" || protocol == "openai_responses"
	endpoint := strings.TrimRight(cfg.baseURL, "/")
	if endpoint == "" {
		base := strings.TrimRight(strings.TrimSpace(provider.BaseURL), "/")
		if base == "" && strings.EqualFold(providerName, "deepseek") {
			base = "https://api.deepseek.com"
		}
		if protocol == "" {
			protocol = provider.GetProtocol()
		}
		switch {
		case !target.responses && (base == "https://api.deepseek.com" || base == "https://api.deepseek.com/v1"):
			endpoint = defaultNativeBaseURL
		case protocol == "anthropic" || protocol == "anthropic_server_tool":
			endpoint = agentconfig.JoinBaseURLAndPath(base, "/v1")
		case protocol == "codex" || protocol == "responses" || protocol == "openai" || protocol == "openai_responses":
			endpoint = agentconfig.JoinBaseURLAndPath(base, "/v1")
			target.responses = true
		default:
			return target, fmt.Errorf("未支持的模型搜索协议 %q", protocol)
		}
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return target, fmt.Errorf("原生搜索端点无效")
	}

	apiKey := cfg.apiKey
	if apiKey == "" && !strings.EqualFold(strings.TrimSpace(provider.AuthMode), agentconfig.AuthKeyTypeOAuth) {
		origin, _ := url.Parse(provider.BaseURL)
		if cfg.baseURL == "" || (origin != nil && origin.Scheme == parsed.Scheme && origin.Host == parsed.Host) {
			apiKey = strings.TrimSpace(provider.GetAPIKey())
		}
	}
	if apiKey == "" && cfg.apiKeyEnv != "" && (cfg.apiKeyEnv != defaultNativeAPIKeyEnv || parsed.Host == "api.deepseek.com") {
		apiKey = strings.TrimSpace(os.Getenv(cfg.apiKeyEnv))
	}
	if apiKey == "" {
		return target, fmt.Errorf("缺少凭据（%s 为空且 provider %q 未配置 key）", cfg.apiKeyEnv, providerName)
	}
	if cfg.maxUses <= 0 || cfg.maxTokens <= 0 {
		return target, fmt.Errorf("maxUses/maxTokens 必须为正整数")
	}

	target.provider = providerName
	target.model = modelName
	target.endpoint = endpoint
	target.apiKey = apiKey
	return target, nil
}

// nativeAvailable reports whether the native member should join a prefer-mode
// chain. It never performs network I/O.
func (w *WebSearchTool) nativeAvailable() bool {
	_, err := w.resolveNativeSearchTarget()
	return err == nil
}

// lookupAgentProvider finds a provider entry by name (case-insensitive).
func lookupAgentProvider(cfg *agentconfig.Config, name string) *agentconfig.Provider {
	name = strings.TrimSpace(name)
	if cfg == nil || name == "" {
		return nil
	}
	if provider, ok := cfg.Providers.Items[name]; ok {
		copied := provider
		return &copied
	}
	for key, provider := range cfg.Providers.Items {
		if strings.EqualFold(strings.TrimSpace(key), name) {
			copied := provider
			return &copied
		}
	}
	return nil
}

// nativeAllowMatches matches provider/model glob patterns: "deepseek/*" matches
// "deepseek/<model>", a pattern without "/" matches the provider name alone.
// An empty allowlist does not restrict (capability/credential gates still apply).
func nativeAllowMatches(allow []string, provider, model string) bool {
	if len(allow) == 0 {
		return true
	}
	effective := 0
	for _, pattern := range allow {
		if strings.TrimSpace(pattern) != "" {
			effective++
		}
	}
	if effective == 0 {
		return true
	}
	full := strings.ToLower(provider + "/" + model)
	providerOnly := strings.ToLower(provider)
	for _, pattern := range allow {
		pattern = strings.ToLower(strings.TrimSpace(pattern))
		if pattern == "" {
			continue
		}
		if matched, err := path.Match(pattern, full); err == nil && matched {
			return true
		}
		if !strings.Contains(pattern, "/") {
			if matched, err := path.Match(pattern, providerOnly); err == nil && matched {
				return true
			}
		}
	}
	return false
}

// searchNativeProvider runs one search through the native target. Unavailable
// configuration surfaces as searchProviderUnavailableError so the chain can
// classify it as SEARCH_PROVIDER_UNAVAILABLE.
func (w *WebSearchTool) searchNativeProvider(ctx context.Context, query string, count int) (string, []DuckDuckGoResult, error) {
	target, err := w.resolveNativeSearchTarget()
	if err != nil {
		return "", nil, &searchProviderUnavailableError{reason: err.Error()}
	}
	results, err := w.callNativeSearch(ctx, target, query, count)
	if err != nil {
		return "", nil, err
	}
	return webSearchNativeName, results, nil
}

// callNativeSearch performs the Anthropic-compatible Messages request with the
// server-side web_search tool. Redirects are rejected: a 3xx response is an
// error instead of shipping the credential to a different origin.
func (w *WebSearchTool) callNativeSearch(ctx context.Context, target nativeSearchTarget, query string, count int) ([]DuckDuckGoResult, error) {
	if target.responses {
		return w.searchResponses(ctx, target, query, count)
	}
	if count < 1 {
		count = defaultNativeMaxUses
	}
	endpoint := strings.TrimRight(target.endpoint, "/") + "/messages"
	body, err := json.Marshal(nativeAnthropicRequest{
		Model:     target.model,
		MaxTokens: w.native.maxTokens,
		Messages: []nativeAnthropicMessage{{
			Role: "user",
			Content: []nativeAnthropicTextBlock{{
				Type: "text",
				Text: "Perform a web search for the query: " + query,
			}},
		}},
		Tools: []nativeAnthropicTool{{
			Type:    "web_search_20250305",
			Name:    "web_search",
			MaxUses: w.native.maxUses,
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("原生搜索请求编码失败: %w", err)
	}

	// Official DeepSeek expects x-api-key; an Anthropic-compatible proxy may
	// expect Authorization: Bearer — send both so either resolves.
	payload, err := w.fetchWebSearchAPI(ctx, http.MethodPost, endpoint, "原生搜索", map[string]string{
		"x-api-key": target.apiKey, "authorization": "Bearer " + target.apiKey,
		"anthropic-version": w.native.apiVersion, "user-agent": "ai-agent-runtime/" + webSearchNativeName,
		"content-type": "application/json", "accept": "application/json",
	}, body)
	if err != nil {
		return nil, err
	}

	var parsed nativeAnthropicResponse
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return nil, fmt.Errorf("原生搜索响应无法解析: %w", err)
	}
	return mapNativeAnthropicResponse(&parsed, count)
}

// mapNativeAnthropicResponse maps web_search_tool_result blocks to chain
// results, joining each URL to its first text-citation excerpt as the snippet
// (DSH citationSnippets semantics). Absence of any result block is an error —
// strict mode: never scrape prose as a fallback.
func mapNativeAnthropicResponse(resp *nativeAnthropicResponse, count int) ([]DuckDuckGoResult, error) {
	if resp == nil {
		return nil, fmt.Errorf("原生搜索响应为空")
	}
	snippets := make(map[string]string)
	for _, block := range resp.Content {
		if block.Type != "text" {
			continue
		}
		for _, citation := range block.Citations {
			urlText := strings.TrimSpace(citation.URL)
			text := strings.TrimSpace(citation.CitedText)
			if urlText == "" || text == "" {
				continue
			}
			if _, exists := snippets[urlText]; !exists {
				snippets[urlText] = text
			}
		}
	}

	results := make([]DuckDuckGoResult, 0, count)
	seen := make(map[string]struct{})
	sawResultBlock := false
	for _, block := range resp.Content {
		if block.Type != "web_search_tool_result" {
			continue
		}
		sawResultBlock = true
		for _, item := range block.Content {
			if item.Type != "web_search_result" {
				continue
			}
			urlText := strings.TrimSpace(item.URL)
			if urlText == "" {
				continue
			}
			if _, exists := seen[urlText]; exists {
				continue
			}
			seen[urlText] = struct{}{}
			title := strings.TrimSpace(item.Title)
			snippet := snippets[urlText]
			if snippet == "" {
				snippet = title
			}
			results = append(results, DuckDuckGoResult{Title: title, URL: urlText, Snippet: snippet, PublishedAt: strings.TrimSpace(item.PageAge)})
			if len(results) >= count {
				break
			}
		}
		if len(results) >= count {
			break
		}
	}
	if !sawResultBlock {
		return nil, fmt.Errorf("原生搜索未返回 web_search_tool_result 块（请求可能未触发原生搜索）")
	}
	return results, nil
}

// nativeAnthropicRequest is the provider-private Messages request subset for
// one auxiliary search (deliberately not shared with the conversation-loop
// adapter, which owns its own wire types).
type nativeAnthropicRequest struct {
	Model     string                   `json:"model"`
	MaxTokens int                      `json:"max_tokens"`
	Messages  []nativeAnthropicMessage `json:"messages"`
	Tools     []nativeAnthropicTool    `json:"tools"`
}

type nativeAnthropicMessage struct {
	Role    string                     `json:"role"`
	Content []nativeAnthropicTextBlock `json:"content"`
}

type nativeAnthropicTextBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type nativeAnthropicTool struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	MaxUses int    `json:"max_uses,omitempty"`
}

type nativeAnthropicResponse struct {
	Content []nativeAnthropicContentBlock `json:"content"`
}

type nativeAnthropicContentBlock struct {
	Type      string                        `json:"type"`
	Text      string                        `json:"text"`
	Citations []nativeAnthropicCitation     `json:"citations"`
	Content   []nativeAnthropicSearchResult `json:"content"`
}

type nativeAnthropicCitation struct {
	URL       string `json:"url"`
	CitedText string `json:"cited_text"`
}

type nativeAnthropicSearchResult struct {
	Type    string `json:"type"`
	URL     string `json:"url"`
	Title   string `json:"title"`
	PageAge string `json:"page_age"`
}
