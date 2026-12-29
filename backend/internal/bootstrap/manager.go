package bootstrap

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/embedding"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const defaultGatewayProviderName = "gateway"

// Options Runtime Bootstrap 选项
type Options struct {
	Config       *runtimecfg.RuntimeConfig
	SkillDir     string
	SkillDirs    []string
	DiscoverOnly bool
	// EnableHotReload 让 DiscoverOnly 形态的长期服务（aicli chat host /
	// runtime-server）也能开启目录监听：DiscoverOnly 只代表"只发现、不加载正文"，
	// 不代表不需要动态安装能力。一次性扫描的 CLI 不设置此开关，避免多余的
	// watcher goroutine 与临时目录句柄。
	EnableHotReload bool
	// WatchSkillDirs 是“候选安装位”（可以尚不存在）：热加载会监听最近已存在
	// 的祖先，目录被创建后自动接管。用于 `.agents/skills` 这类启动时可能不存在
	// 的标准位置，保证第一次安装也能热加载；不参与加载集合。
	WatchSkillDirs []string
	// SkillFilter optionally restricts which skill names are registered.
	// nil keeps the pre-profile behavior (every discovered skill is kept).
	SkillFilter         func(string) bool
	MCPManager          skill.MCPManager
	ResourceManager     llm.ResourceManager
	GatewayProviderName string
	ProviderConfigs     map[string]*llm.ProviderConfig
}

// SkillsHandlerTarget 是 skills handler 所需的最小接线接口
type SkillsHandlerTarget interface {
	SetLLMRuntime(runtime *llm.LLMRuntime)
	SetSessionManager(manager *chat.SessionManager)
	SetHotReload(hotReload *skill.HotReload)
	SetEmbeddingRouter(router *skill.SemanticEmbeddingRouter)
}

// Manager 统一管理 Skills Runtime 相关组件的初始化与接线
type Manager struct {
	config          *runtimecfg.RuntimeConfig
	skillDir        string
	skillDirs       []string
	mcpManager      skill.MCPManager
	resourceManager llm.ResourceManager
	providerConfigs map[string]*llm.ProviderConfig

	llmRuntime      *llm.LLMRuntime
	registry        *skill.Registry
	loader          *skill.Loader
	sessionManager  *chat.SessionManager
	hotReload       *skill.HotReload
	embeddingRouter *skill.SemanticEmbeddingRouter
	teamStore       team.Store
	stopOnce        sync.Once
	stopErr         error

	// skillLoadWarnings 收集加载期「非标准 skill 文件跳过」等告警：chat 宿主
	// 在能力面挂载后取走并投递动态状态栏，/skills reload 也会取走展示。
	skillLoadWarningsMu sync.Mutex
	skillLoadWarnings   []string
}

