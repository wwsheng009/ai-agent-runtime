package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryconfig"
	httpclient "github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"github.com/wwsheng009/ai-agent-runtime/internal/providerops"
	"github.com/wwsheng009/ai-agent-runtime/internal/useragent"
)

// ---------------------------------------------------------------------------
// Micro web client — 配置管理端点（provider / model / reasoning effort CRUD）
//
// 这些端点直接包装 internal/agentconfig 的持久化 API，供前端“配置”页签做
// 增删改查。每次写成功后刷新会话内存配置（reloadChatConfigForModelCommand），
// 让 /web/api/runtime 与 /model 命令立即看到变更。路由注册见
// backend/cmd/aicli/pprof.go。
// ---------------------------------------------------------------------------

const (
	ChatWebAPIConfigPath                 = "/web/api/config"
	ChatWebAPIConfigProvidersPath        = "/web/api/config/providers"
	ChatWebAPIConfigProvidersCopyPath    = "/web/api/config/providers/copy"
	ChatWebAPIConfigProvidersDeletePath  = "/web/api/config/providers/delete"
	ChatWebAPIConfigProvidersEnabledPath = "/web/api/config/providers/enabled"
	ChatWebAPIConfigProvidersModelsPath  = "/web/api/config/providers/fetch-models"
	// probe-models 对模型做各协议最小补全实测（provider_model_probe.go）；
	// 结果可写回用户级 model_cards.yaml 作为回退提示缓存，但协议支持仍以
	// 实时补全探测为第一优先级。
	ChatWebAPIConfigProvidersProbeModelsPath = "/web/api/config/providers/probe-models"
	// auto-import 参照 aicli login 的自动生成逻辑（provider_login.go
	// runProviderLogin）：由 name + base_url + api_key 探测协议、拉取模型
	// 列表并生成完整 provider 配置（protocol / api_path / forward_url /
	// default_model / supported_models / model_capabilities 等）。
	ChatWebAPIConfigProvidersAutoImportPath = "/web/api/config/providers/auto-import"
	ChatWebAPIConfigChatPath                = "/web/api/config/chat"
	ChatWebAPIConfigMemoryPath              = "/web/api/config/memory"
)

// ---------------------------------------------------------------------------
// 响应结构
// ---------------------------------------------------------------------------

// chatWebConfigSnapshot 是 GET /web/api/config 的响应体：本地配置文件里
// provider 的完整状态（含禁用项）与 aicli.chat 默认偏好。
type chatWebConfigSnapshot struct {
	ConfigPath            string                          `json:"config_path"`
	ProvidersConfigPath   string                          `json:"providers_config_path,omitempty"`
	ConfigLayers          []chatWebConfigLayer            `json:"config_layers,omitempty"`
	DefaultProvider       string                          `json:"default_provider"`
	Providers             []chatWebConfigProvider         `json:"providers"`
	Chat                  chatWebConfigChat               `json:"chat"`
	MemoryConfigPath      string                          `json:"memory_config_path,omitempty"`
	Memory                memoryconfig.Settings           `json:"memory"`
	CodexUserAgentContext useragent.CodexUserAgentContext `json:"codex_user_agent_context"`
}

type chatWebConfigLayer struct {
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	Present  bool   `json:"present"`
	ReadOnly bool   `json:"read_only,omitempty"`
	Fragment bool   `json:"fragment,omitempty"`
	Section  string `json:"section,omitempty"`
}

type chatWebConfigProvider struct {
	SessionTitle agentconfig.SessionTitleConfig `json:"session_title,omitzero"`
	Privacy      privacy.ProviderConfig         `json:"privacy,omitzero"`
	Codex        agentconfig.CodexConfig        `json:"codex,omitzero"`
	Name         string                         `json:"name"`
	Protocol     string                         `json:"protocol"`
	Enabled      bool                           `json:"enabled"`
	BaseURL      string                         `json:"base_url"`
	APIPath      string                         `json:"api_path"`
	ForwardURL   string                         `json:"forward_url"`
	// APIKeySet 表示任一凭据来源（内联 api_key / api_keys 池 / Key Store
	// api_key_ref / OAuth auth_ref）已配置；绝不回传密钥明文。
	APIKeySet    bool   `json:"api_key_set"`
	APIKeySource string `json:"api_key_source,omitempty"`
	// APIKeyMasked 是已保存 key 的掩码回显（如 sk-1...cdef），仅用于
	// 界面确认“已保存哪个 key”；Key Store / OAuth 来源按设计不读
	// store 内容（见 providerAPIKeySource 注释），统一显示 ****。
	APIKeyMasked    string               `json:"api_key_masked,omitempty"`
	APIKeyRef       string               `json:"api_key_ref,omitempty"`
	AuthMode        string               `json:"auth_mode,omitempty"`
	AuthRef         string               `json:"auth_ref,omitempty"`
	Proxy           *chatWebConfigProxy  `json:"proxy,omitempty"`
	DefaultModel    string               `json:"default_model"`
	SupportedModels []string             `json:"supported_models,omitempty"`
	Models          []chatWebConfigModel `json:"models,omitempty"`
	WildcardModel   *chatWebConfigModel  `json:"wildcard_model,omitempty"`
	// Headers 是该 provider 生效的请求头（preset 合并后的值，含模板占位符
	// 原文如 {session_id}）。它同时是编辑入口：保存时整体写回该 provider
	// 所属的配置文件（providers.yaml 若存在，否则 config.yaml；presets.yaml 只读）。
	Headers map[string]string `json:"headers,omitempty"`
	// EffectiveHeaders 是最终发往上游的请求头（全局 providers.headers 合并
	// provider.headers 后的结果），仅用于展示。
	EffectiveHeaders map[string]string `json:"effective_headers,omitempty"`
}

// chatWebConfigProxy 是 provider 级 proxy 节点的只读视图
// （providers.items.<name>.proxy）。
type chatWebConfigProxy struct {
	Enabled bool   `json:"enabled"`
	HTTP    string `json:"http,omitempty"`
	HTTPS   string `json:"https,omitempty"`
	NoProxy string `json:"no_proxy,omitempty"`
}

// chatWebConfigModel 已迁移至 internal/providerops.ChatWebConfigModel，
// commands 侧使用 provider_fetch_models_classify.go 中的类型别名。

type chatWebConfigChat struct {
	DefaultProvider string `json:"default_provider"`
	DefaultModel    string `json:"default_model"`
	ReasoningEffort string `json:"reasoning_effort"`
}

// ---------------------------------------------------------------------------
// 请求结构
// ---------------------------------------------------------------------------

