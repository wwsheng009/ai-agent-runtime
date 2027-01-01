package providerops

import (
	"strings"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
)

// ModelGroup 是 fetch-models 响应中的一个协议分组：优先按真实补全探测证据
// （与 aicli login 的自动分类同源）把 /models 返回的模型清单按 provider
// template / 协议归类；未探测或探测无法定性时才回退到 model card 提示。
// Primary=true 的组与当前 provider 协议一致，其模型才应合并进该 provider
// 的 supported_models；其余组说明上游网关还托管了其他协议的模型，应由
// 「自动导入」生成对应协议的独立 provider。
type ModelGroup struct {
	RuntimeProtocol  string   `json:"protocol"`
	LoginProtocol    string   `json:"login_protocol,omitempty"`
	ProviderTemplate string   `json:"provider_template,omitempty"`
	HasTemplate      bool     `json:"has_template"`
	Primary          bool     `json:"primary"`
	Models           []string `json:"models"`
	// OtherModels 是该组中不属于主组的模型 ID。一个模型可能同时命中多张
	// 多协议卡（如 grok-4.5 同时支持 openai/anthropic/codex），此时它会
	// 同时出现在主组和其他组里；这部分模型对当前 provider 仍然可用，不应
	// 计入“被过滤”。各组 OtherModels 之和 == 响应的 other_models_count，
	// 保证前端“过滤 N 个（protocol×count …）”提示口径自洽。
	OtherModels []string `json:"other_models,omitempty"`
}

// Classification 是一次 fetch-models 的分类结果。
// nil 表示分类不可用（model card catalog 缺失 / 分组为空等），调用方应
// 退化为旧行为（返回原始全量模型 ID 列表），保证「获取模型列表」按钮
// 在极端环境下依然可用。
type Classification struct {
	LoginProtocol   string
	RuntimeProtocol string
	Groups          []ModelGroup
	PrimaryModels   []ModelInfo
	// VerifiedModels 是主组中有真实探测支持证据的模型（图片模型不探测，
	// 仍按模型卡）；AssumedModels 是探测无法定性/未探测而回退到 model card
	// 或当前协议提示的模型。/v1/models 是 OpenAI 风格端点，openai 协议下
	// assumed 沿用旧行为合并；codex/anthropic 等协议只合并 verified，assumed
	// 单独提示，避免把未验证假定写进 supported_models。
	VerifiedModels []ModelInfo
	AssumedModels  []ModelInfo
	TotalModels    int
}

// ---------------------------------------------------------------------------
// 导出面：commands 侧 provider_fetch_models_classify.go 的薄转发层目标。
// ---------------------------------------------------------------------------

// ClassifyFetchedModels 对 /models 拉取结果做协议 / provider template 分组，
// 并选出与当前 provider 协议一致的主组（login 分类链路的复用入口）。
func ClassifyFetchedModels(
	providerName string,
	provider config.Provider,
	requestedLoginProtocol, groupingLoginProtocol string,
	models []ModelInfo,
	cfg *config.Config,
) *Classification {
	return classifyFetchedModelsWithEvidence(
		providerName, provider, requestedLoginProtocol, groupingLoginProtocol, models, cfg, nil,
	)
}

// ClassifyFetchedModelsWithEvidence 在分类时优先采用真实补全探测证据：
// evidence 为 nil 表示本次未探测，退回模型卡提示；非 nil（即使为空 map）
// 表示已执行探测，未探测到的模型只能作为 assumed，不能冒充已验证。
func ClassifyFetchedModelsWithEvidence(
	providerName string,
	provider config.Provider,
	requestedLoginProtocol, groupingLoginProtocol string,
	models []ModelInfo,
	cfg *config.Config,
	evidence map[string]ProtocolEvidence,
) *Classification {
	return classifyFetchedModelsWithEvidence(
		providerName, provider, requestedLoginProtocol, groupingLoginProtocol, models, cfg, evidence,
	)
}

// SplitProviderFetchPrimaryModels 把主组模型拆成 verified（有非 fallback 卡
// 数据支持）/ assumed（仅协议 fallback 假定）两部分。
func SplitProviderFetchPrimaryModels(
	catalog *modelcard.Catalog,
	providerName, loginProtocol string,
	provider config.Provider,
	group LoginModelGroup,
) (verified, assumed []ModelInfo) {
	return splitProviderFetchPrimaryModelsWithEvidence(catalog, providerName, loginProtocol, provider, group, nil)
}

