package runtimeserver

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	"github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	runtimebootstrap "github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	profilesys "github.com/wwsheng009/ai-agent-runtime/internal/profile"
	profileinput "github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
)

type runtimeConfigPathDisposition string

const (
	runtimeConfigPathHotReload runtimeConfigPathDisposition = "hot_reload"
	runtimeConfigPathRestart   runtimeConfigPathDisposition = "restart"
	runtimeConfigPathInactive  runtimeConfigPathDisposition = "inactive"
)

var (
	hotReloadSkillsRuntimePrefixes = []string{
		"skills_runtime.admin_token",
		"skills_runtime.reindex_cooldown",
		"skills_runtime.read_only",
		"skills_runtime.disable_import",
		"skills_runtime.disable_persist",
		"skills_runtime.disable_reload_ops",
		"skills_runtime.disable_hot_reload_ops",
		"skills_runtime.usage_tracking_enabled",
		"skills_runtime.quota_enabled",
		"skills_runtime.default_max_requests",
		"skills_runtime.default_max_tokens",
		"skills_runtime.quota_policies",
		"skills_runtime.scope_resolver_enabled",
		"skills_runtime.tenant_headers",
		"skills_runtime.project_headers",
		"skills_runtime.user_headers",
		"skills_runtime.role_headers",
		"skills_runtime.jwt_claims_enabled",
		"skills_runtime.jwt_secret",
		"skills_runtime.tenant_claims",
		"skills_runtime.project_claims",
		"skills_runtime.user_claims",
		"skills_runtime.role_claims",
		"skills_runtime.admin_roles",
		"skills_runtime.api_key_scopes",
		// SK-6：disabled_skills 支持热生效（ApplySkillNameFilter 重建注册表）。
		"skills_runtime.disabled_skills",
		"skills_runtime.disabledSkills",
	}
	restartRequiredSkillsRuntimePrefixes = []string{
		"skills_runtime.config_file",
		"skills_runtime.skill_dir",
		"skills_runtime.skill_dirs",
		"skills_runtime.extra_skill_dirs",
		"skills_runtime.usage_ledger_enabled",
	}
	inactiveSkillsRuntimePrefixes = []string{
		"skills_runtime.enabled",
		"skills_runtime.gateway_provider_name",
		"skills_runtime.aicli_skill_exposure_top_k",
		"skills_runtime.aicli_skill_exposure_mode",
	}
	hotReloadProfileSupportPrefixes = []string{
		"profiles",
		"aicli.mcp.config_file",
	}
	hotReloadProviderPrefixes = []string{
		"providers.timeout",
		"providers.max_retries",
		"providers.backoff",
		"providers.headers",
		"providers.proxy",
		"providers.privacy",
		"providers.items",
		"retry",
	}
	// 默认 provider 也要热生效：否则保存后内存 LLMRuntime 仍用旧默认，表现为
	// 「配置页改了 provider，会话页不生效」。
	hotReloadProviderDefaultPrefixes = []string{
		"providers.default_provider",
	}
	hotReloadAgentRoutingPrefixes = []string{
		"aicli.subagents.routing",
		"aicli.teams.routing",
	}
)

type ConfigDocumentHotReloadResult struct {
	AppliedPaths []string
	Warnings     []string
}

type ConfigDocumentHotReloader interface {
	Apply(nextCfg *agentconfig.Config, hotPaths []string) ConfigDocumentHotReloadResult
}

type RuntimeConfigApplyTarget interface {
	SetAICLIConfig(config *agentconfig.Config)
	SetAdminToken(token string)
	SetMutationPolicy(policy runtimeapi.MutationPolicy)
	SetProfileSupport(cfg runtimeapi.ProfileSupportConfig)
	SetRuntimeLogFilePath(path string)
	SetScopeResolverConfig(config runtimeapi.ScopeResolverConfig)
	SetSearchReindexCooldown(cooldown time.Duration)
	SetUsagePolicy(policy runtimeapi.UsagePolicy)
}