// chatWebProviderWriteRequest 是 POST /web/api/config/providers 的请求体。
// 空字段表示不修改；Resonaning 按模型合并（只改提交的模型与字段）。
type chatWebProviderWriteRequest struct {
	SessionTitle *agentconfig.SessionTitleConfig `json:"session_title,omitempty"`
	Privacy      *privacy.ProviderConfig         `json:"privacy,omitempty"`
	Codex        *struct {
		RemoteCompaction   *string                           `json:"remote_compaction,omitempty"`
		SupportsWebsockets chatWebNullableBoolUpdate         `json:"supports_websockets,omitzero"`
		Websocket          *agentconfig.CodexWebSocketConfig `json:"websocket,omitempty"`
	} `json:"codex,omitempty"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	APIPath  string `json:"api_path"`
	// 以下指针字段遵循“nil=不修改、空串=清空、非空=写入”的合并语义。
	ForwardURL *string `json:"forward_url,omitempty"`
	APIKey     *string `json:"api_key,omitempty"`
	APIKeyRef  *string `json:"api_key_ref,omitempty"`
	AuthMode   *string `json:"auth_mode,omitempty"`
	AuthRef    *string `json:"auth_ref,omitempty"`
	// APIKeys 整体写回 api_keys 池：nil=不修改，非 nil 空数组=清空。
	APIKeys    *[]string           `json:"api_keys,omitempty"`
	Proxy      *chatWebConfigProxy `json:"proxy,omitempty"`
	ClearProxy bool                `json:"clear_proxy,omitempty"`
	// Headers 整体写回 providers.items.<name>.headers：nil=不修改，非 nil
	// 空 map=清空 headers 节点。保存目标是用户 config.yaml（presets.yaml
	// 只读）；值可含 {session_id} 等模板占位符。
	Headers            *map[string]string `json:"headers,omitempty"`
	Enabled            *bool              `json:"enabled"`
	DefaultModel       string             `json:"default_model"`
	SupportedModels    []string           `json:"supported_models"`
	SetDefaultProvider bool               `json:"set_default_provider"`
	// Reasoning 是「模型编辑器」的 reasoning 子集（旧前端字段名，保留兼容
	// 旧前端与已登记的事件契约）；ModelCapabilities 是同一模型条目的完整
	// capability 写回。两者按 model 逐字段合并，ModelCapabilities 后应用，
	// 因此同时提交时以 ModelCapabilities 为准。
	Reasoning         map[string]chatWebModelReasoningUpdate  `json:"reasoning"`
	ModelCapabilities map[string]chatWebModelCapabilityUpdate `json:"model_capabilities"`
}

// chatWebModelReasoningUpdate 描述单个模型 reasoning 相关字段的更新。
// 指针字段允许显式清空（false / 空串 / 空数组）。
type chatWebModelReasoningUpdate struct {
	ReasoningModel         *bool     `json:"reasoning_model"`
	ReasoningEfforts       *[]string `json:"reasoning_efforts"`
	DefaultReasoningEffort *string   `json:"default_reasoning_effort"`
	CompactReasoningEffort *string   `json:"compact_reasoning_effort"`
}

// asCapabilityUpdate 把 reasoning 子集视图收敛为统一的 capability 更新结构，
// 使 reasoning 与 model_capabilities 走同一条合并路径（避免两套字段映射
// 随时间漂移）。
func (u chatWebModelReasoningUpdate) asCapabilityUpdate() chatWebModelCapabilityUpdate {
	return chatWebModelCapabilityUpdate{
		ReasoningModel:         u.ReasoningModel,
		ReasoningEfforts:       u.ReasoningEfforts,
		DefaultReasoningEffort: u.DefaultReasoningEffort,
		CompactReasoningEffort: u.CompactReasoningEffort,
	}
}

// chatWebModelCapabilityUpdate 描述单个模型 model_capabilities 条目的整体
// 更新，覆盖 ModelCapabilitySpec 的全部可编辑字段。
//
// 指针字段遵循「nil=不修改」语义；非 nil 零值表示**显式清空**该字段
// （false / 0 / "" / 空数组 / false 三态指针）。前端「模型编辑器」面板一次
// 提交面板内的全部字段，所以非 nil 零值是正常的清空意图而不是遗漏。
type chatWebModelCapabilityUpdate struct {
	webSessionPolicyUpdate
	PrivacyEnabled         chatWebNullableBoolUpdate `json:"privacy_enabled,omitzero"`
	ReasoningModel         *bool                     `json:"reasoning_model"`
	ReasoningEfforts       *[]string                 `json:"reasoning_efforts"`
	ReasoningEffortBudgets *map[string]int           `json:"reasoning_effort_budgets"`
	DefaultReasoningEffort *string                   `json:"default_reasoning_effort"`
	CompactReasoningEffort *string                   `json:"compact_reasoning_effort"`
	// MaxContextTokens 是上下文窗口大小（tokens）；MaxTokens 是单次响应
	// 最大输出（tokens）。
	MaxContextTokens *int     `json:"max_context_tokens"`
	MaxTokens        *int     `json:"max_tokens"`
	AutoCompactRatio *float64 `json:"auto_compact_ratio"`
	// AutoCompactTokenLimit 是自动压缩触发阈值（tokens，0=不限制）。
	AutoCompactTokenLimit      *int    `json:"auto_compact_token_limit"`
	AutoCompactRoundLimit      *int    `json:"auto_compact_round_limit"`
	AutoCompactRoundMode       *string `json:"auto_compact_round_mode"`
	AutoCompactMode            *string `json:"auto_compact_mode"`
	CompactSessionStrategy     *string `json:"compact_session_strategy"`
	AutoCompactPrompt          *string `json:"auto_compact_prompt"`
	AutoCompactResumePrompt    *string `json:"auto_compact_resume_prompt"`
	SupportsRemoteCompact      *bool   `json:"supports_remote_compact"`
	ClearSupportsRemoteCompact bool    `json:"clear_supports_remote_compact"`
	// ReplayReasoningContent 是三态端点契约：nil=未声明（回退名称启发式）、
	// true=强制回传 reasoning_content、false=禁止注入。
	ReplayReasoningContent *bool                              `json:"replay_reasoning_content"`
	UserAgentMode          *string                            `json:"user_agent_mode"`
	UserAgent              *string                            `json:"user_agent"`
	CodexVersion           *string                            `json:"codex_version"`
	PreferWebsockets       chatWebNullableBoolUpdate          `json:"prefer_websockets,omitzero"`
	UseResponsesLite       chatWebNullableBoolUpdate          `json:"use_responses_lite,omitzero"`
	InlineReasoning        *chatWebModelInlineReasoningUpdate `json:"inline_reasoning"`
	InputModalities        *[]string                          `json:"input_modalities"`
	NativeTools            *chatWebModelNativeToolsUpdate     `json:"native_tools"`
}

// 普通 *bool 无法区分省略（保留旧值）与显式 null（恢复未声明）。
type chatWebNullableBoolUpdate struct {
	present bool
	value   *bool
}

func (u *chatWebNullableBoolUpdate) UnmarshalJSON(data []byte) error {
	u.present = true
	return json.Unmarshal(data, &u.value)
}

// chatWebModelInlineReasoningUpdate 是单模型 inline_reasoning 的按字段更新。
// 所有字段省略（nil）表示不修改；非 nil 零值表示显式清空。整对象提交时
// mode=off / 空串或所有字段清空会把 inline_reasoning 从配置移除。
type chatWebModelInlineReasoningUpdate struct {
	Mode           *string   `json:"mode"`
	Tags           *[]string `json:"tags"`
	AnswerTags     *[]string `json:"answer_tags"`
	UnclosedPolicy *string   `json:"unclosed_policy"`
}

// chatWebModelNativeToolsUpdate 是 provider 原生工具能力的按字段更新。
type chatWebModelNativeToolsUpdate struct {
	WebSearch            *agentconfig.NativeWebSearchCapability `json:"web_search"`
	ImageGeneration      *bool                                  `json:"image_generation"`
	ImagesGenerationsAPI *bool                                  `json:"images_generations_api"`
}

type chatWebProviderDeleteRequest struct {
	Names []string `json:"names"`
}

type chatWebProviderEnabledRequest struct {
	Names   []string `json:"names"`
	Enabled bool     `json:"enabled"`
}

// chatWebProviderFetchModelsRequest 是 POST /web/api/config/providers/fetch-models
// 的请求体。Name 指向磁盘上已保存的 provider（以其配置为基底，含已保存的
// api key / proxy / headers）；provider 尚未保存时可用 Protocol / BaseURL /
// APIKey 直接提供连接参数做“新增前探测”。APIKey 非空时优先用于本次请求
// （与 login 内联 key 语义一致），不会写入磁盘配置。
type chatWebProviderFetchModelsRequest struct {
	Name           string  `json:"name"`
	Protocol       string  `json:"protocol"`
	BaseURL        string  `json:"base_url"`
	APIKey         *string `json:"api_key,omitempty"`
	ModelsPath     string  `json:"models_path,omitempty"`
	SkipModelProbe bool    `json:"skip_model_probe,omitempty"`
}

// chatWebProviderProbeModelsRequest 是 POST
// /web/api/config/providers/probe-models 的请求体。连接参数解析与
// fetch-models 完全一致（Name 指向已保存 provider 时以磁盘配置为基底，
// 内联 api_key / base_url / protocol 优先）；Models 是待探测模型清单，
// Protocols 缺省时探测 [当前协议, openai, anthropic, codex]。WriteBack
// 默认 true：把 supported 结论写回用户级 model_cards.yaml。
type chatWebProviderProbeModelsRequest struct {
	Name      string   `json:"name"`
	Protocol  string   `json:"protocol"`
	BaseURL   string   `json:"base_url"`
	APIKey    *string  `json:"api_key,omitempty"`
	Models    []string `json:"models"`
	Protocols []string `json:"protocols,omitempty"`
	WriteBack *bool    `json:"write_back,omitempty"`
}

// chatWebProviderAutoImportRequest 是 POST
// /web/api/config/providers/auto-import 的请求体：参照 aicli login
// （provider_login.go runProviderLogin），由 name + base_url + api_key
// 一键自动生成 provider 配置。Protocol 沿用 login 的登录协议取值：空串
// 或 "auto" 表示自动探测（依次尝试 openai / anthropic / gemini /
// codex-apikey），也可显式指定 openai / openai_image / anthropic /
// gemini / codex-apikey。OAuth（codex-oauth）需要设备码交互，不适合
// Web 端，不在此支持。
type chatWebProviderAutoImportRequest struct {
	Name         string `json:"name"`
	BaseURL      string `json:"base_url"`
	APIKey       string `json:"api_key"`
	Protocol     string `json:"protocol"`
	DefaultModel string `json:"default_model"`
	ModelsPath   string `json:"models_path"`
	SetDefault   bool   `json:"set_default"`
	TimeoutSec   int    `json:"timeout_sec"`
}

type chatWebChatWriteRequest struct {
	DefaultProvider string `json:"default_provider"`
	DefaultModel    string `json:"default_model"`
	ReasoningEffort string `json:"reasoning_effort"`
}

// ---------------------------------------------------------------------------
// 辅助函数
// ---------------------------------------------------------------------------

// chatWebRequireMethod 校验 HTTP 方法，不匹配时写入 405 并返回 false。
func chatWebRequireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "rejected",
			"reason": "method not allowed",
		})
		return false
	}
	return true
}

// chatWebWriteError 按统一格式返回错误响应。
func chatWebWriteError(w http.ResponseWriter, status int, err error) {
	reason := "internal error"
	if err != nil {
		reason = err.Error()
	}
	writeWebAPIJSON(w, status, map[string]string{"status": "error", "reason": reason})
}

// chatWebConfigPath 返回当前会话写入配置所用的本地文件路径。
// 会先按 /model 命令的语义刷新一次内存配置（使增量写入基于最新文件）。
func chatWebConfigPath() (string, error) {
	session := chatWebSession()
	if session == nil {
		return "", nil
	}
	_ = reloadChatConfigForModelCommand(session)
	if session.Config != nil && strings.TrimSpace(session.Config.ConfigFilePath) != "" {
		return strings.TrimSpace(session.Config.ConfigFilePath), nil
	}
	if strings.TrimSpace(session.RuntimeConfigPath) != "" {
		// reloadChatConfigForModelCommand 只认 ConfigFilePath，为空时跳过
		// 刷新；快照 GET / fetch-models 等读端点与增量写前都基于
		// session.Config，这里按 RuntimeConfigPath 补齐，保证内存与磁盘
		// 同源（外部/其他命令改配置文件后读路径也能立即看到新凭据）。
		refreshChatWebSessionConfigFromRuntime(session)
		return strings.TrimSpace(session.RuntimeConfigPath), nil
	}
	return "", nil
}

// chatWebRefreshSessionConfig 写成功后刷新会话内存配置，使运行时元数据同步。
// 注意：web 写盘路径（chatWebConfigPath）在 ConfigFilePath 为空时回退
// RuntimeConfigPath，而 reloadChatConfigForModelCommand 只认 ConfigFilePath、
// 为空即跳过刷新——这类会话（chat_setup 装配的真实运行形态）会留下
// “磁盘已更新、内存仍是旧 key”的不一致，fetch-models 等读 session.Config
// 的端点会继续用旧凭据。这里显式按 RuntimeConfigPath 补齐刷新。
func chatWebRefreshSessionConfig() {
	session := chatWebSession()
	if session == nil {
		return
	}
	// 紧跟自身写盘：强制重读，避免指纹守卫跳过刚写入的变更。
	_ = reloadChatConfigForModelCommandForced(session)
	refreshChatWebSessionConfigFromRuntime(session)
}

// refreshChatWebSessionConfigFromRuntime 在 reloadChatConfigForModelCommand
// 跳过刷新（Config.ConfigFilePath 为空）时，按 RuntimeConfigPath 重新
// InitGlobalConfig 并替换 session.Config，使内存与磁盘最新内容同源。
// 该会话形态由 chat_setup 装配（内存 Config 不携带文件路径字段）。
func refreshChatWebSessionConfigFromRuntime(session *ChatSession) {
	if session.Config == nil {
		return
	}
	if strings.TrimSpace(session.Config.ConfigFilePath) != "" {
		return
	}
	runtimePath := strings.TrimSpace(session.RuntimeConfigPath)
	if runtimePath == "" {
		return
	}
	reloaded, err := agentconfig.ReloadGlobalConfig(runtimePath)
	if err == nil && reloaded != nil {
		session.Config = reloaded
	}
}

// chatWebInvalidateRuntimeProvider 使会话本地 runtime 中缓存的 provider
// 失效。LLMRuntime 在 ensureLocalRuntimeProvider 首次构建 provider 时经
// GetAPIKey 固化 API key（Key Store 凭据来自 auth.json），此后更新 key 只
// 改磁盘文件，已缓存的 provider 实例仍携带旧 key——表现为“保存新 key 后
// 请求仍用旧 key”。注销后按最新配置重建 provider（重新解析 key）。
//
// 注销后必须立即重建：LLMRuntime 的内存注册表（providers map）只在会话
// 启动与模型/Provider 切换（refreshLocalRuntimeAfterModelSelection →
// ensureLocalRuntimeProvider）时填充，普通对话轮次不会触发重建。若只注销
// 不重建，保存 api-key 后的下一轮对话会报 provider not found: <name>
// （VALIDATION_FAILED），直到用户在界面上切换 provider 才恢复——这正是
// “更新 api-key 后继续对话报错、切换 provider 后正常”的根因。
func chatWebInvalidateRuntimeProvider(name string) {
	session := chatWebSession()
	if session == nil {
		return
	}
	var rt *runtimellm.LLMRuntime
	if session.LocalRuntimeHost != nil && session.LocalRuntimeHost.Bootstrap != nil {
		rt = session.LocalRuntimeHost.Bootstrap.LLMRuntime()
		if rt != nil {
			rt.UnregisterProvider(name)
		}
	}

	// 仅当被更新的 provider 正是会话当前使用的 provider，且仍存在于最新配置
	// 并处于启用状态时重建注册表条目：删除 / 禁用 / 非活动 provider 保持注销
	// 后的原行为，由下一次模型选择路径按需重建。
	name = strings.TrimSpace(name)
	if name == "" || !strings.EqualFold(name, strings.TrimSpace(session.ProviderName)) || session.Config == nil {
		return
	}
	current, ok := session.Config.Providers.Items[name]
	if !ok || !current.Enabled {
		return
	}
	// 同步会话内存中的 provider 对象：保存路径已通过 chatWebRefreshSessionConfig
	// 重载 session.Config（config.yaml / Key Store），但 session.Provider 仍是
	// 旧实例，直接重建会继续携带旧 key。
	session.Provider = current
	if rt != nil {
		_ = ensureLocalRuntimeProvider(rt, session)
	}
}

// mergeModelCapabilities 把前端提交的每模型 reasoning 更新合并进现有
// capabilities：只改动提交涉及的模型与字段，其余模型/字段原样保留，
// 避免全量 map 写回时丢失未编辑模型的能力声明。
func mergeModelCapabilities(current map[string]agentconfig.ModelCapabilitySpec, requested map[string]chatWebModelReasoningUpdate) map[string]agentconfig.ModelCapabilitySpec {
	if len(requested) == 0 {
		return cloneModelCapabilities(current)
	}
	unified := make(map[string]chatWebModelCapabilityUpdate, len(requested))
	for name, upd := range requested {
		unified[name] = upd.asCapabilityUpdate()
	}
	return mergeModelCapabilityUpdates(current, unified)
}

// mergeModelCapabilityUpdates 把「模型编辑器」提交的每模型完整 capability
// 更新合并进现有 capabilities：nil 字段不修改，非 nil 零值显式清空。
// 未出现在请求中的模型与字段原样保留。
func mergeModelCapabilityUpdates(current map[string]agentconfig.ModelCapabilitySpec, requested map[string]chatWebModelCapabilityUpdate) map[string]agentconfig.ModelCapabilitySpec {
	merged := cloneModelCapabilities(current)
	if merged == nil {
		merged = make(map[string]agentconfig.ModelCapabilitySpec, len(requested))
	}
	for name, upd := range requested {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		spec := merged[name]
		upd.webSessionPolicyUpdate.apply(&spec.SessionPolicy)
		if upd.ReasoningModel != nil {
			spec.ReasoningModel = *upd.ReasoningModel
		}
		if upd.ReasoningEfforts != nil {
			spec.ReasoningEfforts = chatWebTrimNames(*upd.ReasoningEfforts)
		}
		if upd.ReasoningEffortBudgets != nil {
			spec.ReasoningEffortBudgets = chatWebTrimEffortBudgets(*upd.ReasoningEffortBudgets)
		}
		if upd.DefaultReasoningEffort != nil {
			spec.DefaultReasoningEffort = strings.TrimSpace(*upd.DefaultReasoningEffort)
		}
		if upd.CompactReasoningEffort != nil {
			spec.CompactReasoningEffort = strings.TrimSpace(*upd.CompactReasoningEffort)
		}
		if upd.MaxContextTokens != nil {
			spec.MaxContextTokens = webNonNegativeInt(*upd.MaxContextTokens)
		}
		if upd.MaxTokens != nil {
			spec.MaxTokens = webNonNegativeInt(*upd.MaxTokens)
		}
		if upd.AutoCompactRatio != nil {
			spec.AutoCompactRatio = webNonNegativeFloat(*upd.AutoCompactRatio)
		}
		if upd.AutoCompactTokenLimit != nil {
			spec.AutoCompactTokenLimit = webNonNegativeInt(*upd.AutoCompactTokenLimit)
		}
		if upd.AutoCompactRoundLimit != nil {
			spec.AutoCompactRoundLimit = webNonNegativeInt(*upd.AutoCompactRoundLimit)
		}
		if upd.AutoCompactRoundMode != nil {
			mode := strings.ToLower(strings.TrimSpace(*upd.AutoCompactRoundMode))
			// 空值清除覆盖；显式 turn 则保留，避免合并时被模型卡的 request 覆盖。
			if mode != "" && mode != "request" {
				mode = "turn"
			}
			spec.AutoCompactRoundMode = mode
		}
		if upd.AutoCompactMode != nil {
			spec.AutoCompactMode = strings.TrimSpace(*upd.AutoCompactMode)
		}
		if upd.CompactSessionStrategy != nil {
			spec.CompactSessionStrategy, _ = agentconfig.NormalizeCompactSessionStrategy(*upd.CompactSessionStrategy)
			spec.CompactSessionMigrated = false
		}
		if upd.AutoCompactPrompt != nil {
			spec.AutoCompactPrompt = *upd.AutoCompactPrompt
		}
		if upd.AutoCompactResumePrompt != nil {
			spec.AutoCompactResumePrompt = *upd.AutoCompactResumePrompt
		}
		if upd.SupportsRemoteCompact != nil {
			spec.SupportsRemoteCompact = new(*upd.SupportsRemoteCompact)
		} else if upd.ClearSupportsRemoteCompact {
			spec.SupportsRemoteCompact = nil
		}
		if upd.ReplayReasoningContent != nil {
			value := *upd.ReplayReasoningContent
			spec.ReplayReasoningContent = &value
		}
		upd.applyUserAgent(&spec)
		if upd.PrivacyEnabled.present {
			spec.PrivacyEnabled = upd.PrivacyEnabled.value
		}
		if upd.PreferWebsockets.present {
			spec.PreferWebsockets = upd.PreferWebsockets.value
		}
		if upd.UseResponsesLite.present {
			spec.UseResponsesLite = upd.UseResponsesLite.value
		}
		if upd.InlineReasoning != nil {
			spec.InlineReasoning = mergeInlineReasoningConfigUpdate(spec.InlineReasoning, upd.InlineReasoning)
		}
		if upd.InputModalities != nil {
			spec.InputModalities = chatWebTrimNames(*upd.InputModalities)
		}
		if upd.NativeTools != nil {
			if search := upd.NativeTools.WebSearch; search != nil {
				value := *search
				spec.NativeTools.WebSearch = &value
			}
			if upd.NativeTools.ImageGeneration != nil {
				spec.NativeTools.ImageGeneration = *upd.NativeTools.ImageGeneration
			}
			if upd.NativeTools.ImagesGenerationsAPI != nil {
				spec.NativeTools.ImagesGenerationsAPI = *upd.NativeTools.ImagesGenerationsAPI
			}
		}
		merged[name] = spec
	}
	return merged
}

// Changing modes replaces the whole group. A legacy user_agent-only patch
// always means a literal value, even if the previous mode was codex.
func (upd chatWebModelCapabilityUpdate) applyUserAgent(spec *agentconfig.ModelCapabilitySpec) {
	if upd.UserAgentMode != nil {
		mode := strings.TrimSpace(*upd.UserAgentMode)
		if mode != spec.UserAgentMode || mode == "" {
			spec.UserAgentMode, spec.UserAgent, spec.CodexVersion = mode, "", ""
		}
	} else if upd.UserAgent != nil {
		spec.UserAgentMode, spec.CodexVersion = "", ""
	}
	if upd.UserAgent != nil && (spec.UserAgentMode == "" || spec.UserAgentMode == agentconfig.UserAgentModeCustom) {
		spec.UserAgent = strings.TrimSpace(*upd.UserAgent)
	}
	if upd.CodexVersion != nil && spec.UserAgentMode == agentconfig.UserAgentModeCodex {
		spec.CodexVersion = strings.TrimSpace(*upd.CodexVersion)
	}
}

func mergeInlineReasoningConfigUpdate(current *agentconfig.InlineReasoningConfig, update *chatWebModelInlineReasoningUpdate) *agentconfig.InlineReasoningConfig {
	if update == nil {
		return agentconfig.CloneInlineReasoningConfig(current)
	}
	merged := agentconfig.CloneInlineReasoningConfig(current)
	if merged == nil {
		merged = &agentconfig.InlineReasoningConfig{}
	}
	if update.Mode != nil {
		merged.Mode = strings.ToLower(strings.TrimSpace(*update.Mode))
	}
	if update.Tags != nil {
		merged.Tags = agentconfig.NormalizeInlineReasoningTags(*update.Tags)
	}
	if update.AnswerTags != nil {
		merged.AnswerTags = agentconfig.NormalizeInlineReasoningTags(*update.AnswerTags)
	}
	if update.UnclosedPolicy != nil {
		merged.UnclosedPolicy = strings.ToLower(strings.TrimSpace(*update.UnclosedPolicy))
	}
	if agentconfig.InlineReasoningConfigIsEmpty(merged) {
		return nil
	}
	return merged
}

// cloneModelCapabilities 深拷贝 capability map（含切片与 map 字段），避免
// 合并时改到 session 配置里的共享底层数组。
func cloneModelCapabilities(input map[string]agentconfig.ModelCapabilitySpec) map[string]agentconfig.ModelCapabilitySpec {
	if input == nil {
		return nil
	}
	out := make(map[string]agentconfig.ModelCapabilitySpec, len(input))
	for name, spec := range input {
		if len(spec.InputModalities) > 0 {
			spec.InputModalities = append([]string(nil), spec.InputModalities...)
		}
		if len(spec.ReasoningEfforts) > 0 {
			spec.ReasoningEfforts = append([]string(nil), spec.ReasoningEfforts...)
		}
		if len(spec.ReasoningEffortBudgets) > 0 {
			budgets := make(map[string]int, len(spec.ReasoningEffortBudgets))
			for effort, budget := range spec.ReasoningEffortBudgets {
				budgets[effort] = budget
			}
			spec.ReasoningEffortBudgets = budgets
		}
		if spec.InlineReasoning != nil {
			spec.InlineReasoning = agentconfig.CloneInlineReasoningConfig(spec.InlineReasoning)
		}
		out[name] = spec
	}
	return out
}

// chatWebTrimEffortBudgets 归一 reasoning_effort_budgets：丢弃空 effort 名
// 与非正数预算（后者等价于未声明，写进 YAML 只会是噪音）。
func chatWebTrimEffortBudgets(budgets map[string]int) map[string]int {
	if budgets == nil {
		return nil
	}
	out := make(map[string]int, len(budgets))
	for effort, budget := range budgets {
		effort = strings.TrimSpace(effort)
		if effort == "" || budget <= 0 {
			continue
		}
		out[effort] = budget
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// webNonNegativeInt 把负数输入收敛为 0：负的 token 预算 / 阈值没有语义，
// 且会被 YAML 持久化成与「未声明」等价的负值，污染配置回显。
func webNonNegativeInt(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

// webNonNegativeFloat 同 webNonNegativeInt，用于 auto_compact_ratio。
func webNonNegativeFloat(value float64) float64 {
	if value < 0 {
		return 0
	}
	return value
}

func chatWebTrimNames(names []string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

// providerAPIKeySource 返回该 provider 已配置凭据的来源，解析顺序与
// agentconfig.Provider.GetAllAPIKeys 一致：
//   - "oauth"：auth_mode=oauth 且 auth_ref 指向 Key Store 的 OAuth 记录；
//   - "key_store"：api_key_ref 指向 Key Store 中保存的 api_key 凭据；
//   - "pool"：api_keys 密钥池；
//   - "inline"：api_key 内联字段。
//
// 只做配置层判断（ref 非空即视为已配置），不读 Key Store 内容，避免快照
// 渲染引入磁盘 IO 与 store 文件损坏连带失败；空串表示未配置任何来源。
func providerAPIKeySource(p agentconfig.Provider) string {
	if strings.EqualFold(strings.TrimSpace(p.AuthMode), agentconfig.AuthKeyTypeOAuth) && strings.TrimSpace(p.AuthRef) != "" {
		return "oauth"
	}
	if strings.TrimSpace(p.APIKeyRef) != "" {
		return "key_store"
	}
	if len(p.APIKeys) > 0 {
		return "pool"
	}
	if strings.TrimSpace(p.APIKey) != "" {
		return "inline"
	}
	return ""
}

// webProviderMaskedSecret 读取 Key Store 中 ref 对应凭据的明文并计算掩码
// 回显（如 sk-proj...OpQr）。仅用于界面识别，明文不随快照回传；store
// 缺失、损坏或 ref 无对应凭据时返回通用掩码 ****，快照渲染不因此失败。
func webProviderMaskedSecret(path, ref, keyType string) string {
	secret, err := agentconfig.LoadProviderAuthSecretFromPath(path, ref, keyType)
	if err != nil {
		return "****"
	}
	masked := maskAPIKeyForDisplay(secret)
	if masked == "" {
		return "****"
	}
	return masked
}

// ---------------------------------------------------------------------------
// GET /web/api/config — 配置快照
// ---------------------------------------------------------------------------

// HandleChatWebAPIConfig 返回本地配置文件的 provider/model/reasoning 全量
// 快照（含禁用 provider），供“配置”页签渲染。
func HandleChatWebAPIConfig(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodGet) {
		return
	}
	snap := chatWebConfigSnapshot{
		Providers:             []chatWebConfigProvider{},
		Chat:                  chatWebConfigChat{},
		CodexUserAgentContext: useragent.CurrentCodexUserAgentContext(),
	}

	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	snap.ConfigPath = path

	session := chatWebSession()
	if session == nil || session.Config == nil {
		writeWebAPIJSON(w, http.StatusOK, snap)
		return
	}

	cfg := session.Config
	for _, layer := range cfg.ConfigLayers {
		snap.ConfigLayers = append(snap.ConfigLayers, chatWebConfigLayer{
			Kind:     string(layer.Kind),
			Path:     layer.Path,
			Present:  layer.Present,
			ReadOnly: layer.ReadOnly,
			Fragment: layer.Fragment,
			Section:  layer.Section,
		})
		if layer.Fragment && layer.Present {
			snap.ProvidersConfigPath = layer.Path
		}
	}
	snap.DefaultProvider = strings.TrimSpace(cfg.Providers.DefaultProvider)
	if runtimeConfig := loadRuntimeToolConfig(session.Config, session); runtimeConfig != nil {
		snap.Memory = memoryconfig.SettingsFromRuntime(runtimeConfig)
		if target, targetErr := chatWebMemoryWriteTarget(session, runtimeConfig); targetErr == nil {
			snap.MemoryConfigPath = target
		}
	}
	if cfg.AICLI != nil && cfg.AICLI.Chat != nil {
		snap.Chat.DefaultProvider = strings.TrimSpace(cfg.AICLI.Chat.DefaultProvider)
		snap.Chat.DefaultModel = strings.TrimSpace(cfg.AICLI.Chat.DefaultModel)
		snap.Chat.ReasoningEffort = strings.TrimSpace(cfg.AICLI.Chat.ReasoningEffort)
	}

	for name, provider := range cfg.Providers.Items {
		apiKeySource := providerAPIKeySource(provider)
		masked := ""
		switch apiKeySource {
		case "inline":
			masked = maskAPIKeyForDisplay(strings.TrimSpace(provider.APIKey))
		case "pool":
			if len(provider.APIKeys) > 0 {
				masked = maskAPIKeyForDisplay(strings.TrimSpace(provider.APIKeys[0]))
			}
		case "key_store":
			// 读取 Key Store 明文仅用于生成掩码回显（前端识别是哪把 key），
			// 不回传明文；store 缺失/损坏/无凭据时降级为通用掩码 ****，
			// 快照渲染不因 store 问题连带失败。
			masked = webProviderMaskedSecret(agentconfig.DefaultAuthStorePath(),
				strings.TrimSpace(provider.APIKeyRef), agentconfig.AuthKeyTypeAPIKey)
		case "oauth":
			masked = webProviderMaskedSecret(agentconfig.DefaultAuthStorePath(),
				strings.TrimSpace(provider.AuthRef), agentconfig.AuthKeyTypeOAuth)
		}
		entry := chatWebConfigProvider{
			Privacy:         provider.Privacy,
			SessionTitle:    provider.SessionTitle,
			Codex:           provider.Codex,
			Name:            name,
			Protocol:        strings.TrimSpace(provider.Protocol),
			Enabled:         provider.Enabled,
			BaseURL:         strings.TrimSpace(provider.BaseURL),
			APIPath:         strings.TrimSpace(provider.APIPath),
			ForwardURL:      strings.TrimSpace(provider.ForwardURL),
			APIKeySet:       apiKeySource != "",
			APIKeySource:    apiKeySource,
			APIKeyMasked:    masked,
			APIKeyRef:       strings.TrimSpace(provider.APIKeyRef),
			AuthMode:        strings.TrimSpace(provider.AuthMode),
			AuthRef:         strings.TrimSpace(provider.AuthRef),
			DefaultModel:    strings.TrimSpace(provider.DefaultModel),
			SupportedModels: append([]string(nil), provider.SupportedModels...),
		}
		if len(provider.Headers) > 0 {
			entry.Headers = cloneStringMap(provider.Headers)
		}
		if effective := agentconfig.EffectiveProviderHeaders(cfg.Providers.Headers, provider.Headers); len(effective) > 0 {
			entry.EffectiveHeaders = effective
		}
		if provider.Proxy != nil {
			entry.Proxy = &chatWebConfigProxy{
				Enabled: provider.Proxy.Enabled,
				HTTP:    strings.TrimSpace(provider.Proxy.HTTP),
				HTTPS:   strings.TrimSpace(provider.Proxy.HTTPS),
				NoProxy: strings.TrimSpace(provider.Proxy.NoProxy),
			}
		}
		// Defaults are editable, but must not become a selectable runtime model.
		if card, ok := provider.ModelCapabilities["*"]; ok {
			view := providerops.ModelCapabilityView("*", card)
			entry.WildcardModel = &view
		}
		for _, model := range collectRuntimeProviderModels(provider) {
			// 与 fetch-models 的 model_metadata 共用 providerops.ModelCapabilityView：
			// 「模型编辑器」面板的回显字段集合必须与它的写回字段集合一致。
			view := providerops.ModelCapabilityView(model, provider.ModelCapabilities[model])
			if provider.GetProtocol() == "codex" {
				view.EffectiveCompactSessionStrategy, view.CompactSessionSource = agentconfig.ResolveCompactSession(provider.ModelCapabilities, model)
			}
			entry.Models = append(entry.Models, view)
		}
		snap.Providers = append(snap.Providers, entry)
	}
	sort.Slice(snap.Providers, func(i, j int) bool {
		return snap.Providers[i].Name < snap.Providers[j].Name
	})

	writeWebAPIJSON(w, http.StatusOK, snap)
}

// ---------------------------------------------------------------------------
// POST /web/api/config/providers — 新增 / 更新 provider
// ---------------------------------------------------------------------------

// HandleChatWebAPIConfigProviders 对 providers.items.<name> 做 upsert：
// 更新基本字段、supported_models、default_model，并按模型合并 reasoning
// 相关能力字段；SetDefaultProvider 同时更新 providers.default_provider。
func HandleChatWebAPIConfigProviders(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req chatWebProviderWriteRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("provider name"))
		return
	}
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}

	if req.Privacy != nil {
		if err := req.Privacy.Validate(); err != nil {
			chatWebWriteError(w, http.StatusBadRequest, err)
			return
		}
	}
	update := agentconfig.ProviderConfigUpdate{Name: req.Name, Privacy: req.Privacy, SessionTitle: req.SessionTitle}
	if req.Codex != nil {
		if version := req.Codex.RemoteCompaction; version != nil {
			protocol := req.Protocol
			if session := chatWebSession(); protocol == "" && session != nil && session.Config != nil {
				provider := session.Config.Providers.Items[req.Name]
				protocol = provider.GetProtocol()
			}
			policy := agentconfig.CodexConfig{RemoteCompaction: *version}
			if err := policy.Validate(protocol); err != nil {
				chatWebWriteError(w, http.StatusBadRequest, err)
				return
			}
			update.CodexRemoteCompaction = version
		}
		if req.Codex.SupportsWebsockets.present {
			update.CodexSupportsWebsockets = req.Codex.SupportsWebsockets.value
			update.ClearCodexSupportsWebsockets = update.CodexSupportsWebsockets == nil
		}
		update.CodexWebsocket = req.Codex.Websocket
		// Check explicit conflicts before any API key or YAML writes.
		if ws := update.CodexWebsocket; ws != nil {
			if err := ws.Validate(); err != nil {
				chatWebWriteError(w, http.StatusBadRequest, err)
				return
			}
		}
	}
	// 在写入 Key Store 之前校验合并后的模型配置。旧 reasoning 字段先合并。
	if len(req.Reasoning) > 0 || len(req.ModelCapabilities) > 0 {
		var base map[string]agentconfig.ModelCapabilitySpec
		if session := chatWebSession(); session != nil && session.Config != nil {
			base = session.Config.Providers.Items[req.Name].ModelCapabilities
		}
		merged := mergeModelCapabilities(base, req.Reasoning)
		merged = mergeModelCapabilityUpdates(merged, req.ModelCapabilities)
		for model, spec := range merged {
			if err := spec.ValidateUserAgent(); err != nil {
				chatWebWriteError(w, http.StatusBadRequest, fmt.Errorf("model_capabilities.%s: %w", model, err))
				return
			}
		}
		update.ModelCapabilities = &merged
	}
	if req.Protocol != "" {
		update.Protocol = webStringPtr(strings.TrimSpace(req.Protocol))
	}
	if req.BaseURL != "" {
		update.BaseURL = webStringPtr(strings.TrimSpace(req.BaseURL))
	}
	if req.APIPath != "" {
		update.APIPath = webStringPtr(strings.TrimSpace(req.APIPath))
	}
	update.ForwardURL = req.ForwardURL
	// API key 保存语义（与 login 命令 provider_login.go 对齐）：仅当请求是
	// “纯 key 更新”（只带 api_key，未显式携带 api_key_ref / auth_ref /
	// auth_mode / api_keys）且目标 provider 已配置 api_key_ref（Key Store
	// 模式、非 OAuth）时，把新 key 写入 Key Store（auth.json）并清除 YAML
	// 内联 api_key，而不是写进 config.yaml 内联字段——否则运行时
	// （GetAllAPIKeys 优先读 ref）与 web 校验（providerModelsAPIKey 优先读
	// 内联）会出现双源分裂：页面保存的 key 不生效，实际请求仍用 store 里
	// 的旧凭据。未配置 ref 的纯内联 provider 保持现状（内联是唯一键源）。
	update.APIKey = req.APIKey
	update.APIKeyRef = req.APIKeyRef
	update.AuthMode = req.AuthMode
	update.AuthRef = req.AuthRef
	if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" &&
		req.APIKeyRef == nil && req.AuthRef == nil && req.AuthMode == nil && req.APIKeys == nil {
		provider, ok := agentconfig.Provider{}, false
		if session := chatWebSession(); session != nil && session.Config != nil {
			provider, ok = session.Config.Providers.Items[req.Name]
		}
		if ok && !strings.EqualFold(strings.TrimSpace(provider.AuthMode), agentconfig.AuthKeyTypeOAuth) &&
			strings.TrimSpace(provider.APIKeyRef) != "" {
			ref := strings.TrimSpace(provider.APIKeyRef)
			record := agentconfig.ProviderAuthRecord{
				KeyType:  agentconfig.AuthKeyTypeAPIKey,
				APIKey:   strings.TrimSpace(*req.APIKey),
				AuthMode: agentconfig.AuthKeyTypeAPIKey,
			}
			if err := agentconfig.SaveProviderAuthToPath(agentconfig.DefaultAuthStorePath(), ref, record); err != nil {
				chatWebWriteError(w, http.StatusInternalServerError, fmt.Errorf("保存 API Key 到 Key Store 失败: %w", err))
				return
			}
			update.APIKey = webStringPtr("") // 清除 YAML 内联残留，消除双源分裂
			update.APIKeyRef = nil           // 保留现有 ref 引用
		}
	}
	if req.APIKeys != nil {
		update.APIKeys = req.APIKeys
	}
	if req.ClearProxy {
		update.ClearProxy = true
	} else if req.Proxy != nil {
		update.Proxy = &agentconfig.ProxyConfig{
			HTTP:    strings.TrimSpace(req.Proxy.HTTP),
			HTTPS:   strings.TrimSpace(req.Proxy.HTTPS),
			NoProxy: strings.TrimSpace(req.Proxy.NoProxy),
			Enabled: req.Proxy.Enabled,
		}
	}
	update.Headers = req.Headers
	update.Enabled = req.Enabled
	if req.DefaultModel != "" {
		update.DefaultModel = webStringPtr(strings.TrimSpace(req.DefaultModel))
	}
	if req.SupportedModels != nil {
		models := chatWebTrimNames(req.SupportedModels)
		update.SupportedModels = &models
	}
	update.SetDefaultProvider = req.SetDefaultProvider

	if _, err := agentconfig.UpdateProviderConfig(path, update); err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	chatWebRefreshSessionConfig()
	chatWebInvalidateRuntimeProvider(req.Name)
	resp := map[string]interface{}{
		"status":   "ok",
		"provider": req.Name,
	}
	// 回传本次保存 key 的掩码（保存时明文在请求里，无需再读 Key Store），
	// 前端保存成功后立即显示；未携带 key 的普通保存不带该字段。
	if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
		resp["masked"] = maskAPIKeyForDisplay(strings.TrimSpace(*req.APIKey))
	}
	writeWebAPIJSON(w, http.StatusOK, resp)
}

func HandleChatWebAPIConfigProvidersCopy(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req struct {
		Source      string `json:"source"`
		Target      string `json:"target"`
		IncludeAuth bool   `json:"include_auth"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}
	req.Target = strings.TrimSpace(req.Target)
	err = agentconfig.CopyProviderConfig(path, req.Source, req.Target, req.IncludeAuth)
	if err != nil {
		switch err {
		case agentconfig.ErrProviderCopyName:
			chatWebWriteError(w, http.StatusBadRequest, err)
		case agentconfig.ErrProviderCopySource:
			chatWebWriteError(w, http.StatusNotFound, err)
		case agentconfig.ErrProviderCopyConflict:
			chatWebWriteError(w, http.StatusConflict, err)
		default:
			chatWebWriteError(w, http.StatusInternalServerError, &webConfigError{msg: "failed to copy provider configuration"})
		}
		return
	}
	chatWebRefreshSessionConfig()
	writeWebAPIJSON(w, http.StatusOK, map[string]string{"status": "ok", "provider": req.Target})
}

