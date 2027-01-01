package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/buildinfo"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

type providerExecutionContext struct {
	ProviderName   string
	Provider       config.Provider
	Adapter        adapter.ProtocolAdapter
	Model          string
	RequestedModel string
	ModelMapped    bool
}

func rawChatProviderHeaders(session *ChatSession) map[string]string {
	if session == nil {
		return nil
	}
	var globalHeaders map[string]string
	if session.Config != nil {
		globalHeaders = session.Config.Providers.Headers
	}
	return config.EffectiveProviderHeaders(globalHeaders, session.Provider.Headers)
}

func effectiveChatProviderHeaders(session *ChatSession) map[string]string {
	merged := rawChatProviderHeaders(session)
	if len(merged) == 0 {
		return merged
	}
	// Resolve header value templates ({session_id}, {project_id}, ...) at the
	// single chokepoint shared by every chat request path.
	return config.ResolveHeaderTemplates(merged, headerTemplateContext(session))
}

// headerTemplateContext builds the template resolution context from the
// current session state. Values are trimmed; missing values resolve to "".
func headerTemplateContext(session *ChatSession) config.HeaderTemplateContext {
	ctx := config.HeaderTemplateContext{
		Provider: strings.TrimSpace(session.ProviderName),
		Model:    strings.TrimSpace(session.Model),
		Client:   buildinfo.Originator(),
		UserID:   strings.TrimSpace(session.SessionUserID),
	}
	withChatRuntimeSessionRead(session, func(runtimeSession *runtimechat.Session) {
		ctx.SessionID = strings.TrimSpace(runtimeSession.ID)
		if parent, ok := runtimeSession.GetContext(agentcontrol.SessionContextParentSessionID); ok {
			ctx.ParentSessionID = strings.TrimSpace(fmt.Sprintf("%v", parent))
		}
	})
	ctx.ProjectID = headerTemplateProjectID()
	return ctx
}

// headerTemplateProjectID derives a stable project identity from the current
// working directory. It mirrors opencode's x-opencode-project: a stable hash
// of the workspace so the gateway can route and cache per project without
// receiving the raw filesystem path.
func headerTemplateProjectID() string {
	cwd, err := os.Getwd()
	if err != nil || strings.TrimSpace(cwd) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(cwd)))
	return hex.EncodeToString(sum[:8])
}

func resolveProviderExecutionContext(cfg *config.Config, providerFlag, modelFlag string) (*providerExecutionContext, map[string]interface{}, error) {
	return resolveProviderContextWithModel(cfg, providerFlag, modelFlag, false)
}

// Diagnostics use the same preference chain as headless chat/exec. Pass the
// original alias, not its expansion, to child commands.
func resolveDiagnosticTarget(cfg *config.Config, providerFlag, modelFlag string) (*providerExecutionContext, map[string]interface{}, error) {
	opts := &chatCommandOptions{ProviderFlag: providerFlag, ModelFlag: modelFlag, Headless: true, NoInteractive: true}
	name, source := resolveChatProviderChoice(cfg, opts, nil)
	provider, details, err := resolveProviderContextAllowMissingModel(cfg, name)
	if err != nil {
		return nil, details, err
	}
	model, modelSource := resolveChatModelChoice(cfg, provider.Provider, source, opts, nil)
	target, details, err := resolveProviderExecutionContext(cfg, name, model)
	details["provider_source"], details["model_source"] = source, modelSource
	return target, details, err
}

// resolveProviderContextAllowMissingModel is the chat-bootstrap variant of
// resolveProviderExecutionContext: the provider must exist and be enabled,
// but an absent model is tolerated. The chat path resolves the model from
// flags / restored session / workspace preferences right after this call and
// re-resolves the context with the final model, so failing here on a missing
// default_model would abort startup even when a usable model choice exists.
func resolveProviderContextAllowMissingModel(cfg *config.Config, providerFlag string) (*providerExecutionContext, map[string]interface{}, error) {
	return resolveProviderContextWithModel(cfg, providerFlag, "", true)
}