type RuntimeConfigHotReloader struct {
	target     RuntimeConfigApplyTarget
	bootstrap  *runtimebootstrap.Manager
	currentCfg *agentconfig.Config
	// postApply 在每次 Apply 后以新配置回调（可为 nil）。宿主用它把 config.yaml
	// 的默认 provider/model 同步进 runtimeManager 快照（actor 回合解析读那里），
	// 否则热重载只更新了 LLMRuntime 展示层、回合层仍用内置 claude-3-5-sonnet。
	postApply func(nextCfg *agentconfig.Config)
}

func NewRuntimeConfigHotReloader(
	target RuntimeConfigApplyTarget,
	currentCfg *agentconfig.Config,
	bootstrap *runtimebootstrap.Manager,
) *RuntimeConfigHotReloader {
	if target == nil && currentCfg == nil && bootstrap == nil {
		return nil
	}
	return &RuntimeConfigHotReloader{
		target:     target,
		bootstrap:  bootstrap,
		currentCfg: currentCfg,
	}
}

func (r *RuntimeConfigHotReloader) Apply(
	nextCfg *agentconfig.Config,
	hotPaths []string,
) ConfigDocumentHotReloadResult {
	result := ConfigDocumentHotReloadResult{}
	if r == nil || nextCfg == nil {
		return result
	}

	hotPaths = uniqueSortedPaths(hotPaths)
	if len(hotPaths) == 0 {
		r.updateCurrentConfig(nextCfg)
		if r.postApply != nil {
			r.postApply(nextCfg)
		}
		return result
	}

	if r.target == nil && r.bootstrap == nil {
		r.updateCurrentConfig(nextCfg)
		if r.postApply != nil {
			r.postApply(nextCfg)
		}
		result.Warnings = append(result.Warnings,
			"runtime 配置已写入磁盘，但当前进程未接入热重载目标；可热重载变更尚未自动应用。")
		return result
	}

	appliedSet := make(map[string]struct{})

	if hasAnyConfigPathPrefix(hotPaths, "log") {
		if r.target == nil {
			result.Warnings = append(result.Warnings,
				"log 配置已保存，但当前进程未接入日志热重载目标。")
		} else if err := logger.InitLogger(&nextCfg.Log); err != nil {
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("log 配置已保存，但热重载日志器失败: %v", err))
		} else {
			r.target.SetRuntimeLogFilePath(strings.TrimSpace(nextCfg.Log.FilePath))
			addMatchingPaths(appliedSet, hotPaths, "log")
		}
	}

	if hasAnyPrefixInSet(hotPaths, hotReloadSkillsRuntimePrefixes) {
		if r.target == nil {
			result.Warnings = append(result.Warnings,
				"skills_runtime 治理策略已保存，但当前进程未接入热重载目标。")
		} else {
			skillsCfg := normalizeSkillsRuntimeConfigForHotReload(nextCfg)
			applySkillsRuntimePoliciesToTarget(r.target, skillsCfg)
			// SK-6：disabled_skills 在 loader 过滤器权威点热生效（清空并重建注册表，
			// 保证解禁也能立即恢复）。bootstrap 未接入时仅提示，不改变既有 applied 语义。
			if r.bootstrap != nil {
				if err := r.bootstrap.ApplySkillNameFilter(
					profileinput.WithDisabledSkills(nil, skillsCfg.DisabledSkillNames()),
				); err != nil {
					result.Warnings = append(result.Warnings,
						fmt.Sprintf("skills_runtime.disabled_skills 热重载失败: %v", err))
				}
			}
			addMatchingPathsForPrefixes(appliedSet, hotPaths, hotReloadSkillsRuntimePrefixes)
		}
	}

	if hasAnyPrefixInSet(hotPaths, hotReloadProfileSupportPrefixes) {
		if r.target == nil {
			result.Warnings = append(result.Warnings,
				"profiles / aicli.mcp 配置已保存，但当前进程未接入热重载目标。")
		} else {
			r.target.SetProfileSupport(buildProfileSupportConfigForHotReload(nextCfg))
			addMatchingPathsForPrefixes(appliedSet, hotPaths, hotReloadProfileSupportPrefixes)
		}
	}

	if hasAnyPrefixInSet(hotPaths, hotReloadProviderPrefixes) {
		if r.bootstrap == nil {
			result.Warnings = append(result.Warnings,
				"provider 配置已保存，但当前进程未接入 provider 热替换目标。")
		} else if err := r.bootstrap.ReloadProviderConfigs(BuildRuntimeProviderConfigs(nextCfg)); err != nil {
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("provider 配置已保存，但热替换 provider 注册表失败: %v", err))
		} else {
			addMatchingPathsForPrefixes(appliedSet, hotPaths, hotReloadProviderPrefixes)
		}
	}

	// 默认 provider 热生效，并跟随该 provider 的 default_model，让「换 provider」
	// 在会话页立刻可用（无需重启 runtime-server）。
	if hasAnyPrefixInSet(hotPaths, hotReloadProviderDefaultPrefixes) {
		if r.bootstrap == nil {
			result.Warnings = append(result.Warnings,
				"providers.default_provider 已保存，但当前进程未接入 provider 热替换目标。")
		} else {
			defaultProvider := strings.TrimSpace(nextCfg.Providers.DefaultProvider)
			if err := r.bootstrap.SetDefaultProvider(defaultProvider); err != nil {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("providers.default_provider 热重载失败: %v", err))
			} else {
				if provider, ok := nextCfg.Providers.Items[defaultProvider]; ok {
					if model := strings.TrimSpace(provider.DefaultModel); model != "" {
						_ = r.bootstrap.SetDefaultModel(model)
					}
				}
				addMatchingPathsForPrefixes(appliedSet, hotPaths, hotReloadProviderDefaultPrefixes)
			}
		}
	}

	if hasAnyPrefixInSet(hotPaths, hotReloadAgentRoutingPrefixes) {
		if r.target == nil {
			result.Warnings = append(result.Warnings,
				"子 Agent / Team 难度路由配置已保存，但当前进程未接入路由热重载目标。")
		} else {
			r.target.SetAICLIConfig(nextCfg)
			addMatchingPathsForPrefixes(appliedSet, hotPaths, hotReloadAgentRoutingPrefixes)
		}
	}

	if pathWarnings := buildRuntimeConfigPathWarnings(nextCfg, hotPaths); len(pathWarnings) > 0 {
		result.Warnings = append(result.Warnings, pathWarnings...)
	}

	r.updateCurrentConfig(nextCfg)
	result.AppliedPaths = mapKeysSorted(appliedSet)
	if r.postApply != nil {
		r.postApply(nextCfg)
	}
	return result
}