// ---------------------------------------------------------------------------
// POST /web/api/config/providers/delete — 删除 provider
// ---------------------------------------------------------------------------

// HandleChatWebAPIConfigProvidersDelete 删除一个或多个 provider（含其
// capabilities 等子节点；不级联清理默认指向，由前端先切换默认值）。
func HandleChatWebAPIConfigProvidersDelete(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req chatWebProviderDeleteRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	names := chatWebTrimNames(req.Names)
	if len(names) == 0 {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("provider names"))
		return
	}
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}
	result, err := agentconfig.DeleteProvidersConfig(path, agentconfig.ProviderDeleteRequest{
		Names:        names,
		ClearDefault: true, // Web 管理删除默认 provider 时同时清空默认指向
	})
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if len(result.Blocked) > 0 {
		chatWebWriteError(w, http.StatusBadRequest, &webConfigError{msg: result.Blocked[0].Message})
		return
	}
	if len(result.Deleted) == 0 {
		chatWebWriteError(w, http.StatusBadRequest, &webConfigError{msg: "provider not found: " + strings.Join(result.NotFound, ", ")})
		return
	}
	chatWebRefreshSessionConfig()
	for _, name := range result.Deleted {
		chatWebInvalidateRuntimeProvider(name)
	}
	writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{
		"status": "ok",
		"names":  result.Deleted,
	})
}

