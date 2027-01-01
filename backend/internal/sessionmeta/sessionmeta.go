package sessionmeta

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const (
	ProviderName             = "provider_name"
	ProviderProtocol         = "provider_protocol"
	Model                    = "model"
	ReasoningEffort          = "reasoning_effort"
	ApprovalReuse            = "approval_reuse"
	Stream                   = "stream"
	FastMode                 = "fast_mode"
	DisableTools             = "disable_tools"
	DebugMode                = "debug_mode"
	ProfileRef               = "profile_ref"
	ProfileName              = "profile_name"
	ProfileAgent             = "profile_agent"
	ProfileRoot              = "profile_root"
	WorkspacePath            = "workspace_path"
	ConfigFile               = "config_file"
	Client                   = "client"
	Entrypoint               = "entrypoint"
	MessageCount             = "message_count"
	TokenCount               = "token_count"
	InputTokenCount          = "input_token_count"
	OutputTokenCount         = "output_token_count"
	ContextTokenCount        = "context_token_count"
	ContextWindowCount       = "context_window_token_count"
	TurnContextCount         = "turn_context_token_count"
	PermissionMode           = "permission_mode"
	ActiveTeamID             = "active_team_id"
	ActiveTeamAgentID        = "active_team_agent_id"
	ActiveTeamTaskID         = "active_team_task_id"
	SelectedAgent            = "selected_agent_target"
	RequestedProvider        = "requested_provider"
	EffectiveProvider        = "effective_provider"
	RequestedModel           = "requested_model"
	EffectiveModel           = "effective_model"
	RequestedReasoningEffort = "requested_reasoning_effort"
	EffectiveReasoningEffort = "effective_reasoning_effort"
	RequestedPermissionMode  = "requested_permission_mode"
	EffectivePermissionMode  = "effective_permission_mode"
	// UsageTenantID / UsageProjectID anchor the request usage scope on the
	// session so a durable actor rebuild resolves the same profile/runtime
	// config as the request-scoped direct path. User identity is already the
	// session owner (chat.Session.UserID).
	UsageTenantID    = "usage_tenant_id"
	UsageProjectID   = "usage_project_id"
	UsageWorkspaceID = "usage_workspace_id"
	RouteWarnings    = "route_warnings"
	FallbackUsed     = "fallback_used"
	FallbackReason   = "fallback_reason"
	// EnvironmentContextBlock is the session-frozen rendered <environment_context>
	// block. It is captured once (session create / first ensure) and reused so
	// multi-turn history is not rewritten when host PATH/date facts change.
	EnvironmentContextBlock = "environment_context_block"
	// WorkspaceInstructions freezes the AGENTS.md portion of the user prefix.
	// An empty string means the initial workspace had no instructions.
	WorkspaceInstructions = "workspace_instructions"
	// EnvironmentCapabilityGuidance is the session-frozen measured capability
	// guidance text embedded in shell guidance.
	EnvironmentCapabilityGuidance = "environment_capability_guidance"
	// EnvironmentProbedAt records when the session environment snapshot was frozen.
	EnvironmentProbedAt = "environment_probed_at"
	// EnvironmentValues is the session-frozen structured environment facts map
	// (os/shell/date/commands) used by request summaries without re-probing.
	EnvironmentValues = "environment_values"
	// SystemPromptFrozen is the session-frozen outbound system prompt anchored by
	// the first prepare run. Provider prompt caching requires the instruction
	// head (messages[0]) to stay byte-identical for the whole session, so the
	// composed prompt is captured once and reused instead of being re-derived on
	// every turn (a later workspace-root resolution or snapshot change must not
	// silently rewrite the cached prefix).
	SystemPromptFrozen = "system_prompt_frozen"
	// SystemPromptContractVersion identifies the coordination/prompt contract
	// that produced SystemPromptFrozen. A session frozen under an older contract
	// must not keep injecting obsolete tool guidance after the runtime migrates
	// its coordination model (for example supervision ledger -> mailbox v2).
	SystemPromptContractVersion = "system_prompt_contract_version"
	// CurrentSystemPromptContractVersion must be bumped whenever the frozen
	// instruction head can no longer be interpreted by the current runtime.
	CurrentSystemPromptContractVersion = "session-user-context-v1"

	// LaunchArgs 是本次启动进程传入的「可重放」旗标 token（已剔除会话目标、
	// 一次性输入与敏感值）。会话列表要能在另一个终端里以同样的启动参数重新
	// 打开同一个会话，靠的就是这一份（见 cmd/aicli/commands/launch_invocation.go）。
	LaunchArgs = "launch_args"
	// LaunchArgv 是用户原始调用参数（含子命令，敏感值已脱敏为 ***），只用于
	// 展示与审计：它不做「可重放」保证，重放一律走 LaunchArgs。
	LaunchArgv = "launch_argv"
	// LaunchCommand 是给人类复制粘贴的单行启动命令（含 aicli 与实参会话 ID）。
	LaunchCommand = "launch_command"
	// LaunchCwd/LaunchBinary 记录启动时的工作目录与可执行文件路径：新终端必须
	// 在同一个工作目录里启动，否则会话的工作区锚点会漂移。
	LaunchCwd    = "launch_cwd"
	LaunchBinary = "launch_binary"
	// LaunchEntry 是启动子命令（chat|resume|acp|exec…），决定重放时用哪个入口。
	LaunchEntry = "launch_entry"
	// LaunchInstance 是进程实例标识（pid+启动纳秒），用于同一进程内多次 sync
	// 时幂等覆盖而不是把启动记录重复累积进 LaunchHistory。
	LaunchInstance   = "launch_instance"
	LaunchRecordedAt = "launch_recorded_at"
	// LaunchHistory 是有界的历次启动记录（最新在前），供会话列表详情展示。
	LaunchHistory = "launch_history"

	LegacyAICLIProviderName       = "aicli_provider_name"
	LegacyAICLIProviderProtocol   = "aicli_protocol"
	LegacyAICLIModel              = "aicli_model"
	LegacyAICLIReasoningEffort    = "aicli_reasoning_effort"
	LegacyAICLIApprovalReuse      = "aicli_approval_reuse"
	LegacyAICLIStream             = "aicli_stream"
	LegacyAICLIFastMode           = "aicli_fast_mode"
	LegacyAICLIDisableTools       = "aicli_disable_tools"
	LegacyAICLIDebugMode          = "aicli_debug_mode"
	LegacyAICLIMessageCount       = "aicli_message_count"
	LegacyAICLIProfileName        = "aicli_profile_name"
	LegacyAICLIProfileAgent       = "aicli_profile_agent"
	LegacyAICLIProfileRoot        = "aicli_profile_root"
	LegacyAICLITokenCount         = "aicli_token_count"
	LegacyAICLIInputTokenCount    = "aicli_input_token_count"
	LegacyAICLIOutputTokenCount   = "aicli_output_token_count"
	LegacyAICLIContextTokenCount  = "aicli_context_token_count"
	LegacyAICLIContextWindowCount = "aicli_context_window_token_count"
	LegacyAICLITurnContextCount   = "aicli_turn_context_token_count"
	LegacyAICLIPermissionMode     = "aicli_permission_mode"
	LegacyAICLIActiveTeamID       = "aicli_active_team_id"
	LegacyAICLIActiveTeamAgentID  = "aicli_active_team_agent_id"
	LegacyAICLIActiveTeamTaskID   = "aicli_active_task_id"
	LegacyAICLISelectedAgent      = "aicli_selected_agent_target"
	LegacyAICLIConfigFile         = "aicli_config_file"
	// LegacyAICLIRoutingOverride 是会话级 Agent 路由覆盖（方案 §3.4）：
	// JSON 字符串形式的 AICLISessionRoutingOverride，随会话 metadata 持久化。
	LegacyAICLIRoutingOverride = "aicli_routing_override"

	LegacyAICLILaunchArgs       = "aicli_launch_args"
	LegacyAICLILaunchArgv       = "aicli_launch_argv"
	LegacyAICLILaunchCommand    = "aicli_launch_command"
	LegacyAICLILaunchCwd        = "aicli_launch_cwd"
	LegacyAICLILaunchBinary     = "aicli_launch_binary"
	LegacyAICLILaunchEntry      = "aicli_launch_entry"
	LegacyAICLILaunchInstance   = "aicli_launch_instance"
	LegacyAICLILaunchRecordedAt = "aicli_launch_recorded_at"
	LegacyAICLILaunchHistory    = "aicli_launch_history"

	LegacyAPIProfileReference = "profile_reference"
)