// NewManager 创建 Runtime Bootstrap Manager
func NewManager(opts *Options) (*Manager, error) {
	if opts == nil {
		opts = &Options{}
	}

	config := opts.Config
	if config == nil {
		config = runtimecfg.DefaultRuntimeConfig()
	}

	sessionManager, err := newSessionManager(config)
	if err != nil {
		return nil, err
	}

	skillDirs, err := skill.EnsureSkillDirs(resolveSkillDirs(opts.SkillDir, opts.SkillDirs))
	if err != nil {
		return nil, fmt.Errorf("failed to prepare skill directories: %w", err)
	}

	manager := &Manager{
		config:          config,
		skillDir:        strings.TrimSpace(opts.SkillDir),
		skillDirs:       skillDirs,
		mcpManager:      opts.MCPManager,
		resourceManager: opts.ResourceManager,
		providerConfigs: opts.ProviderConfigs,
		registry:        skill.NewRegistry(opts.MCPManager),
		loader:          skill.NewLoader(opts.MCPManager),
		sessionManager:  sessionManager,
	}
	cleanupOnError := true
	defer func() {
		if cleanupOnError {
			_ = manager.Stop()
		}
	}()

	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: strings.TrimSpace(config.Team.StorePath),
		DSN:  strings.TrimSpace(config.Team.StoreDSN),
	})
	if err != nil {
		return nil, err
	}
	manager.teamStore = teamStore

	// Profile skill selection (Batch 1): applied on the loader so every
	// registration path — including hot reload — honors the same predicate.
	manager.loader.SetNameFilter(opts.SkillFilter)

	// 非标准 skill 文件（缺 frontmatter / 字段校验失败等）降级为告警收集，
	// 加载照常继续；告警由 chat 宿主投递动态状态栏，绝不裸写 stdout。
	manager.loader.SetWarningHandler(manager.appendSkillLoadWarning)

	if len(manager.skillDirs) > 0 {
		manager.skillDir = manager.skillDirs[0]
		manager.loader.SetSkillDirs(manager.skillDirs)
		if opts.DiscoverOnly {
			if err := manager.loader.DiscoverAllWithRegistry(manager.skillDirs, manager.registry); err != nil {
				return nil, err
			}
		} else {
			if err := manager.loader.LoadAllWithRegistry(manager.skillDirs, manager.registry); err != nil {
				return nil, err
			}
		}
	}

	llmRuntime, err := manager.buildLLMRuntime(opts.GatewayProviderName)
	if err != nil {
		return nil, err
	}
	manager.llmRuntime = llmRuntime

	embeddingRouter, err := manager.buildEmbeddingRouter()
	if err != nil {
		return nil, err
	}
	manager.embeddingRouter = embeddingRouter

	hasWatchCandidates := len(opts.WatchSkillDirs) > 0
	if config.HotReload.Enabled && (!opts.DiscoverOnly || opts.EnableHotReload) &&
		(len(manager.skillDirs) > 0 || hasWatchCandidates) {
		hotReload, err := skill.NewHotReload(manager.loader, manager.registry)
		if err != nil {
			return nil, err
		}
		manager.hotReload = hotReload
		manager.attachHotReloadEmbeddingSync(hotReload)
		if config.HotReload.DebounceDelay > 0 {
			hotReload.SetDebounceTime(config.HotReload.DebounceDelay)
		}
		if len(manager.skillDirs) > 0 {
			if err := hotReload.StartMany(manager.skillDirs); err != nil {
				return nil, err
			}
		} else if err := hotReload.StartEmpty(); err != nil {
			return nil, err
		}
		hotReload.WatchRoots(opts.WatchSkillDirs)
		if len(manager.skillDirs) > 0 {
			if err := hotReload.Reload(); err != nil {
				return nil, err
			}
		}
	}

	cleanupOnError = false
	return manager, nil
}

