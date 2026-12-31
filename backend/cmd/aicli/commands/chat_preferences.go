package commands

import (
	"fmt"
	"os"
	"strings"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type chatPreferenceSource string

const (
	chatPreferenceSourceFlag        chatPreferenceSource = "flag"
	chatPreferenceSourceSession     chatPreferenceSource = "session"
	chatPreferenceSourceConfig      chatPreferenceSource = "config"
	chatPreferenceSourceInteractive chatPreferenceSource = "interactive"
	chatPreferenceSourceWorkspace   chatPreferenceSource = "workspace"
	chatPreferenceSourceDefault     chatPreferenceSource = "default"
)

// resolveWorkspaceChatPreferences loads the effective workspace-scoped chat
// preferences (decision D5): $HOME/.aicli/workspace/<hash>/chat-prefs.yaml.
// Preferences are inherited from ancestor directories (nearest wins per key),
// so a subdirectory automatically reuses its parent's provider/model/reasoning
// defaults and only needs its own file for the keys it overrides. It sits below
// the restored session context and above the global aicli.chat defaults so a
// workspace that already made an interactive choice stops re-prompting, while
// unconfigured workspaces fall back to the global defaults and then the
// interactive selectors. Load errors only warn — preference storage must never
// block startup.
func resolveWorkspaceChatPreferences(opts *chatCommandOptions, loaded *runtimechat.Session) *config.AICLIChatConfig {
	path := runtimeSessionWorkspacePath(loaded)
	if opts != nil {
		if path == "" {
			path = opts.workspacePath
		}
		if opts.workspacePrefs != nil && path == opts.workspacePath {
			return opts.workspacePrefs
		}
	}
	var prefs *config.AICLIChatConfig
	var err error
	if path != "" {
		prefs, err = config.LoadWorkspaceChatPreferencesForPath(path)
	} else {
		prefs, err = config.LoadWorkspaceChatPreferences()
	}
	if err != nil {
		warnChatPreference("读取 workspace 偏好失败: %v", err)
	}
	// Cache a miss as well: don't walk all ancestors (or warn) once per field.
	if prefs == nil {
		prefs = &config.AICLIChatConfig{}
	}
	if opts != nil {
		opts.workspacePath, opts.workspacePrefs = path, prefs
	}
	return prefs
}

func warnChatPreference(format string, args ...any) {
	message := "Warning: " + fmt.Sprintf(format, args...)
	if !NotifyChatDiagnostic(message) {
		fmt.Fprintln(os.Stderr, message)
	}
}

// modelBelongsToProvider checks whether a saved preference model is still
// offered by the provider: listed in its catalog, configured as its default,
// or covered by a model mapping. Providers without an explicit catalog accept
// any model (the upstream is authoritative at request time).
func modelBelongsToProvider(provider config.Provider, modelName string) bool {
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(provider.DefaultModel), modelName) {
		return true
	}
	for _, supported := range provider.SupportedModels {
		if strings.EqualFold(strings.TrimSpace(supported), modelName) {
			return true
		}
	}
	if provider.ModelMappings != nil {
		if _, ok := provider.ModelMappings[modelName]; ok {
			return true
		}
	}
	return len(provider.SupportedModels) == 0
}

func resolveChatProviderChoice(cfg *config.Config, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) (string, chatPreferenceSource) {
	if opts != nil && strings.TrimSpace(opts.ProviderFlag) != "" {
		return strings.TrimSpace(opts.ProviderFlag), chatPreferenceSourceFlag
	}
	if loadedRuntimeSession != nil {
		if storedProvider := runtimeSessionContextString(loadedRuntimeSession, chatRuntimeContextProviderName); storedProvider != "" {
			if cfg == nil {
				return storedProvider, chatPreferenceSourceSession
			}
			if canonicalProvider, ok := canonicalEnabledProviderName(cfg, storedProvider); ok {
				return canonicalProvider, chatPreferenceSourceSession
			}
			if storedProtocol := runtimeSessionContextString(loadedRuntimeSession, chatRuntimeContextProtocol); storedProtocol != "" {
				if providerName, ok := resolveEnabledProviderNameByProtocol(cfg, storedProtocol); ok {
					return providerName, chatPreferenceSourceSession
				}
			}
			// stored provider 已不在启用集合、也无法按 protocol 兜底时，
			// 不能把失效的名字直接返回——那会让 resolveProviderExecutionContext
			// 硬报 "provider not found" 并使整个 chat 启动失败。降级继续走
			// workspace -> config -> default 的偏好链（session 偏好只在其
			// 指向的 provider 仍可用时生效）。
		}
		if storedProtocol := runtimeSessionContextString(loadedRuntimeSession, chatRuntimeContextProtocol); storedProtocol != "" {
			if providerName, ok := resolveEnabledProviderNameByProtocol(cfg, storedProtocol); ok {
				return providerName, chatPreferenceSourceSession
			}
		}
	}

	// Workspace-scoped preference (D5): beats the global aicli.chat default but
	// is still validated against the enabled provider set.
	if preferred := strings.TrimSpace(resolveWorkspaceChatPreferences(opts, loadedRuntimeSession).DefaultProvider); preferred != "" {
		if cfg == nil || isEnabledProvider(cfg, preferred) {
			return preferred, chatPreferenceSourceWorkspace
		}
	}

	if cfg != nil && cfg.AICLI != nil && cfg.AICLI.Chat != nil {
		if preferred := strings.TrimSpace(cfg.AICLI.Chat.DefaultProvider); preferred != "" && isEnabledProvider(cfg, preferred) {
			return preferred, chatPreferenceSourceConfig
		}
	}

	if opts != nil && !opts.NoInteractive && !opts.Headless {
		if selected := selectProviderWithReader(cfg, chatOptionInputReader(opts)); selected != "" {
			return selected, chatPreferenceSourceInteractive
		}
	}

	if cfg != nil {
		if defaultProvider := strings.TrimSpace(cfg.Providers.DefaultProvider); defaultProvider != "" {
			return defaultProvider, chatPreferenceSourceDefault
		}
		// 启用某个服务商不代表用户同意将提示发往该目标。
	}
	return "", chatPreferenceSourceDefault
}