var legacyToCanonical = map[string]string{
	LegacyAICLIProviderName:       ProviderName,
	LegacyAICLIProviderProtocol:   ProviderProtocol,
	LegacyAICLIModel:              Model,
	LegacyAICLIReasoningEffort:    ReasoningEffort,
	LegacyAICLIApprovalReuse:      ApprovalReuse,
	LegacyAICLIStream:             Stream,
	LegacyAICLIFastMode:           FastMode,
	LegacyAICLIDisableTools:       DisableTools,
	LegacyAICLIDebugMode:          DebugMode,
	LegacyAICLIMessageCount:       MessageCount,
	LegacyAICLIProfileName:        ProfileName,
	LegacyAICLIProfileAgent:       ProfileAgent,
	LegacyAICLIProfileRoot:        ProfileRoot,
	LegacyAICLITokenCount:         TokenCount,
	LegacyAICLIInputTokenCount:    InputTokenCount,
	LegacyAICLIOutputTokenCount:   OutputTokenCount,
	LegacyAICLIContextTokenCount:  ContextTokenCount,
	LegacyAICLIContextWindowCount: ContextWindowCount,
	LegacyAICLITurnContextCount:   TurnContextCount,
	LegacyAICLIPermissionMode:     PermissionMode,
	LegacyAICLIActiveTeamID:       ActiveTeamID,
	LegacyAICLIActiveTeamAgentID:  ActiveTeamAgentID,
	LegacyAICLIActiveTeamTaskID:   ActiveTeamTaskID,
	LegacyAICLISelectedAgent:      SelectedAgent,
	LegacyAICLIConfigFile:         ConfigFile,
	LegacyAICLILaunchArgs:         LaunchArgs,
	LegacyAICLILaunchArgv:         LaunchArgv,
	LegacyAICLILaunchCommand:      LaunchCommand,
	LegacyAICLILaunchCwd:          LaunchCwd,
	LegacyAICLILaunchBinary:       LaunchBinary,
	LegacyAICLILaunchEntry:        LaunchEntry,
	LegacyAICLILaunchInstance:     LaunchInstance,
	LegacyAICLILaunchRecordedAt:   LaunchRecordedAt,
	LegacyAICLILaunchHistory:      LaunchHistory,
	LegacyAPIProfileReference:     ProfileRef,
}