// appendSkillLoadWarning 收集一条 skill 加载告警（去重、上限 64 条），
// 同时写入文件日志；未取走的告警会随 Manager 生命周期保留。
func (m *Manager) appendSkillLoadWarning(line string) {
	if m == nil {
		return
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	logpkg.Warnf("%s", line)
	m.skillLoadWarningsMu.Lock()
	defer m.skillLoadWarningsMu.Unlock()
	for _, existing := range m.skillLoadWarnings {
		if existing == line {
			return
		}
	}
	if len(m.skillLoadWarnings) >= 64 {
		return
	}
	m.skillLoadWarnings = append(m.skillLoadWarnings, line)
}

// TakeSkillLoadWarnings 取走并清空已收集的加载告警。
func (m *Manager) TakeSkillLoadWarnings() []string {
	if m == nil {
		return nil
	}
	m.skillLoadWarningsMu.Lock()
	defer m.skillLoadWarningsMu.Unlock()
	if len(m.skillLoadWarnings) == 0 {
		return nil
	}
	out := make([]string, len(m.skillLoadWarnings))
	copy(out, m.skillLoadWarnings)
	m.skillLoadWarnings = nil
	return out
}

func newSessionManager(config *runtimecfg.RuntimeConfig) (*chat.SessionManager, error) {
	if config != nil {
		if dir := strings.TrimSpace(config.Sessions.Dir); dir != "" {
			storageConfig := chat.DefaultPersistentSessionStorageConfig(dir)
			storageConfig.Backend = config.Sessions.Backend
			storageConfig.Path = config.Sessions.StorePath
			storageConfig.HistoryPageMessages = config.Sessions.HistoryPageMessages
			storageConfig.HistoryPageBytes = config.Sessions.HistoryPageBytes
			storageConfig.MaxInlineMessageBytes = config.Sessions.MaxInlineMessageBytes
			storageConfig.SQLiteCacheKiB = config.Sessions.SQLiteCacheKiB
			storageConfig.BusyTimeout = config.Sessions.BusyTimeout

			managerConfig := chat.DefaultSessionManagerConfig()
			if config.Sessions.TTL > 0 {
				managerConfig.TTL = config.Sessions.TTL
			}
			if config.Sessions.CleanupInterval > 0 {
				managerConfig.CleanupInterval = config.Sessions.CleanupInterval
			}
			if config.Sessions.IdleTimeout > 0 {
				managerConfig.IdleTimeout = config.Sessions.IdleTimeout
			}

			// Shared mode: the runtime server opens the same master
			// session-history database that aicli processes write. WAL plus
			// busyTimeout make multi-process concurrent access safe, so no
			// file copies are made.
			storage, err := chat.OpenPersistentSessionStorage(storageConfig)
			if err != nil {
				return nil, fmt.Errorf("failed to initialize persistent session storage: %w", err)
			}
			return chat.NewSessionManager(storage, managerConfig), nil
		}
	}

	return chat.NewSessionManager(chat.NewInMemoryStorage(), nil), nil
}

func (m *Manager) buildLLMRuntime(gatewayProviderName string) (*llm.LLMRuntime, error) {
	defaultModel := m.config.Agent.DefaultModel
	providerName := gatewayProviderName
	if providerName == "" {
		providerName = defaultGatewayProviderName
	}

	llmConfig := &llm.RuntimeConfig{
		DefaultProvider:   m.config.Agent.DefaultProvider,
		DefaultModel:      defaultModel,
		DefaultTimeout:    m.config.Agent.Timeout,
		StreamReadTimeout: firstProviderStreamReadTimeout(m.providerConfigs),
	}
	llmConfig.MaxRetries, llmConfig.RetryTuning, llmConfig.RetryRules = runtimeRetryConfigFromProviderConfigs(m.providerConfigs)
	if m.resourceManager != nil && len(m.providerConfigs) == 0 {
		if strings.TrimSpace(llmConfig.DefaultProvider) == "" {
			llmConfig.DefaultProvider = providerName
		}
	}

	runtime := llm.NewLLMRuntime(llmConfig)
	if m.resourceManager != nil {
		if err := runtime.RegisterGatewayClient(providerName, m.resourceManager, defaultModel); err != nil {
			return nil, err
		}
	}
	if err := m.registerConfiguredProviders(runtime); err != nil {
		return nil, err
	}

	return runtime, nil
}

func (m *Manager) buildEmbeddingRouter() (*skill.SemanticEmbeddingRouter, error) {
	if m.config == nil || !m.config.Router.EnableEmbedding || !m.config.Embedding.Enabled {
		return nil, nil
	}

	vectorIndex, err := embedding.NewVectorIndex(
		embedding.NewLocalEmbeddingGenerator(m.config.Embedding.VectorDim),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create embedding vector index: %w", err)
	}

	router, err := skill.NewSemanticEmbeddingRouter(vectorIndex, m.registry)
	if err != nil {
		return nil, fmt.Errorf("failed to create embedding router: %w", err)
	}

	if threshold := m.resolveEmbeddingThreshold(); threshold > 0 {
		router.SetThreshold(threshold)
	}
	if topK := m.resolveEmbeddingTopK(); topK > 0 {
		router.SetTopK(topK)
	}
	if err := router.IndexSkills(); err != nil {
		return nil, fmt.Errorf("failed to index skills for embedding router: %w", err)
	}

	return router, nil
}

func (m *Manager) resolveEmbeddingThreshold() float32 {
	if m.config == nil {
		return 0
	}
	if m.config.Embedding.Threshold > 0 {
		return m.config.Embedding.Threshold
	}
	return m.config.Router.Threshold
}

func (m *Manager) resolveEmbeddingTopK() int {
	if m.config == nil {
		return 0
	}
	if m.config.Embedding.TopK > 0 {
		return m.config.Embedding.TopK
	}
	return m.config.Router.TopK
}

func (m *Manager) attachHotReloadEmbeddingSync(hotReload *skill.HotReload) {
	if hotReload == nil || m.embeddingRouter == nil {
		return
	}

	hotReload.AddCallback(func(event *skill.ReloadEvent) {
		if event == nil {
			return
		}

		switch event.Type {
		case skill.ReloadEventSkillAdded, skill.ReloadEventSkillUpdated:
			if registeredSkill, ok := m.registry.Get(event.SkillName); ok {
				_ = m.embeddingRouter.IncrementalIndex(registeredSkill)
			}
		case skill.ReloadEventSkillRemoved:
			_ = m.embeddingRouter.RemoveIndex(&skill.Skill{Name: event.SkillName})
		case skill.ReloadEventReloadDone:
			_ = m.embeddingRouter.RebuildIndex()
		}
	})
}

func (m *Manager) registerConfiguredProviders(runtime *llm.LLMRuntime) error {
	for name, providerConfig := range m.providerConfigs {
		if providerConfig == nil {
			continue
		}

		provider, err := llm.NewProvider(providerConfig)
		if err != nil {
			return fmt.Errorf("failed to create provider %s: %w", name, err)
		}
		if err := runtime.RegisterProvider(name, provider); err != nil {
			return fmt.Errorf("failed to register provider %s: %w", name, err)
		}

		aliases := collectProviderAliases(providerConfig, provider)
		if err := runtime.RegisterProviderAliases(name, aliases...); err != nil {
			return fmt.Errorf("failed to register provider aliases for %s: %w", name, err)
		}
	}

	return nil
}

// ReloadProviderConfigs atomically updates the configured provider registrations on the live LLM runtime.
func (m *Manager) ReloadProviderConfigs(providerConfigs map[string]*llm.ProviderConfig) error {
	if m == nil {
		return fmt.Errorf("bootstrap manager is nil")
	}
	if m.llmRuntime == nil {
		return fmt.Errorf("llm runtime is nil")
	}

	nextConfigs := cloneProviderConfigMap(providerConfigs)
	currentNames := make(map[string]struct{}, len(m.providerConfigs))
	for name := range m.providerConfigs {
		currentNames[name] = struct{}{}
	}

	builtProviders := make(map[string]llm.LegacyChatProvider, len(nextConfigs))
	builtAliases := make(map[string][]string, len(nextConfigs))
	for name, providerConfig := range nextConfigs {
		if providerConfig == nil {
			continue
		}

		provider, err := llm.NewProvider(cloneProviderConfig(providerConfig))
		if err != nil {
			return fmt.Errorf("failed to create provider %s: %w", name, err)
		}
		builtProviders[name] = provider
		builtAliases[name] = collectProviderAliases(providerConfig, provider)
	}

	for name := range currentNames {
		if _, exists := nextConfigs[name]; exists {
			continue
		}
		m.llmRuntime.UnregisterProvider(name)
	}

	for name, provider := range builtProviders {
		if err := m.llmRuntime.ReplaceProviderRegistration(name, provider, builtAliases[name]...); err != nil {
			return fmt.Errorf("failed to replace provider %s: %w", name, err)
		}
	}

	m.providerConfigs = nextConfigs
	maxRetries, retryTuning, retryRules := runtimeRetryConfigFromProviderConfigs(nextConfigs)
	m.llmRuntime.UpdateRetryConfig(maxRetries, retryTuning, retryRules)
	return nil
}

// SetDefaultProvider 把默认 provider 推送到 live LLMRuntime（配置热重载
// providers.default_provider，避免必须重启 runtime-server 才生效）。
func (m *Manager) SetDefaultProvider(name string) error {
	if m == nil || m.llmRuntime == nil {
		return fmt.Errorf("llm runtime is nil")
	}
	m.llmRuntime.SetDefaultProvider(name)
	return nil
}

// SetDefaultModel 把默认模型推送到 live LLMRuntime（配置热重载）。
func (m *Manager) SetDefaultModel(model string) error {
	if m == nil || m.llmRuntime == nil {
		return fmt.Errorf("llm runtime is nil")
	}
	m.llmRuntime.SetDefaultModel(model)
	return nil
}

func runtimeRetryConfigFromProviderConfigs(providerConfigs map[string]*llm.ProviderConfig) (int, llm.RetryTuning, []llm.RetryRule) {
	if len(providerConfigs) == 0 {
		return -1, llm.RetryTuning{}, nil
	}

	names := make([]string, 0, len(providerConfigs))
	for name := range providerConfigs {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		providerConfig := providerConfigs[name]
		if providerConfig == nil {
			continue
		}
		maxRetries := providerConfig.MaxRetries
		if maxRetries == 0 {
			maxRetries = -1
		}
		return maxRetries, providerConfig.RetryTuning, cloneRetryRules(providerConfig.RetryRules)
	}
	return -1, llm.RetryTuning{}, nil
}

// firstProviderStreamReadTimeout returns the first non-zero StreamReadTimeout
// found in the provider configs. Deterministic ordering (sorted names) keeps
// the result stable across calls.
func firstProviderStreamReadTimeout(providerConfigs map[string]*llm.ProviderConfig) time.Duration {
	if len(providerConfigs) == 0 {
		return 0
	}
	names := make([]string, 0, len(providerConfigs))
	for name := range providerConfigs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if pc := providerConfigs[name]; pc != nil && pc.StreamReadTimeout > 0 {
			return pc.StreamReadTimeout
		}
	}
	return 0
}

