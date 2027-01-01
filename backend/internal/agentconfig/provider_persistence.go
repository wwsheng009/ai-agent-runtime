package agentconfig

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"gopkg.in/yaml.v3"
)

// ProviderConfigUpdate describes a partial update to providers.items.<name>.
// Nil fields are not touched, allowing callers to preserve unrelated provider keys.
type ProviderConfigUpdate struct {
	SessionTitle                 *SessionTitleConfig
	Privacy                      *privacy.ProviderConfig
	Name                         string
	SetDefaultProvider           bool
	Enabled                      *bool
	Protocol                     *string
	CompatibilityProfile         *string
	CodexIdentityMode            *string
	CodexRemoteCompaction        *string
	CodexSupportsWebsockets      *bool
	ClearCodexSupportsWebsockets bool
	CodexWebsocket               *CodexWebSocketConfig
	BaseURL                      *string
	APIPath                      *string
	ForwardURL                   *string
	APIKey                       *string
	APIKeyRef                    *string
	AuthMode                     *string
	AuthRef                      *string
	// APIKeys writes the api_keys pool. Nil leaves the pool untouched;
	// a non-nil empty slice removes it.
	APIKeys *[]string
	// Proxy writes the provider-level proxy override (providers.items.<name>.proxy).
	// Nil leaves the proxy node untouched.
	Proxy *ProxyConfig
	// ClearProxy removes the provider-level proxy node entirely.
	ClearProxy bool
	// Headers writes the provider-level request headers
	// (providers.items.<name>.headers). Nil leaves headers untouched; a
	// non-nil empty map removes the headers node. Header values may contain
	// {session_id}-style template placeholders, resolved at request time.
	Headers           *map[string]string
	ModelsPath        *string
	ModelsVerifiedAt  *string
	SupportedModels   *[]string
	DefaultModel      *string
	SupportTypes      *[]string
	MaxTokensLimit    *int
	ModelCapabilities *map[string]ModelCapabilitySpec

	// Site / account snapshot fields.
	SiteType           *string
	SiteTypeConfidence *string
	SiteTypeDetectedAt *string
	SiteTypeScores     *map[string]int
	AccountAuthRef     *string
	// Account is written when non-nil. Use ClearAccount to remove the account node.
	Account      *ProviderAccountSnapshot
	ClearAccount bool
}