func resolveProviderContextWithModel(cfg *config.Config, providerFlag, modelFlag string, allowMissingModel bool) (*providerExecutionContext, map[string]interface{}, error) {
	details := map[string]interface{}{}
	if cfg == nil {
		return nil, details, fmt.Errorf("config is nil")
	}

	providerName := providerFlag
	if providerName == "" {
		providerName = cfg.Providers.DefaultProvider
	}
	if providerName == "" {
		names := listEnabledProviderNames(cfg)
		details["available_providers"] = names
		hint := ""
		if len(names) > 0 {
			hint = " (available: " + strings.Join(names, ", ") + ")"
		}
		return nil, details, fmt.Errorf("no provider specified and no default provider configured; use --provider or login --set-default%s", hint)
	}
	details["provider"] = providerName

	provider, ok := cfg.Providers.Items[providerName]
	if !ok {
		if available := listEnabledProviderNames(cfg); len(available) > 0 {
			details["available_providers"] = available
		}
		return nil, details, fmt.Errorf("provider '%s' not found", providerName)
	}
	if !provider.Enabled {
		return nil, details, fmt.Errorf("provider '%s' is disabled", providerName)
	}
	provider.Headers = config.EffectiveProviderHeaders(cfg.Providers.Headers, provider.Headers)

	modelName := modelFlag
	if modelName == "" {
		modelName = provider.DefaultModel
	}
	if modelName == "" && !allowMissingModel {
		return nil, details, fmt.Errorf("no model specified and no default model configured for provider '%s'; use --model", providerName)
	}
	requestedModel := modelName
	mappedModel := config.ApplyModelMapping(&provider, modelName)
	if strings.Contains(requestedModel, "*") || strings.Contains(mappedModel, "*") {
		return nil, details, fmt.Errorf("provider '%s' 需要具体的模型 id，不能使用通配符 *", providerName)
	}
	details["requested_model"] = requestedModel
	details["model"] = mappedModel
	if mappedModel != requestedModel {
		details["mapped_model"] = mappedModel
	}

	return &providerExecutionContext{
		ProviderName:   providerName,
		Provider:       provider,
		Adapter:        adapter.GetAdapterOrDefault(provider.GetProtocol()),
		Model:          mappedModel,
		RequestedModel: requestedModel,
		ModelMapped:    mappedModel != requestedModel,
	}, details, nil
}

func listEnabledProviderNames(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	names := make([]string, 0, len(cfg.Providers.Items))
	for name, provider := range cfg.Providers.Items {
		if provider.Enabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func resolveEnabledProviderNameByProtocol(cfg *config.Config, protocol string, preferred ...string) (string, bool) {
	if cfg == nil {
		return "", false
	}
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if protocol == "" {
		return "", false
	}

	for _, candidate := range preferred {
		if name, ok := canonicalEnabledProviderName(cfg, candidate); ok {
			provider := cfg.Providers.Items[name]
			if strings.EqualFold(provider.GetProtocol(), protocol) {
				return name, true
			}
		}
	}

	if name, ok := canonicalEnabledProviderName(cfg, cfg.Providers.DefaultProvider); ok {
		provider := cfg.Providers.Items[name]
		if strings.EqualFold(provider.GetProtocol(), protocol) {
			return name, true
		}
	}

	matches := make([]string, 0, len(cfg.Providers.Items))
	for name, provider := range cfg.Providers.Items {
		if provider.Enabled && strings.EqualFold(provider.GetProtocol(), protocol) {
			matches = append(matches, name)
		}
	}
	sort.Strings(matches)
	if len(matches) == 1 {
		return matches[0], true
	}
	return "", false
}

func canonicalEnabledProviderName(cfg *config.Config, providerName string) (string, bool) {
	if cfg == nil {
		return "", false
	}
	providerName = strings.TrimSpace(providerName)
	if providerName == "" {
		return "", false
	}
	if provider, ok := cfg.Providers.Items[providerName]; ok && provider.Enabled {
		return providerName, true
	}
	for name, provider := range cfg.Providers.Items {
		if provider.Enabled && strings.EqualFold(name, providerName) {
			return name, true
		}
	}
	return "", false
}