func collectProviderAliases(providerConfig *llm.ProviderConfig, provider llm.ModelCatalogProvider) []string {
	aliasSet := make(map[string]struct{})
	addAlias := func(alias string) {
		if alias == "" {
			return
		}
		aliasSet[alias] = struct{}{}
	}

	addAlias(providerConfig.DefaultModel)
	for _, model := range providerConfig.SupportedModels {
		addAlias(model)
	}
	for sourceModel, targetModel := range providerConfig.ModelMappings {
		addAlias(sourceModel)
		addAlias(targetModel)
	}
	for _, model := range provider.SupportedModels() {
		addAlias(model)
	}

	aliases := make([]string, 0, len(aliasSet))
	for alias := range aliasSet {
		aliases = append(aliases, alias)
	}
	return aliases
}

func cloneProviderConfigMap(input map[string]*llm.ProviderConfig) map[string]*llm.ProviderConfig {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]*llm.ProviderConfig, len(input))
	for key, value := range input {
		output[key] = cloneProviderConfig(value)
	}
	return output
}

func cloneProviderConfig(input *llm.ProviderConfig) *llm.ProviderConfig {
	if input == nil {
		return nil
	}
	cloned := *input
	if len(input.SupportedModels) > 0 {
		cloned.SupportedModels = append([]string(nil), input.SupportedModels...)
	}
	if len(input.ModelMappings) > 0 {
		cloned.ModelMappings = cloneStringMap(input.ModelMappings)
	}
	if len(input.ModelCapabilities) > 0 {
		cloned.ModelCapabilities = cloneRuntimeModelCapabilities(input.ModelCapabilities)
	}
	if len(input.Headers) > 0 {
		cloned.Headers = cloneStringMap(input.Headers)
	}
	cloned.Privacy = input.Privacy.Clone()
	cloned.CodexHeaderTemplates = cloneStringMap(input.CodexHeaderTemplates)
	if len(input.HeaderMappings) > 0 {
		cloned.HeaderMappings = cloneStringMap(input.HeaderMappings)
	}
	if len(input.HeaderMappingRules) > 0 {
		cloned.HeaderMappingRules = cloneHeaderMappingRules(input.HeaderMappingRules)
	}
	if len(input.ResponseMarkerRules) > 0 {
		cloned.ResponseMarkerRules = cloneResponseMarkerRules(input.ResponseMarkerRules)
	}
	if len(input.RetryRules) > 0 {
		cloned.RetryRules = cloneRetryRules(input.RetryRules)
	}
	if input.Proxy != nil {
		cloned.Proxy = input.Proxy.Clone()
	}
	return &cloned
}