// UpdateProviderConfig updates one provider node without rewriting unrelated config sections.
//
// 整份「读-改-写」在 config_file_write.go 的写事务内完成：与 routing / chat /
// theme / provider 管理写入共用同一把配置文件写锁（§3.4 M11 / §12 R4）。
func UpdateProviderConfig(configPath string, update ProviderConfigUpdate) (*Provider, error) {
	configPath = strings.TrimSpace(configPath)
	if configPath == "" {
		return nil, fmt.Errorf("config path is required")
	}
	update.Name = strings.TrimSpace(update.Name)
	if update.Name == "" {
		return nil, fmt.Errorf("provider name is required")
	}
	if update.ModelCapabilities != nil {
		if err := validateAutoCompactModes(update.Name, *update.ModelCapabilities); err != nil {
			return nil, err
		}
	}
	// Layered configs: keep the edit in the layer that owns this provider so a
	// project-level file cannot silently pin a user-level value (design §7).
	configPath = routeConfigWritePath(configPath, providerUpdateWriteKeys(update.Name, update)...)

	var updated *Provider
	err := updateConfigFileDocument(configPath, configDocumentWriteOptions{createStarterWhenMissing: true}, func(_ *yaml.Node, root *yaml.Node) error {
		providersNode := ensureChildMapping(root, "providers")
		itemsNode := ensureChildMapping(providersNode, "items")
		providersNode.Style = 0
		itemsNode.Style = 0
		providerNode := mappingValue(itemsNode, update.Name)
		if providerNode == nil || providerNode.Kind != yaml.MappingNode {
			providerNode = &yaml.Node{Kind: yaml.MappingNode}
			upsertYAMLMappingValue(itemsNode, update.Name, providerNode)
		}
		providerNode.Style = 0
		var previous Provider
		if err := decodeYAMLNode(providerNode, &previous); err != nil {
			return err
		}
		previous.MigrateCompactSessions()
		if update.ModelCapabilities == nil {
			for model, card := range previous.ModelCapabilities {
				if card.CompactSessionMigrated {
					cards := mappingValue(providerNode, "model_capabilities")
					upsertYAMLMappingValue(mappingValue(cards, model), "compact_session_strategy", stringYAMLNode(card.CompactSessionStrategy))
				}
			}
		}

		if err := applyProviderConfigYAMLUpdate(providerNode, update); err != nil {
			return err
		}
		if update.SetDefaultProvider {
			upsertYAMLMappingValue(providersNode, "default_provider", stringYAMLNode(update.Name))
		}

		// 解码放回写前：变更无效时直接失败，不落盘（旧实现先落盘再解码）。
		decoded := &Provider{}
		if err := decodeYAMLNode(providerNode, decoded); err != nil {
			return fmt.Errorf("decode updated provider %s: %w", update.Name, err)
		}
		var globalHeaders map[string]string
		if mode := decoded.Codex.IdentityMode; mode == "full" || mode == "headers" {
			if err := decodeYAMLNode(mappingValue(providersNode, "headers"), &globalHeaders); err != nil {
				return fmt.Errorf("decode providers.headers: %w", err)
			}
		}
		if err := decoded.Codex.Validate(decoded.GetProtocol(), globalHeaders, decoded.Headers); err != nil {
			return fmt.Errorf("providers.items.%s: %w", update.Name, err)
		}
		if err := decoded.validateCompactSessions(update.Name); err != nil {
			return err
		}
		if decoded.GetProtocol() == "codex" && decoded.CompactSessionVersion == 0 {
			decoded.CompactSessionVersion = CompactSessionVersion
			upsertYAMLMappingValue(providerNode, "compact_session_version", intYAMLNode(CompactSessionVersion))
		}
		updated = decoded
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func applyProviderConfigYAMLUpdate(node *yaml.Node, update ProviderConfigUpdate) error {
	if cfg := update.SessionTitle; cfg != nil {
		title := ensureChildMapping(node, "session_title")
		if cfg.Enabled != nil {
			upsertYAMLMappingValue(title, "enabled", boolYAMLNode(*cfg.Enabled))
		}
		if model := strings.TrimSpace(cfg.Model); model != "" {
			var encoded yaml.Node
			if err := encoded.Encode(model); err != nil {
				return err
			}
			upsertYAMLMappingValue(title, "model", &encoded)
		} else {
			removeYAMLMappingValue(title, "model")
		}
	}
	if cfg := update.Privacy; cfg != nil {
		if err := cfg.Validate(); err != nil {
			return err
		}
		normalized := cfg.Clone()
		if normalized.InheritsGlobalRules() {
			normalized.Rules = nil
		}
		if normalized.InheritRules == nil && len(normalized.Rules) == 0 {
			removeYAMLMappingValue(node, "privacy")
		} else {
			var encoded yaml.Node
			if err := encoded.Encode(normalized); err != nil {
				return err
			}
			upsertYAMLMappingValue(node, "privacy", &encoded)
		}
	}
	if update.CodexRemoteCompaction != nil || update.CodexSupportsWebsockets != nil || update.ClearCodexSupportsWebsockets || update.CodexWebsocket != nil {
		codex := ensureChildMapping(node, "codex")
		upsertOptionalStringYAMLValue(codex, "remote_compaction", update.CodexRemoteCompaction)
		if update.ClearCodexSupportsWebsockets {
			removeYAMLMappingValue(codex, "supports_websockets")
		} else if supports := update.CodexSupportsWebsockets; supports != nil {
			upsertYAMLMappingValue(codex, "supports_websockets", boolYAMLNode(*supports))
		}
		if settings := update.CodexWebsocket; settings != nil {
			if *settings == (CodexWebSocketConfig{}) {
				removeYAMLMappingValue(codex, "websocket")
			} else {
				var encoded yaml.Node
				if err := encoded.Encode(settings); err != nil {
					return err
				}
				upsertYAMLMappingValue(codex, "websocket", &encoded)
			}
		}
		if len(codex.Content) == 0 {
			removeYAMLMappingValue(node, "codex")
		}
	}
	if mode := update.CodexIdentityMode; mode != nil {
		if *mode == "" {
			if codex := mappingValue(node, "codex"); codex != nil {
				removeYAMLMappingValue(codex, "identity_mode")
				if len(codex.Content) == 0 {
					removeYAMLMappingValue(node, "codex")
				}
			}
		} else {
			upsertYAMLMappingValue(ensureChildMapping(node, "codex"), "identity_mode", stringYAMLNode(*mode))
		}
	}
	if update.Enabled != nil {
		upsertYAMLMappingValue(node, "enabled", boolYAMLNode(*update.Enabled))
	}
	upsertRequiredStringYAMLValue(node, "protocol", update.Protocol)
	if update.CompatibilityProfile != nil {
		profile := strings.TrimSpace(*update.CompatibilityProfile)
		if profile == "" {
			removeYAMLMappingValue(node, "compatibility")
		} else {
			compatibility := ensureChildMapping(node, "compatibility")
			upsertYAMLMappingValue(compatibility, "profile", stringYAMLNode(profile))
		}
	}
	upsertRequiredStringYAMLValue(node, "base_url", update.BaseURL)
	upsertOptionalStringYAMLValue(node, "api_path", update.APIPath)
	upsertOptionalStringYAMLValue(node, "forward_url", update.ForwardURL)
	upsertRequiredStringYAMLValue(node, "default_model", update.DefaultModel)
	upsertOptionalStringYAMLValue(node, "api_key", update.APIKey)
	upsertOptionalStringYAMLValue(node, "api_key_ref", update.APIKeyRef)
	upsertOptionalStringYAMLValue(node, "auth_mode", update.AuthMode)
	upsertOptionalStringYAMLValue(node, "auth_ref", update.AuthRef)
	if update.APIKeys != nil {
		if len(*update.APIKeys) == 0 {
			removeYAMLMappingValue(node, "api_keys")
		} else {
			upsertYAMLMappingValue(node, "api_keys", stringSliceYAMLNode(*update.APIKeys))
		}
	}
	if update.ClearProxy {
		removeYAMLMappingValue(node, "proxy")
	} else if update.Proxy != nil {
		upsertYAMLMappingValue(node, "proxy", providerProxyYAMLNode(*update.Proxy))
	}
	if update.Headers != nil {
		if len(*update.Headers) == 0 {
			removeYAMLMappingValue(node, "headers")
		} else {
			upsertYAMLMappingValue(node, "headers", stringMapYAMLNode(*update.Headers))
		}
	}
	upsertOptionalStringYAMLValue(node, "models_path", update.ModelsPath)
	upsertOptionalStringYAMLValue(node, "models_verified_at", update.ModelsVerifiedAt)
	if update.SupportedModels != nil {
		upsertYAMLMappingValue(node, "supported_models", stringSliceYAMLNode(*update.SupportedModels))
	}
	if update.SupportTypes != nil {
		if len(*update.SupportTypes) == 0 {
			removeYAMLMappingValue(node, "support_types")
		} else {
			upsertYAMLMappingValue(node, "support_types", stringSliceYAMLNode(*update.SupportTypes))
		}
	}
	if update.MaxTokensLimit != nil {
		if *update.MaxTokensLimit <= 0 {
			removeYAMLMappingValue(node, "max_tokens_limit")
		} else {
			upsertYAMLMappingValue(node, "max_tokens_limit", intYAMLNode(*update.MaxTokensLimit))
		}
	}
	if update.ModelCapabilities != nil {
		if len(*update.ModelCapabilities) == 0 {
			removeYAMLMappingValue(node, "model_capabilities")
		} else {
			upsertYAMLMappingValue(node, "model_capabilities", modelCapabilitiesYAMLNode(*update.ModelCapabilities))
		}
	}
	upsertOptionalStringYAMLValue(node, "site_type", update.SiteType)
	upsertOptionalStringYAMLValue(node, "site_type_confidence", update.SiteTypeConfidence)
	upsertOptionalStringYAMLValue(node, "site_type_detected_at", update.SiteTypeDetectedAt)
	if update.SiteTypeScores != nil {
		if len(*update.SiteTypeScores) == 0 {
			removeYAMLMappingValue(node, "site_type_scores")
		} else {
			upsertYAMLMappingValue(node, "site_type_scores", intMapYAMLNode(*update.SiteTypeScores))
		}
	}
	upsertOptionalStringYAMLValue(node, "account_auth_ref", update.AccountAuthRef)
	if update.ClearAccount {
		removeYAMLMappingValue(node, "account")
	} else if update.Account != nil {
		upsertYAMLMappingValue(node, "account", providerAccountSnapshotYAMLNode(*update.Account))
	}
	return nil
}

// UpdateGlobalPrivacy keeps provider fragments and unrelated YAML intact.
func UpdateGlobalPrivacy(path string, cfg privacy.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	path = routeConfigWritePath(path, "providers.privacy")
	return updateConfigFileDocument(path, configDocumentWriteOptions{createStarterWhenMissing: true}, func(_ *yaml.Node, root *yaml.Node) error {
		var node yaml.Node
		if err := node.Encode(cfg); err != nil {
			return err
		}
		upsertYAMLMappingValue(ensureChildMapping(root, "providers"), "privacy", &node)
		return nil
	})
}

// providerProxyYAMLNode builds a providers.items.<name>.proxy YAML node.
// Enabled is always written explicitly so that a disabled proxy (e.g. after
// --disable) overrides a previously enabled one and the global providers.proxy.
func providerProxyYAMLNode(proxy ProxyConfig) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	upsertNonZeroStringYAMLValue(node, "http", proxy.HTTP)
	upsertNonZeroStringYAMLValue(node, "https", proxy.HTTPS)
	upsertNonZeroStringYAMLValue(node, "no_proxy", proxy.NoProxy)
	upsertYAMLMappingValue(node, "enabled", boolYAMLNode(proxy.Enabled))
	return node
}

func providerAccountSnapshotYAMLNode(snapshot ProviderAccountSnapshot) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	upsertNonZeroStringYAMLValue(node, "source", snapshot.Source)
	upsertNonZeroStringYAMLValue(node, "mode", snapshot.Mode)
	upsertNonZeroStringYAMLValue(node, "currency", snapshot.Currency)
	upsertOptionalFloatYAMLValue(node, "wallet_balance", snapshot.WalletBalance)
	if snapshot.IsAvailable != nil {
		upsertYAMLMappingValue(node, "is_available", boolYAMLNode(*snapshot.IsAvailable))
	}
	if len(snapshot.BalanceDetails) > 0 {
		upsertYAMLMappingValue(node, "balance_details", providerBalanceDetailsYAMLNode(snapshot.BalanceDetails))
	}
	upsertOptionalFloatYAMLValue(node, "quota_balance", snapshot.QuotaBalance)
	upsertOptionalFloatYAMLValue(node, "quota_remaining", snapshot.QuotaRemaining)
	upsertOptionalFloatYAMLValue(node, "quota_used", snapshot.QuotaUsed)
	upsertOptionalFloatYAMLValue(node, "quota_limit", snapshot.QuotaLimit)
	upsertNonZeroStringYAMLValue(node, "quota_display_type", snapshot.QuotaDisplayType)
	upsertNonZeroStringYAMLValue(node, "quota_display_unit", snapshot.QuotaDisplayUnit)
	upsertOptionalFloatYAMLValue(node, "quota_display_scale", snapshot.QuotaDisplayScale)
	upsertNonZeroStringYAMLValue(node, "plan_name", snapshot.PlanName)
	upsertNonZeroStringYAMLValue(node, "external_user_id", snapshot.ExternalUserID)
	upsertNonZeroStringYAMLValue(node, "external_username_masked", snapshot.ExternalUsernameMasked)
	if len(snapshot.Subscriptions) > 0 {
		upsertYAMLMappingValue(node, "subscriptions", providerAccountSubscriptionsYAMLNode(snapshot.Subscriptions))
	}
	if snapshot.Usage != nil {
		upsertYAMLMappingValue(node, "usage", providerAccountUsageYAMLNode(*snapshot.Usage))
	}
	upsertNonZeroStringYAMLValue(node, "fetched_at", snapshot.FetchedAt)
	if snapshot.Partial {
		upsertYAMLMappingValue(node, "partial", boolYAMLNode(true))
	}
	upsertNonZeroStringYAMLValue(node, "last_error", snapshot.LastError)
	return node
}

func providerBalanceDetailsYAMLNode(items []ProviderBalanceDetail) *yaml.Node {
	node := &yaml.Node{Kind: yaml.SequenceNode}
	for _, item := range items {
		entry := &yaml.Node{Kind: yaml.MappingNode}
		upsertNonZeroStringYAMLValue(entry, "currency", item.Currency)
		upsertYAMLMappingValue(entry, "total_balance", floatYAMLNode(item.TotalBalance))
		upsertYAMLMappingValue(entry, "granted_balance", floatYAMLNode(item.GrantedBalance))
		upsertYAMLMappingValue(entry, "topped_up_balance", floatYAMLNode(item.ToppedUpBalance))
		node.Content = append(node.Content, entry)
	}
	return node
}

func providerAccountSubscriptionsYAMLNode(items []ProviderAccountSubscription) *yaml.Node {
	node := &yaml.Node{Kind: yaml.SequenceNode}
	for _, item := range items {
		entry := &yaml.Node{Kind: yaml.MappingNode}
		upsertNonZeroStringYAMLValue(entry, "name", item.Name)
		upsertNonZeroStringYAMLValue(entry, "status", item.Status)
		upsertOptionalFloatYAMLValue(entry, "remaining", item.Remaining)
		upsertNonZeroStringYAMLValue(entry, "period_end", item.PeriodEnd)
		node.Content = append(node.Content, entry)
	}
	return node
}

func providerAccountUsageYAMLNode(usage ProviderAccountUsage) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	upsertOptionalInt64YAMLValue(node, "total_requests", usage.TotalRequests)
	upsertOptionalFloatYAMLValue(node, "total_cost", usage.TotalCost)
	upsertOptionalInt64YAMLValue(node, "today_requests", usage.TodayRequests)
	upsertOptionalFloatYAMLValue(node, "today_cost", usage.TodayCost)
	return node
}

