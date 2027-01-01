package providerops

import (
	"strings"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

// ---------------------------------------------------------------------------
// 契约入口：runtime server（backend/internal/api/runtimeapi）调用的冻结 API。
// 全部为转发/投影，逻辑本体在 classify.go / capabilities.go / catalog.go。
// ---------------------------------------------------------------------------

// ClassifyRequest 是一次 fetch-models 分类请求。
type ClassifyRequest struct {
	ProviderName           string
	RequestedLoginProtocol string // 可为 auto
	GroupingLoginProtocol  string // 必须是具体协议
	Provider               config.Provider
	Models                 []ModelInfo
	Config                 *config.Config
	// Evidence 是真实补全探测得出的协议结论；nil 表示未探测（回退模型卡提示），
	// 非 nil 表示探测已执行，未测/无法定性的模型只能按 assumed 处理。
	Evidence map[string]ProtocolEvidence
}

// Classify 等价于 commands.classifyProviderFetchedModels，nil 表示分类不可用。
func Classify(req ClassifyRequest) *Classification {
	return classifyFetchedModelsWithEvidence(
		req.ProviderName, req.Provider, req.RequestedLoginProtocol, req.GroupingLoginProtocol,
		req.Models, req.Config, req.Evidence,
	)
}

// ModelMetadata 是单个模型的元数据匹配结果：model_capabilities 条目的
// 完整字段视图（与 ChatWebConfigModel 同源，fetch-models 的 model_metadata
// 直接复用它），前端「模型编辑器」面板据此回显 /models 元数据。
type ModelMetadata struct {
	config.SessionPolicy
	ID                      string                        `json:"id"`
	Name                    string                        `json:"name"`
	ReasoningModel          bool                          `json:"reasoning_model"`
	ReasoningEfforts        []string                      `json:"reasoning_efforts,omitempty"`
	ReasoningEffortBudgets  map[string]int                `json:"reasoning_effort_budgets,omitempty"`
	DefaultReasoningEffort  string                        `json:"default_reasoning_effort,omitempty"`
	CompactReasoningEffort  string                        `json:"compact_reasoning_effort,omitempty"`
	MaxContextTokens        int                           `json:"max_context_tokens,omitempty"`
	MaxTokens               int                           `json:"max_tokens,omitempty"`
	AutoCompactRatio        float64                       `json:"auto_compact_ratio,omitempty"`
	AutoCompactTokenLimit   int                           `json:"auto_compact_token_limit,omitempty"`
	AutoCompactRoundLimit   int                           `json:"auto_compact_round_limit,omitempty"`
	AutoCompactRoundMode    string                        `json:"auto_compact_round_mode,omitempty"`
	AutoCompactMode         string                        `json:"auto_compact_mode,omitempty"`
	CompactSessionStrategy  string                        `json:"compact_session_strategy,omitempty"`
	AutoCompactPrompt       string                        `json:"auto_compact_prompt,omitempty"`
	AutoCompactResumePrompt string                        `json:"auto_compact_resume_prompt,omitempty"`
	SupportsRemoteCompact   *bool                         `json:"supports_remote_compact,omitempty"`
	ReplayReasoningContent  *bool                         `json:"replay_reasoning_content,omitempty"`
	UserAgentMode           string                        `json:"user_agent_mode,omitempty"`
	UserAgent               string                        `json:"user_agent,omitempty"`
	CodexVersion            string                        `json:"codex_version,omitempty"`
	PreferWebsockets        *bool                         `json:"prefer_websockets,omitempty"`
	UseResponsesLite        *bool                         `json:"use_responses_lite,omitempty"`
	InlineReasoning         *config.InlineReasoningConfig `json:"inline_reasoning,omitempty"`
	InputModalities         []string                      `json:"input_modalities,omitempty"`
	NativeTools             config.NativeToolCapabilities `json:"native_tools"`
}

// MetadataRequest 是一次元数据匹配请求（覆盖重匹配语义）。
type MetadataRequest struct {
	ProviderName  string
	LoginProtocol string
	Provider      config.Provider
	Models        []ModelInfo
	Config        *config.Config
}

// BuildModelCapabilities 返回 provider 编辑器可直接写入 config 的
// model_capabilities（完整 spec）。MatchMetadata 与它是同一次匹配的两个
// 投影：元数据匹配为空的模型不出现在 MatchMetadata 返回值中。
func BuildModelCapabilities(req MetadataRequest) map[string]config.ModelCapabilitySpec {
	if len(req.Models) == 0 {
		return nil
	}
	catalog, _, err := LoadModelCardCatalog(req.Config)
	if err != nil {
		// 卡片目录不可用不应阻断匹配：端点元数据与协议兼容默认值仍可用。
		catalog = nil
	}
	// 覆盖语义：不把已保存的 capabilities 作为合并基底。
	base := req.Provider
	base.ModelCapabilities = nil
	capabilities, _, _ := BuildProviderLoginModelCapabilitiesForLogin(req.ProviderName, req.LoginProtocol, base, req.Models, catalog)
	if len(capabilities) == 0 {
		return nil
	}
	return capabilities
}

// MatchMetadata 把完整能力 spec 投影为前端字段视图；无元数据的模型不出现
// 在返回值中，由调用方决定是否清空旧配置。
func MatchMetadata(req MetadataRequest) map[string]ModelMetadata {
	capabilities := BuildModelCapabilities(req)
	out := make(map[string]ModelMetadata)
	if len(capabilities) == 0 {
		return out
	}
	for _, model := range req.Models {
		modelID := strings.TrimSpace(model.ID)
		if modelID == "" {
			continue
		}
		spec, ok := capabilities[modelID]
		if !ok || ModelCapabilityIsEmpty(spec) {
			continue
		}
		// 与 GET /web/api/config 快照共用 ModelCapabilityView 投影：两条入口
		// 必须给出同一个字段集合，否则 Web 端「获取模型列表」覆盖写入的字段
		// 会多于快照回显的字段（或反之），造成保存后配置“凭空多出/少掉”。
		view := ModelCapabilityView(modelID, spec)
		out[modelID] = ModelMetadata{
			SessionPolicy:           view.SessionPolicy,
			ID:                      view.Name,
			Name:                    view.Name,
			ReasoningModel:          view.ReasoningModel,
			ReasoningEfforts:        view.ReasoningEfforts,
			ReasoningEffortBudgets:  view.ReasoningEffortBudgets,
			DefaultReasoningEffort:  view.DefaultReasoningEffort,
			CompactReasoningEffort:  view.CompactReasoningEffort,
			MaxContextTokens:        view.MaxContextTokens,
			MaxTokens:               view.MaxTokens,
			AutoCompactRatio:        view.AutoCompactRatio,
			AutoCompactTokenLimit:   view.AutoCompactTokenLimit,
			AutoCompactRoundLimit:   view.AutoCompactRoundLimit,
			AutoCompactRoundMode:    view.AutoCompactRoundMode,
			AutoCompactMode:         view.AutoCompactMode,
			CompactSessionStrategy:  view.CompactSessionStrategy,
			AutoCompactPrompt:       view.AutoCompactPrompt,
			AutoCompactResumePrompt: view.AutoCompactResumePrompt,
			SupportsRemoteCompact:   view.SupportsRemoteCompact,
			ReplayReasoningContent:  view.ReplayReasoningContent,
			UserAgentMode:           view.UserAgentMode,
			UserAgent:               view.UserAgent,
			CodexVersion:            view.CodexVersion,
			PreferWebsockets:        view.PreferWebsockets,
			UseResponsesLite:        view.UseResponsesLite,
			InlineReasoning:         config.CloneInlineReasoningConfig(view.InlineReasoning),
			InputModalities:         view.InputModalities,
			NativeTools:             view.NativeTools,
		}
	}
	return out
}
