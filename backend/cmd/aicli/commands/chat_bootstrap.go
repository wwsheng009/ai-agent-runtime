package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionruntime"
)

type chatPersistenceState struct {
	runtimeSessionManager *runtimechat.SessionManager
	sessionUserID         string
	resolvedSessionDir    string
	loadedRuntimeSession  *runtimechat.Session
	resumedProfile        *chatProfileState
	legacyProfileStore    bool // implicit ID fallback only; never an explicit --session-dir
	ephemeral             bool
	// goalMaxContinuations 来自 runtime.yaml 的 goal.maxConsecutiveContinuations：
	// 0 = 不限制（对齐 Codex 的 continue_if_idle）；正整数为自动续跑安全阀。
	// 见 docs/plan/aicli-goal-continuation-codex-alignment-plan-20261014.md。
	goalMaxContinuations int
	// goalDefaultTokenBudget 来自 runtime.yaml 的 goal.defaultTokenBudget：
	// 新建 goal 的默认 token 预算（0=无预算）。
	goalDefaultTokenBudget int
	// goalDefaultMaxRounds 来自 runtime.yaml 的 goal.maxRounds：新建 goal 的
	// 默认总轮数上限（0=不限制；G2，DSH goal 借鉴）。
	goalDefaultMaxRounds int
}

type chatRuntimeState struct {
	providerName             string
	requestedProvider        string
	providerSource           chatPreferenceSource
	provider                 config.Provider
	adapter                  adapter.ProtocolAdapter
	modelName                string
	requestedModel           string
	modelSource              chatPreferenceSource
	reasoningEffort          string
	requestedReasoningEffort string
	reasoningSource          chatPreferenceSource
	reasoningWarning         string
	shouldStream             bool
	streamSource             chatPreferenceSource
	fastMode                 bool
	baseURL                  string
	retryCfg                 RetryConfig
	requestTimeout           time.Duration
}

func prepareChatPersistence(cfg *config.Config, opts *chatCommandOptions, profileState *chatProfileState) (*chatPersistenceState, error) {
	if opts == nil {
		return &chatPersistenceState{}, nil
	}

	// History and user identity follow the same configuration as `sessions`
	// and `export`. A profile's runtime.yaml can still customize execution.
	storeConfig, storeConfigPath := loadChatPersistenceRuntimeConfig(cfg)
	markChatStartup("persistence_config")
	state, err := openChatSessionStore(cfg, opts, storeConfig, storeConfigPath)
	if err != nil || opts.ListSessionsFlag || state.ephemeral {
		return state, err
	}
	if loaded := state.loadedRuntimeSession; loaded != nil && !profileState.Active() {
		// Resolve the saved binding before building the tool policy and sandbox.
		// Do not feed its provider/model defaults back into CLI flags: the
		// session may have switched models. If the profile is unavailable,
		// restoreChatStateFromRuntimeSession retains its identity and warns.
		state.resumedProfile, _ = resolveSavedChatProfile(cfg,
			runtimeSessionContextString(loaded, sessionmeta.ProfileRef),
			runtimeSessionContextString(loaded, sessionmeta.ProfileAgent))
		profileState = state.resumedProfile
	}
	runtimeConfig := storeConfig
	if path := profileState.RuntimeConfigPath(); path != "" && normalizeChatPathForCompare(path) != normalizeChatPathForCompare(storeConfigPath) {
		// Only workspace and goal defaults are needed here. Never derive
		// persistence paths from the profile file.
		runtimeConfig, _, _ = loadCachedRuntimeConfig(path)
	}
	if opts.ACPHost && runtimeConfig != nil {
		// ACP skips HandleChat. Read defaults from the same workspace.root
		// that will anchor subsequent session/set_config_option writes.
		opts.workspacePath = resolveLocalWorkspacePath(runtimeConfig, nil)
	}
	if runtimeConfig != nil && runtimeConfig.Goal.MaxConsecutiveContinuations > 0 {
		state.goalMaxContinuations = runtimeConfig.Goal.MaxConsecutiveContinuations
	}
	if runtimeConfig != nil && runtimeConfig.Goal.DefaultTokenBudget > 0 {
		state.goalDefaultTokenBudget = runtimeConfig.Goal.DefaultTokenBudget
	}
	if runtimeConfig != nil && runtimeConfig.Goal.MaxRounds > 0 {
		state.goalDefaultMaxRounds = runtimeConfig.Goal.MaxRounds
	}
	return state, nil
}