// SetPostApplyCallback 注册 Apply 之后的同步回调（热重载器同时服务 config
// document API 保存与外部文件轮询两条路径，回调只挂一次即全覆盖）。
func (r *RuntimeConfigHotReloader) SetPostApplyCallback(callback func(*agentconfig.Config)) {
	if r == nil {
		return
	}
	r.postApply = callback
}

func (r *RuntimeConfigHotReloader) updateCurrentConfig(nextCfg *agentconfig.Config) {
	if r == nil || r.currentCfg == nil || nextCfg == nil {
		return
	}
	*r.currentCfg = *nextCfg
}

func analyzeConfigDocumentRuntimeImpact(
	current interface{},
	next interface{},
) *runtimeapi.ConfigDocumentRuntimeImpact {
	changedSet := make(map[string]struct{})
	collectConfigDocumentChangedPaths("", current, next, changedSet)
	changedPaths := mapKeysSorted(changedSet)
	if len(changedPaths) == 0 {
		return nil
	}

	impact := &runtimeapi.ConfigDocumentRuntimeImpact{
		ChangedPaths: changedPaths,
	}
	for _, path := range changedPaths {
		switch classifyConfigDocumentPath(path) {
		case runtimeConfigPathHotReload:
			impact.HotReloadPaths = append(impact.HotReloadPaths, path)
		case runtimeConfigPathRestart:
			impact.RestartRequiredPaths = append(impact.RestartRequiredPaths, path)
		default:
			impact.InactivePaths = append(impact.InactivePaths, path)
		}
	}
	return impact
}