var canonicalToLegacy = map[string][]string{
	ProviderName:       {LegacyAICLIProviderName},
	ProviderProtocol:   {LegacyAICLIProviderProtocol},
	Model:              {LegacyAICLIModel},
	ReasoningEffort:    {LegacyAICLIReasoningEffort},
	ApprovalReuse:      {LegacyAICLIApprovalReuse},
	Stream:             {LegacyAICLIStream},
	FastMode:           {LegacyAICLIFastMode},
	DisableTools:       {LegacyAICLIDisableTools},
	DebugMode:          {LegacyAICLIDebugMode},
	MessageCount:       {LegacyAICLIMessageCount},
	ProfileRef:         {LegacyAPIProfileReference},
	ProfileName:        {LegacyAICLIProfileName},
	ProfileAgent:       {LegacyAICLIProfileAgent},
	ProfileRoot:        {LegacyAICLIProfileRoot},
	TokenCount:         {LegacyAICLITokenCount},
	InputTokenCount:    {LegacyAICLIInputTokenCount},
	OutputTokenCount:   {LegacyAICLIOutputTokenCount},
	ContextTokenCount:  {LegacyAICLIContextTokenCount},
	ContextWindowCount: {LegacyAICLIContextWindowCount},
	TurnContextCount:   {LegacyAICLITurnContextCount},
	PermissionMode:     {LegacyAICLIPermissionMode},
	ActiveTeamID:       {LegacyAICLIActiveTeamID},
	ActiveTeamAgentID:  {LegacyAICLIActiveTeamAgentID},
	ActiveTeamTaskID:   {LegacyAICLIActiveTeamTaskID},
	SelectedAgent:      {LegacyAICLISelectedAgent},
	ConfigFile:         {LegacyAICLIConfigFile},
	LaunchArgs:         {LegacyAICLILaunchArgs},
	LaunchArgv:         {LegacyAICLILaunchArgv},
	LaunchCommand:      {LegacyAICLILaunchCommand},
	LaunchCwd:          {LegacyAICLILaunchCwd},
	LaunchBinary:       {LegacyAICLILaunchBinary},
	LaunchEntry:        {LegacyAICLILaunchEntry},
	LaunchInstance:     {LegacyAICLILaunchInstance},
	LaunchRecordedAt:   {LegacyAICLILaunchRecordedAt},
	LaunchHistory:      {LegacyAICLILaunchHistory},
}

func CanonicalKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if canonical := legacyToCanonical[key]; canonical != "" {
		return canonical
	}
	return key
}

func CandidateKeys(key string) []string {
	canonical := CanonicalKey(key)
	if canonical == "" {
		return nil
	}
	keys := []string{canonical}
	for _, legacy := range canonicalToLegacy[canonical] {
		if legacy != "" && legacy != canonical {
			keys = append(keys, legacy)
		}
	}
	if key != canonical {
		found := false
		for _, candidate := range keys {
			if candidate == key {
				found = true
				break
			}
		}
		if !found {
			keys = append(keys, key)
		}
	}
	return keys
}

func Set(ctx map[string]interface{}, key string, value interface{}, legacyKeys ...string) {
	if ctx == nil {
		return
	}
	key = CanonicalKey(key)
	if key == "" {
		return
	}
	ctx[key] = value
	for _, legacy := range legacyKeys {
		legacy = strings.TrimSpace(legacy)
		if legacy == "" || legacy == key {
			continue
		}
		ctx[legacy] = value
	}
}

func Delete(ctx map[string]interface{}, key string, legacyKeys ...string) {
	if ctx == nil {
		return
	}
	keys := CandidateKeys(key)
	keys = append(keys, legacyKeys...)
	for _, candidate := range keys {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" {
			delete(ctx, candidate)
		}
	}
}

// SystemPromptContractCurrent reports whether the frozen prompt was produced by
// the running coordination contract. Missing/legacy versions are stale.
func SystemPromptContractCurrent(ctx map[string]interface{}) bool {
	return strings.EqualFold(strings.TrimSpace(String(ctx, SystemPromptContractVersion)), CurrentSystemPromptContractVersion)
}

// profileBindingKeys 是随会话持久化的 profile 绑定键及其 legacy 别名：
// 引用（canonical profile_ref + API legacy profile_reference）、名称、代理、根目录。
var profileBindingKeys = []struct {
	canonical string
	legacy    string
}{
	{ProfileRef, LegacyAPIProfileReference},
	{ProfileName, LegacyAICLIProfileName},
	{ProfileAgent, LegacyAICLIProfileAgent},
	{ProfileRoot, LegacyAICLIProfileRoot},
}

// CopyProfileBinding 把 src 的 profile 绑定快照进 dst（FR-9/D8：spawn 子会话在装配点
// 继承父会话的 profile 绑定）。
//
// 语义：
//   - 只复制非空值；src 未绑定 profile 时 dst 保持不变、不写任何键，保证未引入
//     profile 的路径「不声明 = 零变化」（NFR-1）。
//   - dst 指向 nil map 时按需初始化（调用方直接传 &session.Metadata.Context 即可）。
//   - 快照而非动态引用：父会话之后切换 profile 不追溯已有子代理。
//   - 复制的是父级绑定本身，子会话是否收窄仍由子 agentdef 叠加层决定
//     （applyAPIChildAgentdefToolPolicy / applyLocalChildAgentdefToolPolicy）。
//
// 返回是否发生了写入。
func CopyProfileBinding(dst *map[string]interface{}, src map[string]interface{}) bool {
	if dst == nil || len(src) == 0 {
		return false
	}
	changed := false
	for _, binding := range profileBindingKeys {
		value := String(src, binding.canonical)
		if value == "" {
			continue
		}
		if String(*dst, binding.canonical) == value {
			continue
		}
		if *dst == nil {
			*dst = make(map[string]interface{}, len(profileBindingKeys))
		}
		Set(*dst, binding.canonical, value, binding.legacy)
		changed = true
	}
	return changed
}