// providerSource 传入 provider 的解析来源：当 provider 是用户本轮交互式新选的
// （chatPreferenceSourceInteractive）时，持久化的 aicli.chat.default_model 多半
// 属于旧的 provider，不能用它短路 model 选择器——否则会出现“弹了 provider
// 选择器却不弹 model 选择器，还把旧 provider 的模型套在新 provider 上”。
func resolveChatModelChoice(cfg *config.Config, provider config.Provider, providerSource chatPreferenceSource, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) (string, chatPreferenceSource) {
	if opts != nil && strings.TrimSpace(opts.ModelFlag) != "" {
		return strings.TrimSpace(opts.ModelFlag), chatPreferenceSourceFlag
	}
	if loadedRuntimeSession != nil {
		if storedModel := runtimeSessionContextString(loadedRuntimeSession, chatRuntimeContextModel); storedModel != "" {
			return storedModel, chatPreferenceSourceSession
		}
	}

	// Workspace-scoped preference (D5): only short-circuits when the provider
	// was NOT freshly chosen interactively and the saved model still belongs to
	// the resolved provider — same guard the global aicli.chat default gets.
	if providerSource != chatPreferenceSourceInteractive {
		prefs := resolveWorkspaceChatPreferences(opts, loadedRuntimeSession)
		preferred := strings.TrimSpace(prefs.DefaultModel)
		if preferenceMatchesProvider(cfg, opts, loadedRuntimeSession, prefs.DefaultProvider) && modelBelongsToProvider(provider, preferred) {
			return preferred, chatPreferenceSourceWorkspace
		}
	}

	if cfg != nil && cfg.AICLI != nil && cfg.AICLI.Chat != nil && providerSource != chatPreferenceSourceInteractive {
		if preferred := strings.TrimSpace(cfg.AICLI.Chat.DefaultModel); preferred != "" &&
			preferenceMatchesProvider(cfg, opts, loadedRuntimeSession, cfg.AICLI.Chat.DefaultProvider) && modelBelongsToProvider(provider, preferred) {
			return preferred, chatPreferenceSourceConfig
		}
	}

	if opts != nil && !opts.NoInteractive && !opts.Headless {
		if selected := selectModelWithReader(provider, chatOptionInputReader(opts)); selected != "" {
			return selected, chatPreferenceSourceInteractive
		}
	}

	if defaultModel := strings.TrimSpace(provider.DefaultModel); defaultModel != "" {
		return defaultModel, chatPreferenceSourceDefault
	}
	return "", chatPreferenceSourceDefault
}

func preferenceMatchesProvider(cfg *config.Config, opts *chatCommandOptions, loaded *runtimechat.Session, saved string) bool {
	if opts == nil || (!opts.Headless && !opts.NoInteractive) || strings.TrimSpace(saved) == "" {
		return true
	}
	selected, _ := resolveChatProviderChoice(cfg, opts, loaded)
	return strings.EqualFold(strings.TrimSpace(saved), selected)
}