func openChatSessionStore(cfg *config.Config, opts *chatCommandOptions, storeConfig *runtimecfg.RuntimeConfig, storeConfigPath string) (*chatPersistenceState, error) {
	state := &chatPersistenceState{}
	if manager, userID, sessionDir, configured, err := prepareRuntimeServerChatPersistence(storeConfig, opts); err != nil {
		return nil, err
	} else if configured {
		state.runtimeSessionManager = manager
		state.sessionUserID = userID
		state.resolvedSessionDir = sessionDir
		if manager != nil {
			loadedRuntimeSession, loadErr := loadRequestedRuntimeSessionWithFilter(context.Background(), manager, userID, opts.SessionIDFlag, opts.ResumeFlag, opts.SessionFilter)
			if loadErr != nil {
				manager.Stop()
				return nil, fmt.Errorf("加载会话失败: %w", loadErr)
			}
			state.loadedRuntimeSession = loadedRuntimeSession
		}
		return state, nil
	}

	manager, userID, sessionDir, err := newChatSessionManagerWithRuntimeConfig(opts.SessionDirFlag, storeConfig, storeConfigPath, opts.SessionUserFlag)
	markChatStartup("persistence_store")
	if err != nil {
		if opts.SessionFeaturesRequested {
			return nil, fmt.Errorf("初始化会话管理失败: %w", err)
		}
		aicliDiagf("Warning: 初始化文件会话管理失败，已退回内存会话: %v\n", err)
		return newEphemeralChatPersistenceState(opts.SessionUserFlag), nil
	}

	ctx := context.Background()
	loaded, err := loadRequestedRuntimeSessionWithFilter(ctx, manager, userID, opts.SessionIDFlag, opts.ResumeFlag, opts.SessionFilter)
	if errors.Is(err, runtimechat.ErrSessionNotFound) && canProbeLegacyProfileSessions(opts, storeConfig, sessionDir) {
		manager.Stop()
		id := strings.TrimSpace(opts.SessionIDFlag)
		legacyDir, probeErr := findLegacyProfileSessionDir(ctx, cfg, id)
		if probeErr != nil {
			return nil, fmt.Errorf("加载会话失败: %w", probeErr)
		}
		if legacyDir == "" {
			return nil, fmt.Errorf("加载会话失败: %w（ID: %s，会话目录: %s）", err, id, sessionDir)
		}
		manager, userID, sessionDir, err = newChatSessionManagerWithRuntimeConfig(legacyDir, storeConfig, storeConfigPath, opts.SessionUserFlag)
		if err != nil {
			return nil, fmt.Errorf("初始化旧会话库失败: %w", err)
		}
		state.legacyProfileStore = true
		loaded, err = manager.Get(ctx, id)
	}
	if err != nil {
		manager.Stop()
		return nil, fmt.Errorf("加载会话失败: %w", err)
	}
	state.runtimeSessionManager = manager
	state.sessionUserID = userID
	state.resolvedSessionDir = sessionDir
	state.loadedRuntimeSession = loaded
	// 「读会话」与「建管理器」是两笔性质不同的成本：前者是存储整份加载（含消息
	// 历史），后者是打开存储/建连接。窗口化恢复要求首帧前不读全量历史，因此这条
	// 打点用于持续盯住会话加载是否退化成全量加载。
	markChatStartup("persistence_session")

	return state, nil
}