// ProviderFetchModelHasCardBacking 判定模型在主组 template 上是否有非
// fallback 卡片命中；组无 template（协议兜底组）时一律 false。
func ProviderFetchModelHasCardBacking(catalog *modelcard.Catalog, ctx modelcard.Context, modelID string, group LoginModelGroup) bool {
	return providerFetchModelHasCardBacking(catalog, ctx, modelID, group)
}

// ProviderFetchGroupModelsOutsidePrimary 返回组内不属于主组的模型 ID，
// 用于跨组去重后的“被过滤”计数。
func ProviderFetchGroupModelsOutsidePrimary(models []ModelInfo, primaryIDs map[string]struct{}) []string {
	return providerFetchGroupModelsOutsidePrimary(models, primaryIDs)
}

// MatchFetchedModelMetadata 为 fetch-models 拉取到的模型重新匹配 reasoning
// 元数据（覆盖语义：已保存 capabilities 不参与合并），返回 model id →
// 前端 reasoning 编辑器可直接回显的配置视图。
func MatchFetchedModelMetadata(
	providerName, loginProtocol string,
	provider config.Provider,
	models []ModelInfo,
	cfg *config.Config,
) map[string]ChatWebConfigModel {
	return matchFetchedModelMetadata(providerName, loginProtocol, provider, models, cfg)
}

// classifyFetchedModels 复用 aicli login 的模型分类链路
// （NormalizeModelsForProtocol →
// groupProviderLoginModelsByProviderTemplate →
// ensureExplicitProviderLoginModelGroup →
// selectPrimaryProviderLoginModelGroup），把 /models 返回的混合模型清单
// 按协议 / provider template 分组，并选出与当前 provider 协议一致的主组。
// groupingLoginProtocol 必须是具体协议（login 语义中的“已校验协议”），
// requestedLoginProtocol 可为 auto；两者都不可用时应由调用方先归一化。
func classifyFetchedModels(
	providerName string,
	provider config.Provider,
	requestedLoginProtocol, groupingLoginProtocol string,
	models []ModelInfo,
	cfg *config.Config,
) *Classification {
	return classifyFetchedModelsWithEvidence(
		providerName, provider, requestedLoginProtocol, groupingLoginProtocol, models, cfg, nil,
	)
}

func classifyFetchedModelsWithEvidence(
	providerName string,
	provider config.Provider,
	requestedLoginProtocol, groupingLoginProtocol string,
	models []ModelInfo,
	cfg *config.Config,
	evidence map[string]ProtocolEvidence,
) *Classification {
	catalog, _, err := loadModelCardCatalog(CatalogOptions{}, cfg)
	if err != nil || catalog == nil {
		return nil
	}
	normalized := NormalizeModelsForProtocol(models, groupingLoginProtocol)
	if len(normalized) == 0 {
		return nil
	}
	groups := groupProviderLoginModelsByProviderTemplateWithEvidence(providerName, groupingLoginProtocol, requestedLoginProtocol, provider, normalized, catalog, provider.AuthMode, evidence)
	groups = ensureExplicitProviderLoginModelGroupWithEvidence(requestedLoginProtocol, provider, normalized, groups, catalog, provider.AuthMode, evidence)
	if len(groups) == 0 {
		if evidence != nil {
			// 已实测但所有模型都被网关明确拒绝：返回空分类，避免调用方
			// 退化为“合并原始全量模型列表”。
			return &Classification{
				LoginProtocol:   NormalizeLoginProtocol(groupingLoginProtocol, provider.AuthMode),
				RuntimeProtocol: RuntimeProtocolForLoginProtocol(groupingLoginProtocol),
				TotalModels:     len(normalized),
			}
		}
		return nil
	}
	primaryIndex := selectPrimaryProviderLoginModelGroup(groups, requestedLoginProtocol, provider, catalog)
	if primaryIndex < 0 {
		return nil
	}
	primary := groups[primaryIndex]
	verified, assumed := splitProviderFetchPrimaryModelsWithEvidence(catalog, providerName, groupingLoginProtocol, provider, primary, evidence)
	out := &Classification{
		LoginProtocol:   primary.LoginProtocol,
		RuntimeProtocol: primary.RuntimeProtocol,
		PrimaryModels:   primary.Models,
		VerifiedModels:  verified,
		AssumedModels:   assumed,
		TotalModels:     len(normalized),
	}
	primaryIDs := make(map[string]struct{}, len(primary.Models))
	for _, id := range ModelIDs(primary.Models) {
		primaryIDs[id] = struct{}{}
	}
	for i, group := range groups {
		entry := ModelGroup{
			RuntimeProtocol:  group.RuntimeProtocol,
			LoginProtocol:    group.LoginProtocol,
			ProviderTemplate: group.ProviderTemplate.ID,
			HasTemplate:      group.HasTemplate,
			Primary:          i == primaryIndex,
			Models:           ModelIDs(group.Models),
		}
		if i != primaryIndex {
			entry.OtherModels = providerFetchGroupModelsOutsidePrimary(group.Models, primaryIDs)
		}
		out.Groups = append(out.Groups, entry)
	}
	return out
}

