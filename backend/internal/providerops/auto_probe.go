package providerops

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
)

const (
	// ClassificationProbeDefaultMaxModels / Budget / RequestTimeout 控制
	// fetch-models 等自动分类入口的真实补全探测规模，避免大模型列表把上游打爆。
	ClassificationProbeDefaultMaxModels      = 32
	ClassificationProbeDefaultBudget         = 20 * time.Second
	ClassificationProbeDefaultRequestTimeout = 6 * time.Second
	ClassificationProbeDefaultConcurrency    = 6
)

// ClassificationProbeRequest 描述一次“先实测协议，再用模型卡补充信息”的探测。
type ClassificationProbeRequest struct {
	Context              context.Context
	Config               *config.Config
	ProviderName         string
	Provider             config.Provider
	CurrentLoginProtocol string
	Models               []ModelInfo
	Catalog              *modelcard.Catalog
	DefaultModel         string
	Protocols            []string
	MaxModels            int
	Budget               time.Duration
	RequestTimeout       time.Duration
	MaxConcurrency       int
}

// ClassificationProbeResult 是自动协议探测的结论：Evidence 非 nil（即使为空）
// 表示本次确实启用了实测优先语义；Matrix 保留逐模型结论供日志/排障。
type ClassificationProbeResult struct {
	Evidence         map[string]ProtocolEvidence
	Matrix           []ModelProbeMatrix
	ProbedModelIDs   []string
	UnprobedModelIDs []string
	Warnings         []string
}

// ProbeModelsForClassification 对模型列表执行有界的真实补全探测。
// 实际请求结果是协议支持的唯一强证据；模型卡只用于跳过图片模型、决定是否
// 补充测试 gemini，以及在探测无法定性时作为回退提示。
func ProbeModelsForClassification(req ClassificationProbeRequest) ClassificationProbeResult {
	result, _ := ProbeModelsForClassificationWithConfirmation(req, nil)
	return result
}

// ProbeConfirmation is called once per non-empty batch, after filtering and
// capping the targets but before starting any completion requests.
type ProbeConfirmation func(provider string, models, requests int) (bool, error)

// ProbeModelsForClassificationWithConfirmation allows the caller to decline
// the entire batch (nil evidence). A nil callback means already authorized.
func ProbeModelsForClassificationWithConfirmation(req ClassificationProbeRequest, confirm ProbeConfirmation) (ClassificationProbeResult, error) {
	result := ClassificationProbeResult{Evidence: make(map[string]ProtocolEvidence)}
	ctx := req.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}

	currentRuntime := RuntimeProtocolForLoginProtocol(req.CurrentLoginProtocol)
	if currentRuntime == "" {
		currentRuntime = "openai"
	}
	catalog := req.Catalog
	if catalog == nil {
		if loaded, _, err := LoadModelCardCatalog(req.Config); err == nil {
			catalog = loaded
		}
	}
	template, _ := ResolveProviderTemplate(catalog, currentRuntime, req.Provider)
	matchCtx := modelcard.Context{
		ProviderName:     req.ProviderName,
		LoginProtocol:    req.CurrentLoginProtocol,
		RuntimeProtocol:  currentRuntime,
		BaseURL:          req.Provider.BaseURL,
		ProviderTemplate: strings.TrimSpace(template.ID),
	}

	type candidate struct {
		index     int
		model     string
		protocols []string
		priority  int
	}
	candidates := make([]candidate, 0, len(req.Models))
	seenModels := make(map[string]bool, len(req.Models))
	defaultModel := strings.TrimSpace(req.DefaultModel)
	for index, model := range req.Models {
		modelID := config.ConcreteModelName(model.ID)
		if modelID == "" || seenModels[strings.ToLower(modelID)] {
			continue
		}
		seenModels[strings.ToLower(modelID)] = true
		if classificationModelIsImage(matchCtx, catalog, modelID) {
			continue
		}
		protocols := classificationProbeProtocols(modelID, currentRuntime, req.Protocols, catalog, matchCtx)
		if len(protocols) == 0 {
			continue
		}
		hints := classificationProtocolHints(catalog, matchCtx, modelID)
		priority := 3
		switch {
		case defaultModel != "" && strings.EqualFold(modelID, defaultModel):
			priority = 0
		case len(hints) == 0:
			priority = 1
		case !containsFoldString(hints, currentRuntime):
			priority = 2
		}
		candidates = append(candidates, candidate{
			index: index, model: modelID, protocols: protocols, priority: priority,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].priority != candidates[j].priority {
			return candidates[i].priority < candidates[j].priority
		}
		return candidates[i].index < candidates[j].index
	})

	maxModels := req.MaxModels
	if maxModels <= 0 {
		maxModels = ClassificationProbeDefaultMaxModels
	}
	if len(candidates) > maxModels {
		for _, item := range candidates[maxModels:] {
			result.UnprobedModelIDs = append(result.UnprobedModelIDs, item.model)
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"协议实测最多处理 %d 个模型；其余 %d 个未实测，将回退到 model_cards/当前协议提示。",
			maxModels, len(candidates)-maxModels,
		))
		candidates = candidates[:maxModels]
	}

	targets := make([]ModelProbeTarget, 0, len(candidates))
	requests := 0
	for _, item := range candidates {
		targets = append(targets, ModelProbeTarget{Model: item.model, Protocols: item.protocols})
		requests += len(item.protocols)
		result.ProbedModelIDs = append(result.ProbedModelIDs, item.model)
	}
	if len(targets) == 0 {
		return result, nil
	}
	if confirm != nil {
		ok, err := confirm(req.ProviderName, len(targets), requests)
		if err != nil || !ok {
			return ClassificationProbeResult{}, err
		}
		if err := ctx.Err(); err != nil {
			return ClassificationProbeResult{}, err
		}
	}

	budget := req.Budget
	if budget <= 0 {
		budget = ClassificationProbeDefaultBudget
	}
	requestTimeout := req.RequestTimeout
	if requestTimeout <= 0 {
		requestTimeout = ClassificationProbeDefaultRequestTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	result.Matrix = ProbeTargetsMatrix(ProbeTargetsRequest{
		Context:        probeCtx,
		Config:         req.Config,
		Provider:       req.Provider,
		Targets:        targets,
		Timeout:        requestTimeout,
		MaxConcurrency: req.MaxConcurrency,
	})
	result.Evidence = protocolEvidenceFromProbeMatrix(result.Matrix)
	for _, entry := range result.Matrix {
		item, ok := protocolEvidenceForModel(result.Evidence, entry.Model)
		if !ok {
			continue
		}
		switch {
		case item.AllTestedUnsupported():
			result.Warnings = append(result.Warnings, fmt.Sprintf(
				"模型 %q 的协议探测均明确不支持（%s），未自动导入/合并，请显式确认协议。",
				entry.Model, strings.Join(item.Unsupported, "、"),
			))
		case !item.HasSupported() && item.HasUnknown():
			result.Warnings = append(result.Warnings, fmt.Sprintf(
				"模型 %q 的协议探测未确认支持（可能为鉴权、限流、超时或响应不兼容），暂按 model_cards/当前协议提示处理，不代表协议验证通过。",
				entry.Model,
			))
		}
	}
	return result, nil
}

