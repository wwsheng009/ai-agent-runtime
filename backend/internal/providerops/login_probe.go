package providerops

import (
	"context"
	"strings"
	"time"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
)

// Automatic login discovery is deliberately bounded: it can incur real usage.
// Actual completion probes are primary; model cards only supplement capability
// info and serve as fallback hints when probes are inconclusive.
const (
	loginProbeMaxModels = 32
	loginProbeBudget    = 30 * time.Second
	loginProbeTimeout   = 15 * time.Second
)

type LoginProbeRequest struct {
	Config        *config.Config
	ProviderName  string
	LoginProtocol string // protocol used to fetch /models, not "auto"
	Provider      config.Provider
	Models        []ModelInfo
	Catalog       *modelcard.Catalog
	DefaultModel  string
	Timeout       time.Duration
	Confirm       ProbeConfirmation
}

type LoginProbeResult struct {
	Catalog  *modelcard.Catalog
	Models   []ModelInfo
	Probes   []ModelProbeMatrix
	Evidence map[string]ProtocolEvidence
	Warnings []string
}

// ProbeLoginModels 是 API key 登录的协议实测步骤。它会探测所有非图片模型，
// 而不是跳过已有卡片推荐的模型：实际补全请求决定协议分组，模型卡只补充
// 能力信息或在探测无法定性时回退。结果只在内存中使用，不写回 model_cards.yaml。
func ProbeLoginModels(ctx context.Context, req LoginProbeRequest) (LoginProbeResult, error) {
	result := LoginProbeResult{
		Catalog:  req.Catalog,
		Models:   req.Models,
		Evidence: make(map[string]ProtocolEvidence),
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	catalog := req.Catalog
	if catalog == nil {
		// --no-model-cards disables capability enrichment, not protocol discovery.
		// Only retain templates; do not silently re-enable builtin model cards.
		builtin, _, err := modelcard.LoadSources([]modelcard.Source{modelcard.BuiltinSource()}, true)
		if err != nil {
			return result, err
		}
		catalog = &modelcard.Catalog{Version: 1, ProviderTemplates: builtin.ProviderTemplates}
	}
	result.Catalog = catalog
	// openai_image 是图像生成协议，对话补全探测不适用，直接按模型卡/图片
	// 启发式分类，避免把图像 provider 的模型误判成 chat/codex。
	if strings.EqualFold(RuntimeProtocolForLoginProtocol(req.LoginProtocol), LoginProtocolOpenAIImage) {
		return result, nil
	}
	budget := loginProbeBudget
	if req.Timeout > 0 && req.Timeout < budget {
		budget = req.Timeout
	}
	probed, err := ProbeModelsForClassificationWithConfirmation(ClassificationProbeRequest{
		Context:              ctx,
		Config:               req.Config,
		ProviderName:         req.ProviderName,
		Provider:             req.Provider,
		CurrentLoginProtocol: req.LoginProtocol,
		Models:               req.Models,
		Catalog:              catalog,
		DefaultModel:         req.DefaultModel,
		MaxModels:            loginProbeMaxModels,
		Budget:               budget,
		RequestTimeout:       min(loginProbeTimeout, budget),
		MaxConcurrency:       ClassificationProbeDefaultConcurrency,
	}, req.Confirm)
	if err != nil {
		return result, err
	}
	// An explicit caller cancellation must stop login before credentials/config
	// are saved. Our own bounded discovery timeout is merely inconclusive.
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if probed.Evidence == nil {
		// Declining must be identical to skipping, including --no-model-cards.
		return LoginProbeResult{Catalog: req.Catalog, Models: req.Models}, nil
	}
	result.Probes = probed.Matrix
	result.Evidence = probed.Evidence
	result.Warnings = append(result.Warnings, probed.Warnings...)
	retained := make([]ModelInfo, 0, len(req.Models))
	for _, model := range req.Models {
		if item, ok := protocolEvidenceForModel(probed.Evidence, model.ID); ok && item.AllTestedUnsupported() {
			continue
		}
		retained = append(retained, model)
	}
	result.Models = retained
	return result, nil
}

// ProbeUnclassifiedLoginModels 保留历史函数名作为兼容别名；行为已改为
// 对所有非图片模型执行实测优先的协议探测。
func ProbeUnclassifiedLoginModels(ctx context.Context, req LoginProbeRequest) (LoginProbeResult, error) {
	return ProbeLoginModels(ctx, req)
}