// ---------------------------------------------------------------------------
// POST /web/api/config/providers/enabled — 启用 / 禁用
// ---------------------------------------------------------------------------

// HandleChatWebAPIConfigProvidersEnabled 批量设置 provider 的 enabled 状态。
func HandleChatWebAPIConfigProvidersEnabled(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req chatWebProviderEnabledRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	names := chatWebTrimNames(req.Names)
	if len(names) == 0 {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("provider names"))
		return
	}
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}
	if _, err := agentconfig.SetProvidersEnabledConfig(path, names, req.Enabled); err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	chatWebRefreshSessionConfig()
	for _, name := range names {
		chatWebInvalidateRuntimeProvider(name)
	}
	writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "ok",
		"enabled": req.Enabled,
		"names":   names,
	})
}

// ---------------------------------------------------------------------------
// POST /web/api/config/providers/fetch-models — 拉取 provider 的模型列表
// ---------------------------------------------------------------------------

// HandleChatWebAPIConfigProvidersFetchModels 调用 provider 的 GET /models
// 端点拉取模型清单（复用 login/doctor 的 validateProviderModels），供前端
// “获取模型列表”按钮填充支持模型列表。name 存在时以磁盘已保存配置为基底
// （含 api key / proxy / headers）；否则用请求中的 protocol / base_url /
// api_key 临时构造，支持新增 provider 前先探测。api_key 只用于本次请求，
// 不会写进磁盘配置。
//
// 拉取结果会按 aicli login 同源的 model card 分类链路按协议分组：响应中
// models 只包含与 provider 协议一致的主组模型；其他协议模型归入 groups
// （含各自协议与模型列表），other_models_count 为被过滤的模型总数，
// models_total 为归一化后的全量模型数。分类不可用时 models 退化为原始
// 全量列表。
func HandleChatWebAPIConfigProvidersFetchModels(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req chatWebProviderFetchModelsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}

	var provider agentconfig.Provider
	session := chatWebSession()
	if session != nil && session.Config != nil {
		if saved, ok := session.Config.Providers.Items[req.Name]; ok {
			provider = saved
		}
	}
	if req.Name == "" && strings.TrimSpace(req.BaseURL) == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("provider name 或 base_url"))
		return
	}
	if strings.TrimSpace(provider.BaseURL) == "" && strings.TrimSpace(req.BaseURL) == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("base_url（provider 未保存时需要）"))
		return
	}
	if provider.BaseURL == "" {
		provider.Protocol = strings.TrimSpace(req.Protocol)
		provider.BaseURL = strings.TrimSpace(req.BaseURL)
	}
	if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
		// 内联 key 优先（与 login 的 providerModelsAPIKey 语义一致）。
		provider.APIKey = strings.TrimSpace(*req.APIKey)
	}

	result, err := validateProviderModels(providerModelsValidationRequest{
		Config:        configPtrOrNil(session),
		Provider:      provider,
		LoginProtocol: req.Protocol,
		ModelsPath:    req.ModelsPath,
		Timeout:       15 * time.Second,
	})
	if err != nil {
		chatWebWriteError(w, http.StatusBadGateway, err)
		return
	}
	// 探测该 models 端点是否校验 API key：部分网关（如 opencode.ai）的
	// GET /models 是公开端点，匿名也能拉取完整列表——此时“获取模型列表成功”
	// 不代表 key 有效，必须明确提示用户，避免把无效 key 误判为已生效。
	authNotice := ""
	probeClient := probeClientForProvider(session, &provider)
	if modelsEndpointAllowsAnonymous(probeClient, result.Endpoint, normalizeLoginProtocol(req.Protocol, provider.AuthMode)) {
		authNotice = "该模型列表端点未校验 API key（匿名可访问），获取模型列表成功不代表 key 有效；key 是否有效请以聊天/补全请求为准。"
	}
	groupingProtocol := resolveProviderFetchModelsLoginProtocol(req.Protocol, provider)
	requestedProtocol := strings.TrimSpace(req.Protocol)
	if requestedProtocol == "" {
		requestedProtocol = groupingProtocol
	}
	var probeEvidence map[string]providerops.ProtocolEvidence
	var probeWarnings []string
	runtimeProtocol := runtimeProtocolForLoginProtocol(groupingProtocol)
	if !req.SkipModelProbe &&
		!strings.EqualFold(strings.TrimSpace(provider.AuthMode), agentconfig.AuthKeyTypeOAuth) &&
		!strings.EqualFold(runtimeProtocol, providerLoginProtocolOpenAIImage) {
		probeProvider := provider
		if runtimeProtocol != "" {
			probeProvider.Protocol = runtimeProtocol
		}
		probeResult := providerops.ProbeModelsForClassification(providerops.ClassificationProbeRequest{
			Context:              r.Context(),
			Config:               configPtrOrNil(session),
			ProviderName:         req.Name,
			Provider:             probeProvider,
			CurrentLoginProtocol: groupingProtocol,
			Models:               result.Models,
			DefaultModel:         provider.DefaultModel,
			MaxModels:            providerops.ClassificationProbeDefaultMaxModels,
			Budget:               providerops.ClassificationProbeDefaultBudget,
			RequestTimeout:       providerops.ClassificationProbeDefaultRequestTimeout,
			MaxConcurrency:       providerops.ClassificationProbeDefaultConcurrency,
		})
		probeEvidence = probeResult.Evidence
		probeWarnings = append(probeWarnings, probeResult.Warnings...)
	}
	response := map[string]interface{}{
		"status":      "ok",
		"endpoint":    result.Endpoint,
		"models":      providerModelIDs(result.Models),
		"auth_notice": authNotice,
	}
	if len(probeWarnings) > 0 {
		response["warnings"] = probeWarnings
	}
	// 与 aicli login 同源的按协议分类：聚合网关（如 new-api）的 /models 会
	// 同时列出 gpt-*/claude-*/gemini-* 等多协议模型，provider 只绑定一种
	// 协议，直接把全量 ID 合并进 supported_models 会污染配置。这里按
	// 真实补全探测结果分组（模型卡只补充能力/回退提示），只把与 provider
	// 协议一致的主组作为 models 返回，其他协议组放入 groups 供前端提示
	// （需要时走「自动导入」生成独立 provider）。探测未启用时退化为模型卡
	// 分类；分类不可用时退化为原始全量列表（旧行为）。
	//
	// 主组内部再区分 verified / assumed：verified 是实测支持的协议（图片
	// 模型除外，仍按卡片）；assumed 是探测无法定性/未探测而回退到
	// model_cards 或当前协议的模型。openai 协议沿用旧行为并入 assumed；
	// codex/anthropic 等协议只合并 verified，assumed 单独放入 assumed_models
	// 供前端提示，不并入 supported_models。
	var classification *providerFetchModelsClassification
	if probeEvidence != nil {
		classification = classifyProviderFetchedModelsWithEvidence(req.Name, provider, requestedProtocol, groupingProtocol, result.Models, configPtrOrNil(session), probeEvidence)
	} else {
		classification = classifyProviderFetchedModels(req.Name, provider, requestedProtocol, groupingProtocol, result.Models, configPtrOrNil(session))
	}
	if classification != nil {
		primaryCount := len(classification.PrimaryModels)
		models := classification.PrimaryModels
		if !strings.EqualFold(classification.RuntimeProtocol, "openai") && len(classification.AssumedModels) > 0 {
			models = classification.VerifiedModels
			response["assumed_models"] = providerModelIDs(classification.AssumedModels)
		}
		response["models"] = providerModelIDs(models)
		response["models_total"] = classification.TotalModels
		response["verified_models_count"] = len(classification.VerifiedModels)
		response["assumed_models_count"] = len(classification.AssumedModels)
		response["protocol"] = classification.RuntimeProtocol
		response["login_protocol"] = classification.LoginProtocol
		response["groups"] = classification.Groups
		response["other_models_count"] = classification.TotalModels - primaryCount
		// 前端「获取模型列表」会整体覆盖 supported_models 与 reasoning 配置，
		// 这里为可合并的模型（主组 verified + assumed）返回按模型元数据重新
		// 匹配的 reasoning 字段。assumed 也返回，保证“手动合并”按钮追加的
		// 模型行同样带元数据回显。
		response["model_metadata"] = buildProviderFetchModelMetadata(req.Name, groupingProtocol, provider, classification.PrimaryModels, configPtrOrNil(session))
	} else {
		// 分类不可用（极端环境）：退化为旧行为返回全量模型列表，元数据同样
		// 按全量清单匹配，避免前端拿到旧 reasoning 配置。
		response["model_metadata"] = buildProviderFetchModelMetadata(req.Name, groupingProtocol, provider, result.Models, configPtrOrNil(session))
	}
	writeWebAPIJSON(w, http.StatusOK, response)
}