func collectConfigDocumentChangedPaths(
	path string,
	current interface{},
	next interface{},
	changed map[string]struct{},
) {
	if reflect.DeepEqual(current, next) {
		return
	}

	currentMap, currentIsMap := current.(map[string]interface{})
	nextMap, nextIsMap := next.(map[string]interface{})
	if currentIsMap && nextIsMap {
		keys := make(map[string]struct{}, len(currentMap)+len(nextMap))
		for key := range currentMap {
			keys[key] = struct{}{}
		}
		for key := range nextMap {
			keys[key] = struct{}{}
		}
		for _, key := range mapKeysSorted(keys) {
			childPath := joinConfigPath(path, key)
			collectConfigDocumentChangedPaths(childPath, currentMap[key], nextMap[key], changed)
		}
		return
	}

	_, currentIsList := current.([]interface{})
	_, nextIsList := next.([]interface{})
	if currentIsList && nextIsList {
		recordChangedPath(path, changed)
		return
	}

	recordChangedPath(path, changed)
}

func recordChangedPath(path string, changed map[string]struct{}) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "$"
	}
	changed[path] = struct{}{}
}

func joinConfigPath(prefix, key string) string {
	if strings.TrimSpace(prefix) == "" {
		return key
	}
	return prefix + "." + key
}

func classifyConfigDocumentPath(path string) runtimeConfigPathDisposition {
	path = strings.TrimSpace(path)
	if path == "" || path == "$" {
		return runtimeConfigPathRestart
	}

	if hasAnyConfigPathPrefix([]string{path}, "log") {
		return runtimeConfigPathHotReload
	}
	if hasAnyPrefixInSet([]string{path}, hotReloadProfileSupportPrefixes) {
		return runtimeConfigPathHotReload
	}
	if hasAnyPrefixInSet([]string{path}, hotReloadSkillsRuntimePrefixes) {
		return runtimeConfigPathHotReload
	}
	if hasAnyPrefixInSet([]string{path}, hotReloadProviderPrefixes) {
		return runtimeConfigPathHotReload
	}
	if hasAnyPrefixInSet([]string{path}, hotReloadProviderDefaultPrefixes) {
		return runtimeConfigPathHotReload
	}
	if hasAnyPrefixInSet([]string{path}, hotReloadAgentRoutingPrefixes) {
		return runtimeConfigPathHotReload
	}
	if hasAnyPrefixInSet([]string{path}, inactiveSkillsRuntimePrefixes) {
		return runtimeConfigPathInactive
	}
	if hasAnyPrefixInSet([]string{path}, restartRequiredSkillsRuntimePrefixes) {
		return runtimeConfigPathRestart
	}

	if hasConfigPathPrefix(path, "server.host") || hasConfigPathPrefix(path, "server.port") {
		return runtimeConfigPathRestart
	}
	if hasConfigPathPrefix(path, "skills_runtime") {
		return runtimeConfigPathRestart
	}
	if classifyProviderItemPath(path) != runtimeConfigPathInactive {
		return classifyProviderItemPath(path)
	}

	switch topLevelConfigPath(path) {
	case "aicli",
		"auth",
		"circuit_breaker",
		"concurrency",
		"database",
		"monitor",
		"provider_groups",
		"provider_queue",
		"providers",
		"resource_manager",
		"retry",
		"routing",
		"transformer",
		"websocket":
		return runtimeConfigPathInactive
	default:
		return runtimeConfigPathInactive
	}
}