func newEphemeralChatPersistenceState(explicitUserID string) *chatPersistenceState {
	managerConfig := runtimechat.DefaultSessionManagerConfig()
	managerConfig.CleanupInterval = 6 * time.Hour
	managerConfig.IdleTimeout = 72 * time.Hour
	userID := sessionruntime.ResolveSessionUserID(sessionruntime.IdentitySource{
		CLIUserID: strings.TrimSpace(explicitUserID),
		CLILocal:  true,
	})
	return &chatPersistenceState{
		runtimeSessionManager: runtimechat.NewSessionManager(runtimechat.NewInMemoryStorage(), managerConfig),
		sessionUserID:         userID,
		ephemeral:             true,
	}
}

// The same host-only configuration is used by chat, resume, sessions, export and ACP.
func loadChatPersistenceRuntimeConfig(cfg *config.Config) (*runtimecfg.RuntimeConfig, string) {
	// 无条件走解析器：resolveGlobalRuntimeConfigPath 内部处理「无 config_file →
	// .aicli 层自动发现」，此处以 ConfigFile != "" 作为前置门会把删除了
	// config_file 指针的配置变成「整个运行时层不加载」（与 chat.go
	// resolveRuntimeToolConfigPath 修过的假开关同一模式）。
	runtimePath := resolveGlobalRuntimeConfigPath(cfg)
	if runtimePath == "" {
		return nil, ""
	}
	runtimeConfig, runtimeConfigPath, err := loadCachedRuntimeConfig(runtimePath)
	if err != nil || runtimeConfig == nil {
		return nil, runtimePath
	}
	sessionruntime.ApplyDefaults(runtimeConfig, sessionruntime.ResolveOptions{
		Config:     runtimeConfig,
		ConfigFile: runtimeConfigPath,
		SessionDir: strings.TrimSpace(runtimeConfig.Sessions.Dir),
		Mode:       sessionruntime.ModeCLILocal,
	})
	return runtimeConfig, runtimeConfigPath
}

func maybeSelectStartupSession(opts *chatCommandOptions, state *chatPersistenceState) error {
	if opts == nil || state == nil {
		return nil
	}
	if state.runtimeSessionManager == nil || state.loadedRuntimeSession != nil || opts.NoInteractive || strings.TrimSpace(opts.SessionIDFlag) != "" || opts.ResumeFlag {
		return nil
	}

	selectedSession, createNew, err := promptStartupSessionSelectionWithReader(state.runtimeSessionManager, state.sessionUserID, opts.SessionFilter, chatOptionInputReader(opts))
	if err != nil {
		return fmt.Errorf("选择会话失败: %w", err)
	}
	if !createNew {
		state.loadedRuntimeSession = selectedSession
	}
	return nil
}