// ---------------------------------------------------------------------------
// POST /web/api/config/providers/probe-models — 探测模型协议支持
// ---------------------------------------------------------------------------

// providerProbeMaxModels 单次探测的模型数上限：防止误传全量列表把网关打挂。
const providerProbeMaxModels = 200

// HandleChatWebAPIConfigProvidersProbeModels 对请求中的模型清单做跨协议
// 最小补全探测（provider_model_probe.go），返回模型 × 协议结论矩阵。
// 连接参数解析与 fetch-models 一致：已保存 provider 以磁盘配置为基底
// （含 key / proxy / headers），内联 api_key / base_url / protocol 优先；
// api_key 只用于本次请求，不写磁盘。write_back（默认 true）把 supported
// 结论写回用户级 model_cards.yaml 作为回退提示；实时探测仍是协议主证据。
func HandleChatWebAPIConfigProvidersProbeModels(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req chatWebProviderProbeModelsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	models := chatWebTrimNames(req.Models)
	if len(models) == 0 {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("models"))
		return
	}
	if len(models) > providerProbeMaxModels {
		chatWebWriteError(w, http.StatusBadRequest, &webConfigError{msg: fmt.Sprintf("一次最多探测 %d 个模型（收到 %d 个）", providerProbeMaxModels, len(models))})
		return
	}
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}

	var provider agentconfig.Provider
	session := chatWebSession()
	if session != nil && session.Config != nil {
		if saved, ok := session.Config.Providers.Items[req.Name]; ok {
			provider = saved
		}
	}
	if req.Name == "" && strings.TrimSpace(req.BaseURL) == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("provider name 或 base_url"))
		return
	}
	if strings.TrimSpace(provider.BaseURL) == "" && strings.TrimSpace(req.BaseURL) == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("base_url（provider 未保存时需要）"))
		return
	}
	if provider.BaseURL == "" {
		provider.Protocol = strings.TrimSpace(req.Protocol)
		provider.BaseURL = strings.TrimSpace(req.BaseURL)
	}
	if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
		provider.APIKey = strings.TrimSpace(*req.APIKey)
	}
	if strings.EqualFold(strings.TrimSpace(provider.AuthMode), agentconfig.AuthKeyTypeOAuth) {
		chatWebWriteError(w, http.StatusBadRequest, &webConfigError{msg: "OAuth provider 不支持 API key 自动探测"})
		return
	}
	if strings.TrimSpace(providerModelsAPIKey(provider)) == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("api key"))
		return
	}

	currentLoginProtocol := resolveProviderFetchModelsLoginProtocol(req.Protocol, provider)
	currentRuntimeProtocol := runtimeProtocolForLoginProtocol(currentLoginProtocol)
	protocols := req.Protocols
	if len(protocols) == 0 {
		// 缺省探测矩阵：当前协议 + 三大通用协议（gemini 仅显式指定时探测，
		// 其 URL 结构差异大、且聚合网关较少托管）。
		protocols = []string{currentRuntimeProtocol, "openai", "anthropic", "codex"}
	}

	results := runProviderModelProbes(providerModelProbeRequest{
		Config:    configPtrOrNil(session),
		Provider:  provider,
		Models:    models,
		Protocols: protocols,
		Timeout:   15 * time.Second,
	})

	// 当前协议下实测支持的模型：可直接合并进 supported_models。
	supported := make([]string, 0, len(results))
	for _, result := range results {
		for _, probe := range result.Probes {
			if strings.EqualFold(probe.Protocol, currentRuntimeProtocol) && probe.Verdict == string(probeVerdictSupported) {
				supported = append(supported, result.Model)
				break
			}
		}
	}

	writeBack := true
	if req.WriteBack != nil {
		writeBack = *req.WriteBack
	}
	writtenCards := []string(nil)
	cardsPath := ""
	writeBackError := ""
	if writeBack {
		cards, resolvedPath, writeErr := appendProviderModelProbeCards(configPtrOrNil(session), req.Name, provider, results)
		writtenCards = cards
		cardsPath = resolvedPath
		if writeErr != nil {
			writeBackError = writeErr.Error()
		}
	}

	response := map[string]interface{}{
		"status":             "ok",
		"protocol":           currentRuntimeProtocol,
		"results":            results,
		"supported_models":   supported,
		"written_cards":      writtenCards,
		"user_cards_path":    cardsPath,
		"write_back_error":   writeBackError,
		"write_back_enabled": writeBack,
	}
	writeWebAPIJSON(w, http.StatusOK, response)
}