func cloneRetryRules(input []llm.RetryRule) []llm.RetryRule {
	if len(input) == 0 {
		return nil
	}
	output := make([]llm.RetryRule, len(input))
	for i, rule := range input {
		cloned := rule
		cloned.Keyword.Values = append([]string(nil), rule.Keyword.Values...)
		cloned.Keyword.Patterns = append([]string(nil), rule.Keyword.Patterns...)
		cloned.ErrorCode.Codes = append([]string(nil), rule.ErrorCode.Codes...)
		cloned.StatusCode.Codes = append([]int(nil), rule.StatusCode.Codes...)
		output[i] = cloned
	}
	return output
}

func cloneStringMap(input map[string]string) map[string]string {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]string, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func cloneHeaderMappingRules(input []llm.HeaderMappingRule) []llm.HeaderMappingRule {
	if len(input) == 0 {
		return nil
	}
	output := make([]llm.HeaderMappingRule, len(input))
	copy(output, input)
	return output
}

func cloneResponseMarkerRules(input []agentconfig.ResponseMarkerRule) []agentconfig.ResponseMarkerRule {
	if len(input) == 0 {
		return nil
	}
	output := make([]agentconfig.ResponseMarkerRule, len(input))
	for i, rule := range input {
		output[i] = agentconfig.ResponseMarkerRule{
			Models:  append([]string(nil), rule.Models...),
			Markers: append([]string(nil), rule.Markers...),
		}
	}
	return output
}