func upsertOptionalFloatYAMLValue(node *yaml.Node, key string, value *float64) {
	if value == nil {
		return
	}
	upsertYAMLMappingValue(node, key, floatYAMLNode(*value))
}

func upsertOptionalInt64YAMLValue(node *yaml.Node, key string, value *int64) {
	if value == nil {
		return
	}
	upsertYAMLMappingValue(node, key, intYAMLNode(int(*value)))
}

func ensureChildMapping(parent *yaml.Node, key string) *yaml.Node {
	child := mappingValue(parent, key)
	if child == nil || child.Kind != yaml.MappingNode {
		child = &yaml.Node{Kind: yaml.MappingNode}
		upsertYAMLMappingValue(parent, key, child)
	}
	child.Style = 0
	return child
}

func upsertRequiredStringYAMLValue(node *yaml.Node, key string, value *string) {
	if value == nil {
		return
	}
	upsertYAMLMappingValue(node, key, stringYAMLNode(strings.TrimSpace(*value)))
}

func upsertOptionalStringYAMLValue(node *yaml.Node, key string, value *string) {
	if value == nil {
		return
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		removeYAMLMappingValue(node, key)
		return
	}
	upsertYAMLMappingValue(node, key, stringYAMLNode(trimmed))
}

func removeYAMLMappingValue(root *yaml.Node, key string) {
	if root == nil || root.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Kind == yaml.ScalarNode && root.Content[i].Value == key {
			root.Content = append(root.Content[:i], root.Content[i+2:]...)
			return
		}
	}
}