// ---------------------------------------------------------------------------
// POST /web/api/config/providers/auto-import — 自动导入 Provider
// ---------------------------------------------------------------------------

// HandleChatWebAPIConfigProvidersAutoImport 一键生成并保存 provider 配置，
// 逻辑与 `aicli login --provider <name> --base-url <url> --api-key <key>`
// 完全同源（复用 provider_login.go 的 runProviderLogin）：探测/校验协议、
// 拉取并校验 models 列表、按 model card 分组生成 api_path / forward_url /
// default_model / supported_models / model_capabilities，并把 API key 写入
// Key Store（auth.json），provider 定义落所属配置（providers.yaml 若存在），
// 只落 api_key_ref。无交互（Interactive
// 关闭），任何需要人工输入的环节直接报错，不会挂起。
func HandleChatWebAPIConfigProvidersAutoImport(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req chatWebProviderAutoImportRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.BaseURL = strings.TrimSpace(req.BaseURL)
	req.APIKey = strings.TrimSpace(req.APIKey)
	req.Protocol = strings.TrimSpace(req.Protocol)
	if req.Name == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("provider name"))
		return
	}
	if req.BaseURL == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("base_url"))
		return
	}
	if req.APIKey == "" {
		chatWebWriteError(w, http.StatusBadRequest, errRequiredField("api_key"))
		return
	}
	if req.Protocol == "" {
		req.Protocol = providerLoginProtocolAuto
	}
	if !isSupportedLoginProtocol(req.Protocol) {
		chatWebWriteError(w, http.StatusBadRequest, fmt.Errorf("unsupported login protocol %q", req.Protocol))
		return
	}
	if strings.EqualFold(req.Protocol, "codex-oauth") {
		chatWebWriteError(w, http.StatusBadRequest, fmt.Errorf("codex-oauth 需要设备码交互，请在终端使用 aicli login 或选择 codex-apikey"))
		return
	}
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}

	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > 120*time.Second {
		timeout = 120 * time.Second
	}
	loginReq := providerLoginRequest{
		Context:        r.Context(),
		Config:         configPtrOrNil(chatWebSession()),
		ConfigPath:     path,
		ProviderName:   req.Name,
		LoginProtocol:  req.Protocol,
		BaseURL:        req.BaseURL,
		APIKey:         req.APIKey,
		DefaultModel:   strings.TrimSpace(req.DefaultModel),
		ModelsPath:     strings.TrimSpace(req.ModelsPath),
		SetDefault:     req.SetDefault,
		Interactive:    false,
		ProbeModels:    true, // Web 自动导入保留原有协议实测行为，与终端登录的交互确认独立。
		Timeout:        timeout,
		SkipSiteDetect: true, // Web 端不做站点类型探测/账号同步，保持导入快速聚焦
		SkipAccount:    true,
	}
	result, err := runProviderLogin(loginReq)
	if err != nil {
		chatWebWriteError(w, http.StatusBadGateway, err)
		return
	}

	// runProviderLogin 内部已通过 applyProviderLoginConfigUpdate 更新传入的
	// session.Config，并写盘（config.yaml + auth.json）。与其他配置端点一致，
	// 这里再按磁盘重载会话内存配置，并失效运行时缓存的 provider 实例，
	// 让 /web/api/runtime 与 /model 立即看到新配置。
	chatWebRefreshSessionConfig()
	for _, info := range result.ProviderConfigs {
		chatWebInvalidateRuntimeProvider(info.ProviderName)
	}
	writeWebAPIJSON(w, http.StatusOK, result)
}