// CopyParentWorkspaceBinding 把父会话绑定的 workspace_path 继承进子会话（§4.3.1
// 目录绑定「一经绑定不随会话漂移」在父子关系上的延伸）。
//
// 为什么单列一个函数而不并入 CopyProfileBinding：profile 与工作目录是两套独立
// 语义。profile 是「子代理用哪套配置」，工作目录是「子代理在哪个目录读写文件」，
// 后者直接决定 shell / 读写工具 / allowed_roots 的作用域，误继承的代价远高于前者。
//
// 语义：
//   - 只复制非空值；父会话未绑定目录时 dst 保持不变、不写任何键。
//   - **dst 已绑定时不覆盖**：子会话自身已绑定的目录优先（例如 isolation=worktree
//     先建好 worktree 再继承的场景），继承只填补空白。
//   - 快照而非动态引用：父会话之后切换工作目录不追溯已有子代理。
//
// 返回是否发生了写入。
func CopyParentWorkspaceBinding(dst *map[string]interface{}, src map[string]interface{}) bool {
	if dst == nil {
		return false
	}
	// 父未绑定 = 没有可继承的事实，保持「不声明 = 零变化」。
	parentWorkspace := String(src, WorkspacePath)
	if parentWorkspace == "" {
		return false
	}
	// 子已绑定 = 目录绑定不漂移，不被继承覆盖。
	if String(*dst, WorkspacePath) != "" {
		return false
	}
	if *dst == nil {
		*dst = make(map[string]interface{}, 1)
	}
	Set(*dst, WorkspacePath, parentWorkspace)
	return true
}

func Value(ctx map[string]interface{}, key string) (interface{}, bool) {
	if ctx == nil {
		return nil, false
	}
	for _, candidate := range CandidateKeys(key) {
		value, ok := ctx[candidate]
		if ok && value != nil {
			return value, true
		}
	}
	return nil, false
}

func String(ctx map[string]interface{}, key string) string {
	value, ok := Value(ctx, key)
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return strings.TrimSpace(fmt.Sprintf("%v", value))
}

func Bool(ctx map[string]interface{}, key string) (bool, bool) {
	value, ok := Value(ctx, key)
	if !ok || value == nil {
		return false, false
	}
	boolean, ok := value.(bool)
	return boolean, ok
}

// Strings 读取字符串数组元数据。存储层（SQLite/file 的 metadata_json）会把数组
// 反序列化成 []interface{}，而进程内写入的是 []string，两种形态都必须读出同一
// 结果；非字符串元素按 fmt 归一并跳过空值，缺键返回 nil（调用方以 len==0 判定）。
func Strings(ctx map[string]interface{}, key string) []string {
	value, ok := Value(ctx, key)
	if !ok || value == nil {
		return nil
	}
	var raw []interface{}
	switch typed := value.(type) {
	case []string:
		if len(typed) == 0 {
			return nil
		}
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := strings.TrimSpace(item); text != "" {
				result = append(result, text)
			}
		}
		return result
	case []interface{}:
		raw = typed
	default:
		return nil
	}
	result := make([]string, 0, len(raw))
	for _, item := range raw {
		if item == nil {
			continue
		}
		text := ""
		if valueText, isText := item.(string); isText {
			text = valueText
		} else {
			text = fmt.Sprintf("%v", item)
		}
		if text = strings.TrimSpace(text); text == "" || text == "<nil>" {
			continue
		}
		result = append(result, text)
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func Int(ctx map[string]interface{}, key string) (int, bool) {
	value, ok := Value(ctx, key)
	if !ok || value == nil {
		return 0, false
	}
	switch typed := value.(type) {
	case int:
		return typed, true
	case int8:
		return int(typed), true
	case int16:
		return int(typed), true
	case int32:
		return int(typed), true
	case int64:
		return int(typed), true
	case uint:
		return int(typed), true
	case uint8:
		return int(typed), true
	case uint16:
		return int(typed), true
	case uint32:
		return int(typed), true
	case uint64:
		return int(typed), true
	case float32:
		return int(typed), true
	case float64:
		return int(typed), true
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return int(parsed), true
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return parsed, true
		}
	}
	return 0, false
}