func classifyProviderItemPath(path string) runtimeConfigPathDisposition {
	parts := strings.Split(path, ".")
	if len(parts) < 3 || parts[0] != "providers" || parts[1] != "items" {
		return runtimeConfigPathInactive
	}
	if len(parts) == 3 {
		return runtimeConfigPathHotReload
	}

	fieldPath := strings.Join(parts[3:], ".")
	switch {
	case hasConfigPathPrefix(fieldPath, "enabled"),
		hasConfigPathPrefix(fieldPath, "type"),
		hasConfigPathPrefix(fieldPath, "protocol"),
		hasConfigPathPrefix(fieldPath, "codex"),
		hasConfigPathPrefix(fieldPath, "privacy"),
		hasConfigPathPrefix(fieldPath, "session_title"),
		hasConfigPathPrefix(fieldPath, "model_capabilities"),
		hasConfigPathPrefix(fieldPath, "compact_session_version"),
		hasConfigPathPrefix(fieldPath, "base_url"),
		hasConfigPathPrefix(fieldPath, "api_key"),
		hasConfigPathPrefix(fieldPath, "api_keys"),
		hasConfigPathPrefix(fieldPath, "default_model"),
		hasConfigPathPrefix(fieldPath, "supported_models"),
		hasConfigPathPrefix(fieldPath, "headers"),
		hasConfigPathPrefix(fieldPath, "header_mappings"),
		hasConfigPathPrefix(fieldPath, "header_mapping_rules"),
		hasConfigPathPrefix(fieldPath, "model_mappings"),
		hasConfigPathPrefix(fieldPath, "timeout"):
		return runtimeConfigPathHotReload
	default:
		return runtimeConfigPathInactive
	}
}

func buildConfigDocumentWarnings(
	impact *runtimeapi.ConfigDocumentRuntimeImpact,
	appliedPaths []string,
	applyWarnings []string,
) []string {
	warnings := make([]string, 0, 4+len(applyWarnings))
	if impact == nil {
		warnings = append(warnings,
			"保存时会按变更路径区分为即时热重载、需重启和当前进程未使用三类。")
		warnings = append(warnings,
			"providers.items.*、providers.headers、providers.timeout、providers.max_retries、providers.backoff、retry.* 会同步刷新运行中 provider 注册表。")
		warnings = append(warnings,
			"skills_runtime、log、profiles、aicli.mcp 以及子 Agent / Team 难度路由配置会在当前进程内即时应用。")
		return warnings
	}

	if len(appliedPaths) > 0 {
		warnings = append(warnings,
			fmt.Sprintf("以下变更已即时应用到当前 runtime-server 进程: %s",
				strings.Join(appliedPaths, ", ")))
	}
	if len(impact.RestartRequiredPaths) > 0 {
		warnings = append(warnings,
			fmt.Sprintf("以下变更仍需重启 runtime-server 才会生效: %s",
				strings.Join(impact.RestartRequiredPaths, ", ")))
	}
	if len(impact.InactivePaths) > 0 {
		warnings = append(warnings,
			fmt.Sprintf("以下变更当前不会影响 runtime-server 进程: %s",
				strings.Join(impact.InactivePaths, ", ")))
	}
	warnings = append(warnings, applyWarnings...)
	return warnings
}

func buildRuntimeConfigPathWarnings(cfg *agentconfig.Config, hotPaths []string) []string {
	if cfg == nil || len(hotPaths) == 0 {
		return nil
	}

	warnings := make([]string, 0, 4)
	addWarning := func(label, path string) {
		if len(warnings) >= 4 {
			return
		}
		if warning := buildRuntimeConfigPathWarning(label, path); warning != "" {
			warnings = append(warnings, warning)
		}
	}

	if hasAnyPrefixInSet(hotPaths, restartRequiredSkillsRuntimePrefixes) && cfg.SkillsRuntime != nil {
		addWarning("skills_runtime.config_file", cfg.SkillsRuntime.ConfigFile)
		addWarning("skills_runtime.skill_dir", cfg.SkillsRuntime.SkillDir)
		for index, path := range cfg.SkillsRuntime.SkillDirs {
			if len(warnings) >= 4 {
				break
			}
			addWarning(fmt.Sprintf("skills_runtime.skill_dirs[%d]", index), path)
		}
		for index, path := range cfg.SkillsRuntime.ExtraSkillDirs {
			if len(warnings) >= 4 {
				break
			}
			addWarning(fmt.Sprintf("skills_runtime.extra_skill_dirs[%d]", index), path)
		}
	}

	if hasAnyConfigPathPrefix(hotPaths, "aicli.mcp.config_file") && cfg.AICLI != nil && cfg.AICLI.MCP != nil {
		addWarning("aicli.mcp.config_file", cfg.AICLI.MCP.ConfigFile)
	}

	return warnings
}