func cloneRuntimeModelCapabilities(input map[string]agentconfig.ModelCapabilitySpec) map[string]agentconfig.ModelCapabilitySpec {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]agentconfig.ModelCapabilitySpec, len(input))
	for key, value := range input {
		cloned := value
		if len(value.InputModalities) > 0 {
			cloned.InputModalities = append([]string(nil), value.InputModalities...)
		}
		if value.InlineReasoning != nil {
			cloned.InlineReasoning = agentconfig.CloneInlineReasoningConfig(value.InlineReasoning)
		}
		output[key] = cloned
	}
	return output
}

// ApplyToSkillsHandler 将组件接线到 Skills Handler
func (m *Manager) ApplyToSkillsHandler(target SkillsHandlerTarget) {
	if target == nil {
		return
	}
	target.SetLLMRuntime(m.llmRuntime)
	target.SetSessionManager(m.sessionManager)
	if m.hotReload != nil {
		target.SetHotReload(m.hotReload)
	}
	if m.embeddingRouter != nil {
		target.SetEmbeddingRouter(m.embeddingRouter)
	}
	if m.teamStore != nil {
		if setter, ok := target.(interface{ SetTeamStore(team.Store) }); ok {
			setter.SetTeamStore(m.teamStore)
		}
		root := ""
		if m.config != nil {
			root = strings.TrimSpace(m.config.Workspace.Root)
		}
		claims := team.NewPathClaimManager(m.teamStore, root)
		if setter, ok := target.(interface{ SetTeamClaimsManager(*team.PathClaimManager) }); ok {
			setter.SetTeamClaimsManager(claims)
		}
		if setter, ok := target.(interface{ SetTeamOrchestrator(*team.Orchestrator) }); ok {
			setter.SetTeamOrchestrator(team.NewOrchestrator(m.teamStore, claims, nil))
		}
	}
}

// Stop 停止由 bootstrap manager 管理的后台组件
func (m *Manager) Stop() error {
	if m == nil {
		return nil
	}
	m.stopOnce.Do(func() {
		if m.llmRuntime != nil {
			m.llmRuntime.Responses.Close()
		}
		if m.hotReload != nil {
			if err := m.hotReload.Stop(); err != nil {
				m.stopErr = err
			}
		}
		if m.sessionManager != nil {
			m.sessionManager.Stop()
		}
		if m.teamStore != nil {
			if err := m.teamStore.Close(); err != nil && m.stopErr == nil {
				m.stopErr = err
			}
		}
	})
	return m.stopErr
}