func classificationModelIsImage(ctx modelcard.Context, catalog *modelcard.Catalog, modelID string) bool {
	if providerLoginModelIDContainsImageKeyword(modelID) {
		return true
	}
	if catalog == nil {
		return false
	}
	for _, rec := range catalog.RecommendedProviderTemplates(ctx, modelID) {
		if strings.EqualFold(strings.TrimSpace(rec.Template.Protocol), LoginProtocolOpenAIImage) {
			return true
		}
	}
	return false
}

func classificationProtocolHints(catalog *modelcard.Catalog, ctx modelcard.Context, modelID string) []string {
	if catalog == nil {
		return nil
	}
	hints := make([]string, 0, 3)
	for _, rec := range catalog.RecommendedProviderTemplates(ctx, modelID) {
		if !providerLoginRecommendationsHaveNonFallback([]modelcard.RecommendedProviderTemplateMatch{rec}) {
			continue
		}
		protocol := normalizeEvidenceProtocol(rec.Template.Protocol)
		if protocol == "" || protocol == LoginProtocolOpenAIImage {
			continue
		}
		hints = appendUniqueProtocol(hints, protocol)
	}
	return hints
}

func classificationProbeProtocols(
	modelID, currentRuntime string,
	explicit []string,
	catalog *modelcard.Catalog,
	ctx modelcard.Context,
) []string {
	allowed := map[string]bool{
		"openai": true, "codex": true, "anthropic": true, "gemini": true,
	}
	add := func(out []string, protocol string) []string {
		protocol = normalizeEvidenceProtocol(protocol)
		if !allowed[protocol] {
			return out
		}
		return appendUniqueProtocol(out, protocol)
	}
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		for _, protocol := range explicit {
			out = add(out, protocol)
		}
		return out
	}
	out := make([]string, 0, 4)
	for _, protocol := range []string{"openai", "codex", "anthropic"} {
		out = add(out, protocol)
	}
	out = add(out, currentRuntime)
	if currentRuntime == "gemini" ||
		providerLoginModelIDContainsGeminiKeyword(modelID) ||
		containsFoldString(classificationProtocolHints(catalog, ctx, modelID), "gemini") {
		out = add(out, "gemini")
	}
	return out
}

func providerLoginModelIDContainsGeminiKeyword(modelID string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(modelID)), "gemini")
}