func buildRuntimeConfigPathWarning(label, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}

	detail := ResolveUpwardPathDetail(path)
	if strings.TrimSpace(detail.Resolved) != "" {
		return ""
	}
	if len(detail.Candidates) == 0 {
		return fmt.Sprintf("%s 路径不存在: %s", label, path)
	}
	return fmt.Sprintf(
		"%s 路径不存在: %s，可能的候选路径: %s",
		label,
		path,
		strings.Join(detail.Candidates, ", "),
	)
}

func applySkillsRuntimePoliciesToTarget(
	target RuntimeConfigApplyTarget,
	cfg *agentconfig.SkillsRuntimeConfig,
) {
	if target == nil || cfg == nil {
		return
	}

	target.SetAdminToken(cfg.AdminToken)
	target.SetSearchReindexCooldown(cfg.ReindexCooldown)
	target.SetMutationPolicy(runtimeapi.MutationPolicy{
		ReadOnly:         cfg.ReadOnly,
		DisableImport:    cfg.DisableImport,
		DisablePersist:   cfg.DisablePersist,
		DisableReloadOps: cfg.DisableReloadOps,
		DisableHotReload: cfg.DisableHotReloadOps,
	})
	target.SetUsagePolicy(runtimeapi.UsagePolicy{
		TrackingEnabled:    cfg.UsageTrackingEnabled,
		QuotaEnabled:       cfg.QuotaEnabled,
		DefaultMaxRequests: cfg.DefaultMaxRequests,
		DefaultMaxTokens:   cfg.DefaultMaxTokens,
		TenantQuotas:       buildSkillsUsageQuotaLimitsForHotReload(cfg.QuotaPolicies.Tenants),
		ProjectQuotas:      buildSkillsUsageQuotaLimitsForHotReload(cfg.QuotaPolicies.Projects),
		UserQuotas:         buildSkillsUsageQuotaLimitsForHotReload(cfg.QuotaPolicies.Users),
	})
	target.SetScopeResolverConfig(runtimeapi.ScopeResolverConfig{
		Enabled:          cfg.ScopeResolverEnabled,
		TenantHeaders:    append([]string(nil), cfg.TenantHeaders...),
		ProjectHeaders:   append([]string(nil), cfg.ProjectHeaders...),
		WorkspaceHeaders: append([]string(nil), cfg.WorkspaceHeaders...),
		UserHeaders:      append([]string(nil), cfg.UserHeaders...),
		RoleHeaders:      append([]string(nil), cfg.RoleHeaders...),
		JWTClaimsEnabled: cfg.JWTClaimsEnabled,
		JWTSecret:        strings.TrimSpace(cfg.JWTSecret),
		TenantClaims:     append([]string(nil), cfg.TenantClaims...),
		ProjectClaims:    append([]string(nil), cfg.ProjectClaims...),
		WorkspaceClaims:  append([]string(nil), cfg.WorkspaceClaims...),
		UserClaims:       append([]string(nil), cfg.UserClaims...),
		RoleClaims:       append([]string(nil), cfg.RoleClaims...),
		AdminRoles:       append([]string(nil), cfg.AdminRoles...),
		APIKeyScopes:     buildSkillsScopeBindingsForHotReload(cfg.APIKeyScopes),
	})
}

func buildProfileSupportConfigForHotReload(cfg *agentconfig.Config) runtimeapi.ProfileSupportConfig {
	skillsCfg := normalizeSkillsRuntimeConfigForHotReload(cfg)
	return runtimeapi.ProfileSupportConfig{
		Registry:          profilesys.NewRegistryFromProfilesConfig(cfg.Profiles),
		DefaultProfile:    defaultProfileForHotReload(cfg),
		GlobalRuntimePath: strings.TrimSpace(skillsCfg.ConfigFile),
		GlobalMCPPath:     configuredMCPConfigPathForHotReload(cfg),
		GlobalSkillDirs:   allConfiguredSkillDirsForHotReload(skillsCfg),
	}
}