func resolveChatReasoningChoice(cfg *config.Config, provider config.Provider, modelName string, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) (string, string, chatPreferenceSource, string, error) {
	interactive := opts != nil && !opts.NoInteractive
	// headless 模式下 reasoning 选择器也不能阻塞：视为非交互。
	if opts != nil && opts.Headless {
		interactive = false
	}
	raw := ""
	source := chatPreferenceSourceDefault
	storedReasoning := runtimetypes.NormalizeReasoningEffort(runtimeSessionContextString(loadedRuntimeSession, chatRuntimeContextReasoningEffort))
	workspaceReasoning := strings.TrimSpace(resolveWorkspaceChatPreferences(opts, loadedRuntimeSession).ReasoningEffort)

	switch {
	case opts != nil && opts.ReasoningEffortChanged:
		raw = runtimetypes.NormalizeReasoningEffort(opts.ReasoningEffortFlag)
		source = chatPreferenceSourceFlag
	case storedReasoning != "":
		raw = storedReasoning
		source = chatPreferenceSourceSession
	case workspaceReasoning != "":
		// Workspace-scoped preference (D5).
		raw = runtimetypes.NormalizeReasoningEffort(workspaceReasoning)
		source = chatPreferenceSourceWorkspace
	case cfg != nil && cfg.AICLI != nil && cfg.AICLI.Chat != nil:
		raw = runtimetypes.NormalizeReasoningEffort(cfg.AICLI.Chat.ReasoningEffort)
		if raw != "" {
			source = chatPreferenceSourceConfig
		}
	}

	catalog := reasoningEffortCatalogForModel(provider, modelName)
	if raw == "" {
		if interactive && catalog.supported {
			selected := selectReasoningEffortWithReader("", catalog.options, chatOptionInputReader(opts))
			if selected != "" {
				return selected, selected, chatPreferenceSourceInteractive, "", nil
			}
		}
		return "", "", source, "", nil
	}

	reasoningEffort, warningMessage, err := resolveChatReasoningEffort(provider, modelName, raw, source == chatPreferenceSourceFlag)
	if err != nil {
		return "", raw, source, "", err
	}
	if warningMessage == "" {
		return reasoningEffort, raw, source, "", nil
	}

	if source == chatPreferenceSourceConfig && interactive && catalog.supported {
		selected := selectReasoningEffortWithReader(reasoningEffort, catalog.options, chatOptionInputReader(opts))
		return selected, selected, chatPreferenceSourceInteractive, "", nil
	}

	if source == chatPreferenceSourceConfig || source == chatPreferenceSourceDefault {
		return "", raw, source, warningMessage, nil
	}
	return reasoningEffort, raw, source, warningMessage, nil
}

// A restored session or another ACP client may have a different cwd.
func chatPreferenceWorkspacePath(session *ChatSession) string {
	if session != nil && strings.TrimSpace(session.WorkspaceAnchor) != "" {
		return strings.TrimSpace(session.WorkspaceAnchor)
	}
	return strings.TrimSpace(chatSessionRoutingWorkspacePath(session))
}

func saveChatPreferencesAt(path string, update config.AICLIChatPreferenceUpdate) error {
	if path != "" {
		return config.SaveWorkspaceChatPreferencesForPath(path, update)
	}
	return config.SaveWorkspaceChatPreferences(update)
}

func saveSessionChatPreferences(session *ChatSession, update config.AICLIChatPreferenceUpdate) error {
	return saveChatPreferencesAt(chatPreferenceWorkspacePath(session), update)
}

func persistChatPreferences(session *ChatSession) error {
	return saveSessionChatPreferences(session, config.AICLIChatPreferenceUpdate{
		DefaultProvider: stringValuePtr(session.ProviderName),
		DefaultModel:    stringValuePtr(session.Model),
		ReasoningEffort: stringValuePtr(runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort)),
	})
}

// Only called after a successful chat bootstrap. An explicit profile is sticky,
// but provider/model flags are one-shot and must not suppress unrelated picks.
func persistChatStartupPreferences(cfg *config.Config, opts *chatCommandOptions, loaded *runtimechat.Session, state *chatRuntimeState) {
	if cfg == nil || !opts.isNewChatRequest() || state == nil || loaded != nil {
		return
	}
	update := config.AICLIChatPreferenceUpdate{DefaultProfile: explicitChatProfilePreference(opts.ProfileFlag)}
	if !opts.NoInteractive && !opts.Headless {
		if state.providerSource == chatPreferenceSourceInteractive {
			update.DefaultProvider = stringValuePtr(state.providerName)
		}
		if state.modelSource == chatPreferenceSourceInteractive {
			update.DefaultModel = stringValuePtr(state.modelName)
		}
		if state.reasoningSource == chatPreferenceSourceInteractive {
			update.ReasoningEffort = stringValuePtr(state.reasoningEffort)
		}
		if state.streamSource == chatPreferenceSourceInteractive {
			update.Stream = boolValuePtr(state.shouldStream)
		}
	}
	if update == (config.AICLIChatPreferenceUpdate{}) {
		return
	}
	if err := saveChatPreferencesAt(opts.workspacePath, update); err != nil {
		warnChatPreference("保存 workspace aicli.chat 偏好失败: %v", err)
	}
}

func isEnabledProvider(cfg *config.Config, providerName string) bool {
	if cfg == nil {
		return false
	}
	provider, ok := cfg.Providers.Items[strings.TrimSpace(providerName)]
	return ok && provider.Enabled
}

func stringValuePtr(value string) *string {
	v := strings.TrimSpace(value)
	return &v
}

func boolValuePtr(value bool) **bool {
	inner := value
	innerPtr := &inner
	return &innerPtr
}