// probeClientForProvider 返回匿名探测用的 HTTP client：复用 provider 的
// 代理/头配置（与 validateProviderModels 同源），仅覆盖短超时，避免公开端点
// 探测因慢响应拖慢整个 fetch-models 流程。
func probeClientForProvider(session *ChatSession, provider *agentconfig.Provider) *http.Client {
	var client *http.Client
	if session != nil && session.Config != nil {
		client = httpclient.GetHTTPClientWithProvider(session.Config, provider)
	}
	if client == nil {
		client = http.DefaultClient
	}
	cloned := *client
	cloned.Timeout = 6 * time.Second
	return &cloned
}

// configPtrOrNil 返回会话的 agentconfig.Config 指针；无会话时为 nil
// （validateProviderModels 在 nil 时退化为 http.DefaultClient 直连）。
func configPtrOrNil(session *ChatSession) *agentconfig.Config {
	if session == nil {
		return nil
	}
	return session.Config
}

// ---------------------------------------------------------------------------
// POST /web/api/config/chat — aicli.chat 默认偏好
// ---------------------------------------------------------------------------

// HandleChatWebAPIConfigChat 更新 aicli.chat 的默认 provider / model /
// reasoning_effort（仅写非空字段；reasoning_effort 由持久化层归一化）。
func HandleChatWebAPIConfigChat(w http.ResponseWriter, r *http.Request) {
	if !chatWebRequireMethod(w, r, http.MethodPost) {
		return
	}
	var req chatWebChatWriteRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		chatWebWriteError(w, http.StatusBadRequest, err)
		return
	}
	path, err := chatWebConfigPath()
	if err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	if path == "" {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}
	update := agentconfig.AICLIChatPreferenceUpdate{}
	if v := strings.TrimSpace(req.DefaultProvider); v != "" {
		update.DefaultProvider = webStringPtr(v)
	}
	if v := strings.TrimSpace(req.DefaultModel); v != "" {
		update.DefaultModel = webStringPtr(v)
	}
	if v := strings.TrimSpace(req.ReasoningEffort); v != "" {
		update.ReasoningEffort = webStringPtr(v)
	}
	if _, err := agentconfig.UpdateAICLIChatPreferences(path, update); err != nil {
		chatWebWriteError(w, http.StatusInternalServerError, err)
		return
	}
	chatWebRefreshSessionConfig()
	writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{"status": "ok"})
}

func webStringPtr(s string) *string { return &s }

func errRequiredField(field string) error {
	return &webConfigError{msg: field + " is required"}
}

func errNoConfigPath() error {
	return &webConfigError{msg: "no active session config path"}
}

// webConfigError 是配置端点使用的轻量错误（避免依赖 fmt 的通用包装）。
type webConfigError struct{ msg string }

func (e *webConfigError) Error() string { return e.msg }