func normalizeSkillsRuntimeConfigForHotReload(cfg *agentconfig.Config) *agentconfig.SkillsRuntimeConfig {
	skillsCfg := &agentconfig.SkillsRuntimeConfig{}
	if cfg != nil && cfg.SkillsRuntime != nil {
		*skillsCfg = *cfg.SkillsRuntime
	}

	skillsCfg.ConfigFile = aiclipaths.ResolveRuntimeConfigBootstrapPath(
		skillsCfg.ConfigFile,
	)
	if strings.TrimSpace(skillsCfg.SkillDir) == "" {
		skillsCfg.SkillDir = "./.agents/skills"
	}
	if strings.TrimSpace(skillsCfg.GatewayProviderName) == "" {
		skillsCfg.GatewayProviderName = "gateway"
	}
	if skillsCfg.ReindexCooldown <= 0 {
		skillsCfg.ReindexCooldown = 30 * time.Second
	}
	if len(skillsCfg.TenantHeaders) == 0 {
		skillsCfg.TenantHeaders = []string{"X-Skills-Tenant", "X-Skills-Auth-Tenant", "X-Tenant-ID", "X-Authenticated-Tenant"}
	}
	if len(skillsCfg.ProjectHeaders) == 0 {
		skillsCfg.ProjectHeaders = []string{"X-Skills-Project", "X-Skills-Auth-Project", "X-Project-ID", "X-Authenticated-Project"}
	}
	if len(skillsCfg.UserHeaders) == 0 {
		skillsCfg.UserHeaders = []string{"X-Skills-User", "X-Skills-Auth-User", "X-User-ID", "X-Authenticated-User"}
	}
	if len(skillsCfg.RoleHeaders) == 0 {
		skillsCfg.RoleHeaders = []string{"X-Skills-Role", "X-Skills-Auth-Role", "X-Role", "X-Authenticated-Role"}
	}
	if len(skillsCfg.TenantClaims) == 0 {
		skillsCfg.TenantClaims = []string{"tenant_id", "tenant", "tid"}
	}
	if len(skillsCfg.ProjectClaims) == 0 {
		skillsCfg.ProjectClaims = []string{"project_id", "project", "pid"}
	}
	if len(skillsCfg.UserClaims) == 0 {
		skillsCfg.UserClaims = []string{"user_id", "user", "uid", "sub"}
	}
	if len(skillsCfg.RoleClaims) == 0 {
		skillsCfg.RoleClaims = []string{"role", "roles"}
	}
	skillsCfg.ConfigFile = ResolveUpwardPath(skillsCfg.ConfigFile)
	if ensured, err := skill.EnsureSkillDirs([]string{ResolveUpwardPath(skillsCfg.SkillDir)}); err == nil && len(ensured) > 0 {
		skillsCfg.SkillDir = ensured[0]
	}
	if ensured, err := skill.EnsureSkillDirs(ResolveUpwardPaths(skillsCfg.SkillDirs)); err == nil {
		skillsCfg.SkillDirs = ensured
	}
	if ensured, err := skill.EnsureSkillDirs(ResolveUpwardPaths(skillsCfg.ExtraSkillDirs)); err == nil {
		skillsCfg.ExtraSkillDirs = ensured
	}
	return skillsCfg
}

func configuredMCPConfigPathForHotReload(cfg *agentconfig.Config) string {
	if cfg == nil || cfg.AICLI == nil {
		return ""
	}
	// Keep hot reload aligned with the startup path: both must resolve MCP
	// config through the same ./.aicli > ~/.aicli > override > upward search
	// order, otherwise a reload silently switches the effective MCP file.
	// An unset aicli.mcp.config_file is discovery mode, so a workspace
	// ./.aicli/mcp.yaml is honoured without extra configuration.
	return aiclipaths.ResolveMCPConfigPath(agentconfig.EffectiveAICLIMCPConfigFile(cfg))
}

func defaultProfileForHotReload(cfg *agentconfig.Config) string {
	if cfg == nil || cfg.Profiles == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Profiles.DefaultProfile)
}

func allConfiguredSkillDirsForHotReload(cfg *agentconfig.SkillsRuntimeConfig) []string {
	if cfg == nil {
		return nil
	}
	result := make([]string, 0, 1+len(cfg.SkillDirs)+len(cfg.ExtraSkillDirs))
	if trimmed := strings.TrimSpace(cfg.SkillDir); trimmed != "" {
		result = append(result, trimmed)
	}
	result = append(result, resolvedExtraSkillDirsForHotReload(cfg)...)
	return result
}