// splitProviderFetchPrimaryModels 把主组模型拆成“有卡数据支持”（verified）
// 与“仅靠当前协议 fallback 假定”（assumed）两部分。判定与
// groupProviderLoginModelsByProviderTemplate 使用完全相同的上下文（同一
// catalog、同一 currentTemplate fallback 语义）：模型对主组 template 有
// 非 fallback 卡片命中才算 verified；否则即 assumed。
func splitProviderFetchPrimaryModels(
	catalog *modelcard.Catalog,
	providerName, loginProtocol string,
	provider config.Provider,
	group LoginModelGroup,
) (verified, assumed []ModelInfo) {
	return splitProviderFetchPrimaryModelsWithEvidence(catalog, providerName, loginProtocol, provider, group, nil)
}

func splitProviderFetchPrimaryModelsWithEvidence(
	catalog *modelcard.Catalog,
	providerName, loginProtocol string,
	provider config.Provider,
	group LoginModelGroup,
	evidence map[string]ProtocolEvidence,
) (verified, assumed []ModelInfo) {
	runtimeProtocol := RuntimeProtocolForLoginProtocol(loginProtocol)
	currentTemplate, _ := ResolveProviderTemplate(catalog, runtimeProtocol, provider)
	ctx := modelcard.Context{
		ProviderName:     providerName,
		LoginProtocol:    loginProtocol,
		RuntimeProtocol:  runtimeProtocol,
		BaseURL:          provider.BaseURL,
		ProviderTemplate: strings.TrimSpace(currentTemplate.ID),
	}
	for _, model := range group.Models {
		if evidence != nil {
			if item, ok := protocolEvidenceForModel(evidence, model.ID); ok {
				if item.Supports(group.RuntimeProtocol) {
					verified = append(verified, model)
				} else {
					assumed = append(assumed, model)
				}
				continue
			}
			// 图片模型不做补全探测，仍由模型卡/图片启发式确认。
			if group.RuntimeProtocol == LoginProtocolOpenAIImage || providerLoginModelIDContainsImageKeyword(model.ID) {
				if providerFetchModelHasCardBacking(catalog, ctx, model.ID, group) {
					verified = append(verified, model)
				} else {
					assumed = append(assumed, model)
				}
				continue
			}
			// 已启用探测但该模型因数量/时间预算未测：只能按假定处理。
			assumed = append(assumed, model)
			continue
		}
		if providerFetchModelHasCardBacking(catalog, ctx, model.ID, group) {
			verified = append(verified, model)
		} else {
			assumed = append(assumed, model)
		}
	}
	return verified, assumed
}

// providerFetchModelHasCardBacking 判定模型在主组 template 上是否有非
// fallback 卡片命中。组本身无 template（协议兜底组）时一律视为 assumed。
func providerFetchModelHasCardBacking(catalog *modelcard.Catalog, ctx modelcard.Context, modelID string, group LoginModelGroup) bool {
	if catalog == nil || !group.HasTemplate {
		return false
	}
	for _, recommendation := range catalog.RecommendedProviderTemplates(ctx, modelID) {
		if !sameProviderLoginTemplateID(recommendation.Template, group.ProviderTemplate) {
			continue
		}
		for _, applied := range recommendation.Applied {
			if !applied.Fallback {
				return true
			}
		}
	}
	return false
}