func prepareChatRuntimeState(cfg *config.Config, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) (*chatRuntimeState, map[string]interface{}, error) {
	if opts == nil {
		return nil, nil, fmt.Errorf("chat options is nil")
	}

	requestedProvider, providerSource := resolveChatProviderChoice(cfg, opts, loadedRuntimeSession)
	// 首次解析只为了确定 provider 与其协议（决定 SessionFilter 与会话恢复
	// 校验），此时模型选择还没走完：模型可能来自 --model / 恢复会话 /
	// workspace 偏好（default_model），甚至可能在交互式选择器里产生。
	// 因此这里允许 provider 暂无 default_model，否则项目层 .aicli/config.yaml
	// 只含 gateway 段、遮蔽用户级 providers 配置时（preset 提供的
	// opencode.ai 条目没有 default_model），workspace 偏好里明明存了
	// default_model 也会在模型解析之前硬报错退出。
	providerContext, details, err := resolveProviderContextAllowMissingModel(cfg, requestedProvider)
	if err != nil {
		return nil, details, err
	}

	provider := providerContext.Provider
	if opts.SessionFilter.Protocol == "" {
		opts.SessionFilter.Protocol = provider.GetProtocol()
	}
	if loadedRuntimeSession != nil {
		storedProtocol := runtimeSessionContextString(loadedRuntimeSession, chatRuntimeContextProtocol)
		if storedProtocol != "" && !strings.EqualFold(storedProtocol, provider.GetProtocol()) {
			return nil, nil, fmt.Errorf("会话 %s 使用协议 %s，当前 provider %s 使用协议 %s，无法恢复",
				loadedRuntimeSession.ID, storedProtocol, requestedProvider, provider.GetProtocol())
		}
	}

	requestedModel, modelSource := resolveChatModelChoice(cfg, provider, providerSource, opts, loadedRuntimeSession)
	finalContext := providerContext
	if requestedModel != "" {
		withModel, withModelDetails, modelErr := resolveProviderExecutionContext(cfg, providerContext.ProviderName, requestedModel)
		if modelErr != nil {
			return nil, withModelDetails, modelErr
		}
		finalContext = withModel
		details = withModelDetails
	} else if opts.Headless || opts.NoInteractive {
		// headless（管道/远端调用）没有交互式模型选择器兜底，空模型会在
		// 首次请求时才失败且信息不可读；这里显式报错并带上 provider 上下文。
		return nil, details, fmt.Errorf("no model specified and no default model configured for provider '%s' (set --model or providers.items.%s.default_model)", providerContext.ProviderName, providerContext.ProviderName)
	} else {
		fmt.Fprintf(os.Stderr, "Warning: provider '%s' 未配置 default_model，也未通过 --model/workspace 偏好指定模型；可用 /model 命令在会话内选择\n", providerContext.ProviderName)
	}
	provider = finalContext.Provider
	modelName := finalContext.Model
	adapter := finalContext.Adapter

	shouldStream, streamSource := resolveChatStreamChoice(cfg, opts, loadedRuntimeSession)
	fastMode := resolveChatFastModeChoice(cfg, opts, loadedRuntimeSession)
	reasoningEffort, requestedReasoningEffort, reasoningSource, warningMessage, err := resolveChatReasoningChoice(cfg, provider, modelName, opts, loadedRuntimeSession)
	if err != nil {
		return nil, nil, err
	}
	if warningMessage != "" {
		fmt.Fprintln(os.Stderr, warningMessage)
	}
	// Fast only affects Codex requests; warn when the CLI flag is set on other protocols.
	if opts != nil && opts.FastChanged && !strings.EqualFold(strings.TrimSpace(provider.GetProtocol()), "codex") {
		protocol := strings.TrimSpace(provider.GetProtocol())
		if protocol == "" {
			protocol = "(unknown)"
		}
		fmt.Fprintf(os.Stderr, "Warning: --fast 仅对 codex 协议生效（当前: %s），请求不会注入 service_tier\n", protocol)
	}
	if opts.OutputFormat == "json" && shouldStream {
		return nil, nil, fmt.Errorf("--output json 暂不支持与 --stream 同时使用")
	}

	retryCfg := resolveAICLIRetryConfig(cfg)
	if opts.FailFast {
		retryCfg.DisableRetries = true
	}

	requestTimeout := resolveAICLIRequestTimeout(cfg)
	if strings.TrimSpace(opts.RequestTimeoutFlag) != "" {
		parsedTimeout, err := time.ParseDuration(strings.TrimSpace(opts.RequestTimeoutFlag))
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: 无效的 request-timeout: %s\n", opts.RequestTimeoutFlag)
		} else {
			requestTimeout = parsedTimeout
		}
	}

	return &chatRuntimeState{
		providerName:             providerContext.ProviderName,
		providerSource:           providerSource,
		provider:                 provider,
		adapter:                  adapter,
		modelName:                modelName,
		modelSource:              modelSource,
		reasoningEffort:          reasoningEffort,
		requestedProvider:        strings.TrimSpace(requestedProvider),
		requestedModel:           strings.TrimSpace(finalContext.RequestedModel),
		requestedReasoningEffort: strings.TrimSpace(requestedReasoningEffort),
		reasoningSource:          reasoningSource,
		reasoningWarning:         warningMessage,
		shouldStream:             shouldStream,
		streamSource:             streamSource,
		fastMode:                 fastMode,
		baseURL:                  buildProviderURL(provider, adapter.GetAPIPath(), modelName),
		retryCfg:                 retryCfg,
		requestTimeout:           requestTimeout,
	}, nil, nil
}