func stringYAMLNode(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func boolYAMLNode(value bool) *yaml.Node {
	if value {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"}
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "false"}
}

func stringSliceYAMLNode(values []string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.SequenceNode}
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		node.Content = append(node.Content, stringYAMLNode(value))
	}
	return node
}

func intYAMLNode(value int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(value)}
}

func floatYAMLNode(value float64) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(value, 'f', -1, 64)}
}

func intMapYAMLNode(values map[string]int) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	keys := make([]string, 0, len(values))
	normalized := make(map[string]int, len(values))
	for key, value := range values {
		trimmed := strings.TrimSpace(key)
		if trimmed != "" && value >= 0 {
			if _, exists := normalized[trimmed]; !exists {
				keys = append(keys, trimmed)
			}
			normalized[trimmed] = value
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		node.Content = append(node.Content, stringYAMLNode(key), intYAMLNode(normalized[key]))
	}
	return node
}

// stringMapYAMLNode builds a providers.items.<name>.headers mapping node with
// sorted, non-empty keys. Header names keep their original casing.
func stringMapYAMLNode(values map[string]string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	keys := make([]string, 0, len(values))
	normalized := make(map[string]string, len(values))
	for key, value := range values {
		trimmedKey := strings.TrimSpace(key)
		if trimmedKey == "" {
			continue
		}
		if _, exists := normalized[trimmedKey]; !exists {
			keys = append(keys, trimmedKey)
		}
		normalized[trimmedKey] = value
	}
	sort.Strings(keys)
	for _, key := range keys {
		node.Content = append(node.Content, stringYAMLNode(key), stringYAMLNode(normalized[key]))
	}
	return node
}