// providerFetchGroupModelsOutsidePrimary 返回组内不属于主组的模型 ID，
// 用于跨组去重后的“被过滤”计数（一个模型命中多组时只计入不含它的组）。
func providerFetchGroupModelsOutsidePrimary(models []ModelInfo, primaryIDs map[string]struct{}) []string {
	out := make([]string, 0, len(models))
	for _, id := range ModelIDs(models) {
		if _, ok := primaryIDs[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

// ResolveFetchModelsLoginProtocol 归一化 fetch-models 请求中的协议：
// 表单协议为空 / auto 时回退到 provider 已保存协议；仍不可用则按 openai
// 处理（与 fetchModels 对空协议的 models path 解析默认一致）。
func ResolveFetchModelsLoginProtocol(requested string, provider config.Provider) string {
	requested = strings.TrimSpace(requested)
	if requested != "" && !IsAutoLoginProtocol(requested) {
		return NormalizeLoginProtocol(requested, provider.AuthMode)
	}
	if protocol := LoginProtocolFromProvider(provider, provider.AuthMode); protocol != "" && !IsAutoLoginProtocol(protocol) {
		return NormalizeLoginProtocol(protocol, provider.AuthMode)
	}
	return "openai"
}

// matchFetchedModelMetadata 为 fetch-models 本次拉取到的模型重新匹配
// reasoning 相关元数据（/models 端点自带元数据 → model card → 协议兼容默认值，
// 与 aicli login 的 buildProviderLoginModelCapabilitiesForLogin 同源），返回
// model id → 前端 reasoning 编辑器可直接回显的字段视图。
//
// 与 login 的关键差异：这里刻意传入空的 existing capabilities——「获取模型
// 列表」是“覆盖重匹配”语义，已保存的旧 reasoning 配置不参与合并，否则旧值会
// 作为最高优先级遮蔽元数据匹配结果（用户执行获取后仍看到过期配置）。
// 元数据匹配为空的模型不进入返回值，由前端按“无元数据 → 清空旧配置”处理。
func matchFetchedModelMetadata(
	providerName, loginProtocol string,
	provider config.Provider,
	models []ModelInfo,
	cfg *config.Config,
) map[string]chatWebConfigModel {
	matched := MatchMetadata(MetadataRequest{
		ProviderName:  providerName,
		LoginProtocol: loginProtocol,
		Provider:      provider,
		Models:        models,
		Config:        cfg,
	})
	out := make(map[string]chatWebConfigModel, len(matched))
	for id, meta := range matched {
		out[id] = ModelCapabilityView(meta.Name, config.ModelCapabilitySpec{
			SessionPolicy:           meta.SessionPolicy,
			ReasoningModel:          meta.ReasoningModel,
			ReasoningEfforts:        meta.ReasoningEfforts,
			ReasoningEffortBudgets:  meta.ReasoningEffortBudgets,
			DefaultReasoningEffort:  meta.DefaultReasoningEffort,
			CompactReasoningEffort:  meta.CompactReasoningEffort,
			MaxContextTokens:        meta.MaxContextTokens,
			MaxTokens:               meta.MaxTokens,
			AutoCompactRatio:        meta.AutoCompactRatio,
			AutoCompactTokenLimit:   meta.AutoCompactTokenLimit,
			AutoCompactRoundLimit:   meta.AutoCompactRoundLimit,
			AutoCompactRoundMode:    meta.AutoCompactRoundMode,
			AutoCompactMode:         meta.AutoCompactMode,
			CompactSessionStrategy:  meta.CompactSessionStrategy,
			AutoCompactPrompt:       meta.AutoCompactPrompt,
			AutoCompactResumePrompt: meta.AutoCompactResumePrompt,
			SupportsRemoteCompact:   meta.SupportsRemoteCompact,
			ReplayReasoningContent:  meta.ReplayReasoningContent,
			UserAgentMode:           meta.UserAgentMode,
			UserAgent:               meta.UserAgent,
			CodexVersion:            meta.CodexVersion,
			InlineReasoning:         meta.InlineReasoning,
			InputModalities:         meta.InputModalities,
			NativeTools:             meta.NativeTools,
		})
	}
	return out
}