// Config 返回当前配置
func (m *Manager) Config() *runtimecfg.RuntimeConfig { return m.config }

// SkillDir 返回技能目录
func (m *Manager) SkillDir() string { return m.skillDir }

// SkillDirs 返回技能目录列表
func (m *Manager) SkillDirs() []string { return append([]string(nil), m.skillDirs...) }

// LLMRuntime 返回 LLM Runtime
func (m *Manager) LLMRuntime() *llm.LLMRuntime { return m.llmRuntime }

// Registry 返回 Skill Registry
func (m *Manager) Registry() *skill.Registry { return m.registry }

// Loader 返回 Skill Loader
func (m *Manager) Loader() *skill.Loader { return m.loader }

// ApplySkillNameFilter 在 loader 过滤器权威点更新 skill 名过滤（SK-6：
// skills_runtime.disabled_skills 的热重载入口）。
//
// 过滤器在每次注册路径上生效，但已注册的技能不会自动回滚，因此这里显式
// 清空注册表并按新过滤器重新全量发现：禁用与解禁都能立即生效（无假开关）。
// 传入 nil 恢复未过滤行为（与启动路径一致）。
//
// 重扫面取"当前真实扫描面"：热加载接管的目录（启动后动态创建的
// `<cwd>/.agents/skills` 等）只登记在 HotReload 自己的扫描面里，不在启动
// 快照 m.skillDirs 中；若这里仍按启动快照重扫，每次启停过滤/热刷新都会把
// 动态接管目录的技能静默清掉（2026-10-14 itsm 实例：/skills reload 与热
// 事件刷新都会丢技能）。
func (m *Manager) ApplySkillNameFilter(filter func(string) bool) error {
	if m == nil || m.loader == nil || m.registry == nil {
		return nil
	}
	m.loader.SetNameFilter(filter)
	// An explicit reload can discover additional roots after startup.
	dirs := m.loader.GetSkillDirs()
	if m.hotReload != nil {
		if live := m.hotReload.SkillDirs(); len(live) > 0 {
			if m.hotReload.IsEnabled() {
				return m.hotReload.Reload()
			}
			dirs = live
		}
	}
	// 过滤已删除的目录：动态根被删除后，重扫不能因死路径整体失败
	//（否则删除技能不会从列表消失、禁用/解禁也会被一个死目录卡死，
	// 2026-10-14 itsm 实例）。
	existing := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			existing = append(existing, dir)
		}
	}
	m.registry.Clear()
	if len(existing) == 0 {
		return nil
	}
	return m.loader.DiscoverAllWithRegistry(existing, m.registry)
}

// SessionManager 返回 Session Manager
func (m *Manager) SessionManager() *chat.SessionManager { return m.sessionManager }

// HotReload 返回 HotReload 组件
func (m *Manager) HotReload() *skill.HotReload { return m.hotReload }

// EmbeddingRouter 返回 Embedding 路由器
func (m *Manager) EmbeddingRouter() *skill.SemanticEmbeddingRouter { return m.embeddingRouter }

// ResourceManager 返回 ResourceManager
func (m *Manager) ResourceManager() llm.ResourceManager { return m.resourceManager }

// TeamStore 返回 Team store。
func (m *Manager) TeamStore() team.Store { return m.teamStore }

// Validate 检查 Manager 关键组件是否已初始化
func (m *Manager) Validate() error {
	if m.registry == nil {
		return fmt.Errorf("registry is nil")
	}
	if m.loader == nil {
		return fmt.Errorf("loader is nil")
	}
	if m.llmRuntime == nil {
		return fmt.Errorf("llm runtime is nil")
	}
	if m.sessionManager == nil {
		return fmt.Errorf("session manager is nil")
	}
	return nil
}

func resolveSkillDirs(primary string, extras []string) []string {
	seen := make(map[string]struct{})
	resolved := make([]string, 0, 1+len(extras))

	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if _, exists := seen[dir]; exists {
			return
		}
		seen[dir] = struct{}{}
		resolved = append(resolved, dir)
	}

	addDir(primary)
	for _, dir := range extras {
		addDir(dir)
	}

	return resolved
}