func resolvedExtraSkillDirsForHotReload(cfg *agentconfig.SkillsRuntimeConfig) []string {
	if cfg == nil {
		return nil
	}
	seen := make(map[string]struct{})
	dirs := make([]string, 0, len(cfg.SkillDirs)+len(cfg.ExtraSkillDirs))
	addDir := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || value == strings.TrimSpace(cfg.SkillDir) {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		dirs = append(dirs, value)
	}
	for _, dir := range cfg.SkillDirs {
		addDir(dir)
	}
	for _, dir := range cfg.ExtraSkillDirs {
		addDir(dir)
	}
	// 与启动路径（cmd/runtime-server resolvedExtraSkillDirs）同口径：Codex 兼容
	// 发现无条件参与，用户级标准安装位不依赖 skills_runtime.config_file——该键
	// 只是显式覆盖指针，不是发现开关。否则热重载后的技能面会把启动时装载的
	// 用户级目录悄悄丢掉。解析与锚点统一走 aiclipaths 共享入口。
	resolvedConfigFile := ResolveUpwardPath(
		aiclipaths.ResolveRuntimeConfigFilePath(cfg.ConfigFile))
	anchorDir := aiclipaths.ResolveRuntimeConfigAnchorPath(resolvedConfigFile)
	for _, dir := range skill.DiscoverCodexCompatibleSkillDirs(anchorDir, resolvedConfigFile) {
		addDir(dir)
	}
	return dirs
}

func buildSkillsUsageQuotaLimitsForHotReload(
	configured map[string]agentconfig.SkillsRuntimeQuotaLimit,
) map[string]runtimeapi.UsageQuotaLimit {
	if len(configured) == 0 {
		return nil
	}
	limits := make(map[string]runtimeapi.UsageQuotaLimit, len(configured))
	for key, value := range configured {
		limits[key] = runtimeapi.UsageQuotaLimit{
			MaxRequests: value.MaxRequests,
			MaxTokens:   value.MaxTokens,
		}
	}
	return limits
}

func buildSkillsScopeBindingsForHotReload(
	configured map[string]agentconfig.SkillsRuntimeScopeBinding,
) map[string]runtimeapi.UsageScope {
	if len(configured) == 0 {
		return nil
	}
	bindings := make(map[string]runtimeapi.UsageScope, len(configured))
	for key, value := range configured {
		bindings[key] = runtimeapi.UsageScope{
			TenantID:    value.TenantID,
			ProjectID:   value.ProjectID,
			WorkspaceID: value.WorkspaceID,
			UserID:      value.UserID,
		}
	}
	return bindings
}

func hasAnyPrefixInSet(paths []string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if hasAnyConfigPathPrefix(paths, prefix) {
			return true
		}
	}
	return false
}

func hasAnyConfigPathPrefix(paths []string, prefix string) bool {
	for _, path := range paths {
		if hasConfigPathPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func hasConfigPathPrefix(path string, prefix string) bool {
	path = strings.TrimSpace(path)
	prefix = strings.TrimSpace(prefix)
	if path == "" || prefix == "" {
		return false
	}
	return path == prefix || strings.HasPrefix(path, prefix+".")
}

func addMatchingPaths(target map[string]struct{}, paths []string, prefix string) {
	for _, path := range paths {
		if hasConfigPathPrefix(path, prefix) {
			target[path] = struct{}{}
		}
	}
}

func addMatchingPathsForPrefixes(target map[string]struct{}, paths []string, prefixes []string) {
	for _, prefix := range prefixes {
		addMatchingPaths(target, paths, prefix)
	}
}

func topLevelConfigPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	index := strings.IndexByte(path, '.')
	if index < 0 {
		return path
	}
	return path[:index]
}

func uniqueSortedPaths(paths []string) []string {
	set := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		set[path] = struct{}{}
	}
	return mapKeysSorted(set)
}

func mapKeysSorted[T any](values map[string]T) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