func modelCapabilitiesYAMLNode(capabilities map[string]ModelCapabilitySpec) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	keys := make([]string, 0, len(capabilities))
	normalized := make(map[string]ModelCapabilitySpec, len(capabilities))
	for key, spec := range capabilities {
		trimmed := strings.TrimSpace(key)
		if trimmed != "" && !modelCapabilitySpecIsEmpty(spec) {
			if _, exists := normalized[trimmed]; !exists {
				keys = append(keys, trimmed)
			}
			normalized[trimmed] = spec
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		node.Content = append(node.Content, stringYAMLNode(key), modelCapabilitySpecYAMLNode(normalized[key]))
	}
	return node
}

func modelCapabilitySpecYAMLNode(spec ModelCapabilitySpec) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	if len(spec.InputModalities) > 0 {
		upsertYAMLMappingValue(node, "input_modalities", stringSliceYAMLNode(spec.InputModalities))
	}
	if spec.NativeTools.ImageGeneration || spec.NativeTools.ImagesGenerationsAPI || spec.NativeTools.WebSearch != nil {
		tools := &yaml.Node{Kind: yaml.MappingNode}
		if spec.NativeTools.ImageGeneration {
			upsertYAMLMappingValue(tools, "image_generation", boolYAMLNode(true))
		}
		if spec.NativeTools.ImagesGenerationsAPI {
			upsertYAMLMappingValue(tools, "images_generations_api", boolYAMLNode(true))
		}
		if spec.NativeTools.WebSearch != nil {
			webSearch := &yaml.Node{Kind: yaml.MappingNode}
			upsertYAMLMappingValue(webSearch, "supported", boolYAMLNode(spec.NativeTools.WebSearch.Supported))
			if enabled := spec.NativeTools.WebSearch.Enabled; enabled != nil {
				upsertYAMLMappingValue(webSearch, "enabled", boolYAMLNode(*enabled))
			}
			upsertNonZeroStringYAMLValue(webSearch, "tool_type", spec.NativeTools.WebSearch.ToolType)
			upsertNonZeroStringYAMLValue(webSearch, "protocol", spec.NativeTools.WebSearch.Protocol)
			upsertYAMLMappingValue(tools, "web_search", webSearch)
		}
		upsertYAMLMappingValue(node, "native_tools", tools)
	}
	if spec.ReasoningModel {
		upsertYAMLMappingValue(node, "reasoning_model", boolYAMLNode(true))
	}
	if spec.ReplayReasoningContent != nil {
		upsertYAMLMappingValue(node, "replay_reasoning_content", boolYAMLNode(*spec.ReplayReasoningContent))
	}
	upsertNonZeroStringYAMLValue(node, "user_agent_mode", spec.UserAgentMode)
	upsertNonZeroStringYAMLValue(node, "user_agent", spec.UserAgent)
	upsertNonZeroStringYAMLValue(node, "codex_version", spec.CodexVersion)
	if spec.PrivacyEnabled != nil {
		upsertYAMLMappingValue(node, "privacy_enabled", boolYAMLNode(*spec.PrivacyEnabled))
	}
	if spec.PreferWebsockets != nil {
		upsertYAMLMappingValue(node, "prefer_websockets", boolYAMLNode(*spec.PreferWebsockets))
	}
	if spec.UseResponsesLite != nil {
		upsertYAMLMappingValue(node, "use_responses_lite", boolYAMLNode(*spec.UseResponsesLite))
	}
	if !InlineReasoningConfigIsEmpty(spec.InlineReasoning) {
		inlineNode := &yaml.Node{Kind: yaml.MappingNode}
		if mode := strings.ToLower(strings.TrimSpace(spec.InlineReasoning.Mode)); mode != "" {
			upsertYAMLMappingValue(inlineNode, "mode", stringYAMLNode(mode))
		}
		if tags := normalizeInlineReasoningTagList(spec.InlineReasoning.Tags); len(tags) > 0 {
			upsertYAMLMappingValue(inlineNode, "tags", stringSliceYAMLNode(tags))
		}
		if answerTags := normalizeInlineReasoningTagList(spec.InlineReasoning.AnswerTags); len(answerTags) > 0 {
			upsertYAMLMappingValue(inlineNode, "answer_tags", stringSliceYAMLNode(answerTags))
		}
		if unclosed := strings.ToLower(strings.TrimSpace(spec.InlineReasoning.UnclosedPolicy)); unclosed != "" {
			upsertYAMLMappingValue(inlineNode, "unclosed_policy", stringYAMLNode(unclosed))
		}
		if len(inlineNode.Content) > 0 {
			upsertYAMLMappingValue(node, "inline_reasoning", inlineNode)
		}
	}
	if len(spec.ReasoningEfforts) > 0 {
		upsertYAMLMappingValue(node, "reasoning_efforts", stringSliceYAMLNode(spec.ReasoningEfforts))
	}
	if len(spec.ReasoningEffortBudgets) > 0 {
		upsertYAMLMappingValue(node, "reasoning_effort_budgets", intMapYAMLNode(spec.ReasoningEffortBudgets))
	}
	upsertNonZeroStringYAMLValue(node, "default_reasoning_effort", spec.DefaultReasoningEffort)
	upsertNonZeroIntYAMLValue(node, "max_context_tokens", spec.MaxContextTokens)
	upsertNonZeroIntYAMLValue(node, "max_tokens", spec.MaxTokens)
	if spec.AutoCompactRatio > 0 {
		upsertYAMLMappingValue(node, "auto_compact_ratio", floatYAMLNode(spec.AutoCompactRatio))
	}
	upsertNonZeroIntYAMLValue(node, "auto_compact_token_limit", spec.AutoCompactTokenLimit)
	upsertNonZeroIntYAMLValue(node, "auto_compact_round_limit", spec.AutoCompactRoundLimit)
	if spec.SessionPolicy != (SessionPolicy{}) {
		var policy yaml.Node
		if err := policy.Encode(spec.SessionPolicy); err != nil {
			panic(err) // Only typed integer and boolean leaves.
		}
		node.Content = append(node.Content, policy.Content...)
	}
	upsertNonZeroStringYAMLValue(node, "auto_compact_round_mode", spec.AutoCompactRoundMode)
	upsertNonZeroStringYAMLValue(node, "auto_compact_mode", strings.ToLower(strings.TrimSpace(spec.AutoCompactMode)))
	upsertNonZeroStringYAMLValue(node, "compact_session_strategy", strings.ToLower(strings.TrimSpace(spec.CompactSessionStrategy)))
	if strings.TrimSpace(spec.AutoCompactPrompt) != "" {
		upsertYAMLMappingValue(node, "auto_compact_prompt", stringYAMLNode(spec.AutoCompactPrompt))
	}
	if strings.TrimSpace(spec.AutoCompactResumePrompt) != "" {
		upsertYAMLMappingValue(node, "auto_compact_resume_prompt", stringYAMLNode(spec.AutoCompactResumePrompt))
	}
	if spec.SupportsRemoteCompact != nil {
		upsertYAMLMappingValue(node, "supports_remote_compact", boolYAMLNode(*spec.SupportsRemoteCompact))
	}
	upsertNonZeroStringYAMLValue(node, "compact_reasoning_effort", spec.CompactReasoningEffort)
	if spec.SupportsSearchTool != nil {
		upsertYAMLMappingValue(node, "supports_search_tool", boolYAMLNode(*spec.SupportsSearchTool))
	}
	upsertNonZeroStringYAMLValue(node, "web_search_tool_type", spec.WebSearchToolType)
	return node
}

func modelCapabilitySpecIsEmpty(spec ModelCapabilitySpec) bool {
	return len(spec.InputModalities) == 0 &&
		!spec.NativeTools.ImageGeneration &&
		!spec.NativeTools.ImagesGenerationsAPI &&
		spec.NativeTools.WebSearch == nil &&
		!spec.ReasoningModel &&
		spec.ReplayReasoningContent == nil &&
		!spec.HasUserAgentConfig() &&
		spec.PrivacyEnabled == nil &&
		spec.PreferWebsockets == nil &&
		spec.UseResponsesLite == nil &&
		InlineReasoningConfigIsEmpty(spec.InlineReasoning) &&
		len(spec.ReasoningEfforts) == 0 &&
		len(spec.ReasoningEffortBudgets) == 0 &&
		strings.TrimSpace(spec.DefaultReasoningEffort) == "" &&
		spec.MaxContextTokens == 0 &&
		spec.MaxTokens == 0 &&
		spec.AutoCompactRatio == 0 &&
		spec.AutoCompactTokenLimit == 0 &&
		spec.AutoCompactRoundLimit == 0 &&
		spec.SessionPolicy == (SessionPolicy{}) &&
		strings.TrimSpace(spec.AutoCompactRoundMode) == "" &&
		strings.TrimSpace(spec.AutoCompactMode) == "" &&
		strings.TrimSpace(spec.CompactSessionStrategy) == "" &&
		strings.TrimSpace(spec.AutoCompactPrompt) == "" &&
		strings.TrimSpace(spec.AutoCompactResumePrompt) == "" &&
		spec.SupportsRemoteCompact == nil &&
		strings.TrimSpace(spec.CompactReasoningEffort) == "" &&
		spec.SupportsSearchTool == nil &&
		strings.TrimSpace(spec.WebSearchToolType) == ""
}

func upsertNonZeroStringYAMLValue(node *yaml.Node, key, value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	upsertYAMLMappingValue(node, key, stringYAMLNode(strings.TrimSpace(value)))
}

func upsertNonZeroIntYAMLValue(node *yaml.Node, key string, value int) {
	if value <= 0 {
		return
	}
	upsertYAMLMappingValue(node, key, intYAMLNode(value))
}
