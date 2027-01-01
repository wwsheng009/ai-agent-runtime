package commands

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/functions"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	httpclient "github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const modelCommandProviderPageSize = 10

type modelCommandProviderPickerState struct {
	Options   []string
	Preferred string
	Filter    string
	Page      int
	PageSize  int
}

type modelCommandProviderPickerResult struct {
	Selected string
	Done     bool
	Message  string
	Redraw   bool
}

type modelCommandRequest struct {
	Provider          string
	Model             string
	ReasoningEffort   string
	ShowStatus        bool
	ClearReasoning    bool
	ProviderExplicit  bool
	ModelExplicit     bool
	ReasoningExplicit bool
	// DirectApply 禁用全部交互式选择（provider/model/reasoning picker），
	// 变更直接落盘。供 web 客户端注入的 /model 命令使用：注入方无法驱动
	// TUI 的键盘交互，若弹 picker 会导致 TUI 卡在全屏选择器、web 轮询超时。
	DirectApply bool
}

func (r modelCommandRequest) HasMutation() bool {
	return r.ProviderExplicit || r.ModelExplicit || r.ReasoningExplicit || r.ClearReasoning
}

func parseModelCommandRequest(command string) (modelCommandRequest, error) {
	tokens := executor.SplitCommandTokens(command)
	if len(tokens) == 0 {
		return modelCommandRequest{}, fmt.Errorf("无效的 /model 命令")
	}
	req := modelCommandRequest{}
	for i := 1; i < len(tokens); i++ {
		tok := strings.TrimSpace(tokens[i])
		if tok == "" {
			continue
		}
		switch {
		case tok == "status" || tok == "--status":
			req.ShowStatus = true
		case tok == "clear-reasoning" || tok == "clear-reasoning-effort" || tok == "--clear-reasoning" || tok == "--clear-reasoning-effort":
			req.ClearReasoning = true
		case tok == "--direct" || tok == "--no-interactive":
			req.DirectApply = true
		case tok == "--provider" || tok == "-p":
			value, next, err := consumeModelCommandValue(tokens, i)
			if err != nil {
				return req, err
			}
			req.Provider = value
			req.ProviderExplicit = true
			i = next
		case strings.HasPrefix(tok, "--provider="):
			req.Provider = strings.TrimSpace(strings.TrimPrefix(tok, "--provider="))
			req.ProviderExplicit = true
		case strings.HasPrefix(tok, "-p="):
			req.Provider = strings.TrimSpace(strings.TrimPrefix(tok, "-p="))
			req.ProviderExplicit = true
		case tok == "--model" || tok == "-m":
			value, next, err := consumeModelCommandValue(tokens, i)
			if err != nil {
				return req, err
			}
			req.Model = value
			req.ModelExplicit = true
			i = next
		case strings.HasPrefix(tok, "--model="):
			req.Model = strings.TrimSpace(strings.TrimPrefix(tok, "--model="))
			req.ModelExplicit = true
		case strings.HasPrefix(tok, "-m="):
			req.Model = strings.TrimSpace(strings.TrimPrefix(tok, "-m="))
			req.ModelExplicit = true
		case tok == "--reasoning-effort" || tok == "-r":
			value, next, err := consumeModelCommandValue(tokens, i)
			if err != nil {
				return req, err
			}
			req.ReasoningEffort = runtimetypes.NormalizeReasoningEffort(value)
			req.ReasoningExplicit = true
			i = next
		case strings.HasPrefix(tok, "--reasoning-effort="):
			req.ReasoningEffort = runtimetypes.NormalizeReasoningEffort(strings.TrimPrefix(tok, "--reasoning-effort="))
			req.ReasoningExplicit = true
		case strings.HasPrefix(tok, "-r="):
			req.ReasoningEffort = runtimetypes.NormalizeReasoningEffort(strings.TrimPrefix(tok, "-r="))
			req.ReasoningExplicit = true
		default:
			if strings.HasPrefix(tok, "-") {
				return req, fmt.Errorf("未知的 /model 参数: %s", tok)
			}
			if req.Model == "" {
				req.Model = tok
				req.ModelExplicit = true
				continue
			}
			return req, fmt.Errorf("无法解析 /model 参数: %s", tok)
		}
	}
	return req, nil
}

func consumeModelCommandValue(tokens []string, index int) (string, int, error) {
	if index+1 >= len(tokens) {
		return "", index, fmt.Errorf("参数 %s 缺少值", tokens[index])
	}
	value := strings.TrimSpace(tokens[index+1])
	if value == "" {
		return "", index, fmt.Errorf("参数 %s 缺少值", tokens[index])
	}
	return value, index + 1, nil
}

// reloadChatConfigForModelCommand refreshes the aicli config immediately
// before a /model mutation or picker interaction. Chat keeps the config in the
// session for the lifetime of the process, but providers can be added or
// changed by another command (or by the user) while chat is running. Using the
// startup snapshot here makes those providers invisible to both the picker and
// explicit provider resolution.
//
// A session assembled by tests or an embedding caller may have no real config
// file (or may use an in-memory sentinel path). In that case retain the
// existing in-memory config. An existing file, however, is authoritative: a
// parse/validation error is returned instead of silently switching with stale
// provider data.
//
// 内存优化（churn）：配置重载会走完整的分层读取 + preset 合并 + YAML
// 反序列化，单次调用即可产生数 MB 的临时分配。/web/api/runtime 这类端点
// 每次 HTTP 请求都会调用本函数，实测累计分配量可达数十 GB，把 GC 推到
// 软内存上限附近，进而抬高 RSS。这里用会话已记录的配置文件指纹
// （path+mtime+size，分层模式覆盖所有层）做守卫：指纹未变说明磁盘内容与
// 内存 Config 同源，直接跳过重载。/model 等显式需要重读的调用点可通过
// reloadChatConfigForModelCommandForced 绕过守卫。
func reloadChatConfigForModelCommand(session *ChatSession) error {
	return reloadChatConfigForModelCommandWithOptions(session, false)
}

// reloadChatConfigForModelCommandForced 忽略指纹守卫，强制重读配置文件。
// 用于调用方已知配置刚被自身改动（例如 /model 的写路径已落盘）的场景。
func reloadChatConfigForModelCommandForced(session *ChatSession) error {
	return reloadChatConfigForModelCommandWithOptions(session, true)
}

func reloadChatConfigForModelCommandWithOptions(session *ChatSession, force bool) error {
	if session == nil || session.Config == nil {
		return nil
	}

	configPath := strings.TrimSpace(session.Config.ConfigFilePath)
	if configPath == "" {
		return nil
	}
	// 守卫仅在已有可信基线时生效：指纹为空（旧会话/测试直接构造）时必须
	// 重载一次以建立基线，否则会永远把当前文件内容误判为"未变化"。
	if !force && session.configFingerprint != "" {
		fingerprint, err := chatConfigFingerprintForPath(configPath)
		if err != nil {
			// 指纹检查失败不阻断：退回原来的无条件重载语义。
			return reloadChatConfigForModelCommandUnlocked(session, configPath)
		}
		if fingerprint != "" && fingerprint == session.configFingerprint {
			return nil
		}
	}
	return reloadChatConfigForModelCommandUnlocked(session, configPath)
}

func reloadChatConfigForModelCommandUnlocked(session *ChatSession, configPath string) error {
	info, err := os.Stat(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Keep support for in-memory/test sessions whose ConfigFilePath is
			// only descriptive. InitGlobalConfig treats a missing explicit
			// path as an empty config, which would otherwise discard the
			// session's usable in-memory providers.
			return nil
		}
		return fmt.Errorf("读取本地配置文件 %s 失败: %w", configPath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("读取本地配置文件 %s 失败: 路径是目录", configPath)
	}

	reloaded, err := config.ReloadGlobalConfig(configPath)
	if err != nil {
		return fmt.Errorf("重新读取本地配置文件 %s 失败: %w", configPath, err)
	}
	if reloaded == nil {
		return fmt.Errorf("重新读取本地配置文件 %s 失败: 配置为空", configPath)
	}
	session.Config = reloaded
	rememberChatConfigFingerprint(session, configPath)
	return nil
}

func executeModelCommand(session *ChatSession, request modelCommandRequest, interactive bool, variant modelCommandVariant) error {
	if session == nil {
		return fmt.Errorf("当前没有活动会话")
	}
	// §5.5 用户交互例外：/model 输出捕获触发时刻模型尾部锚点（不进入编码器因果链）。
	if session.RuntimeEventBridge != nil {
		session.RuntimeEventBridge.recordInteractionAnchor("model")
		// /model 输出走 stdout/交互选择，不产生命令 cell；返回前清除
		// pending 标记，防止残留污染后续普通命令注入。
		defer session.RuntimeEventBridge.clearPendingInteraction()
	}
	if request.ShowStatus && !request.HasMutation() {
		return nil
	}
	if err := reloadChatConfigForModelCommand(session); err != nil {
		return err
	}
	if !request.HasMutation() {
		if !interactive {
			return nil
		}
		providerName := currentModelCommandProvider(session)
		if needProviderPickerStage(variant, request.ProviderExplicit) {
			var err error
			providerName, err = promptModelCommandProviderSelection(session, providerName)
			if err != nil {
				return err
			}
		} else {
			providerName = strings.TrimSpace(request.Provider)
			if providerName == "" {
				providerName = currentModelCommandProvider(session)
			}
		}
		providerCtx, _, err := resolveModelCommandExecutionContext(session, providerName, "")
		if err != nil {
			return err
		}
		currentModel := ""
		if strings.EqualFold(strings.TrimSpace(providerName), strings.TrimSpace(currentModelCommandProvider(session))) {
			currentModel = effectiveRuntimeModel(session)
		}
		modelName, err := promptModelCommandModelSelection(session, providerCtx.Provider, currentModel)
		if err != nil {
			return err
		}
		finalCtx, _, err := resolveModelCommandExecutionContext(session, providerName, modelName)
		if err != nil {
			return err
		}
		reasoning := runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort)
		if reasoning, err = promptModelCommandReasoningSelection(session, finalCtx.Provider, finalCtx.Model, reasoning); err != nil {
			return err
		}
		printModelCommandMappingNotice(finalCtx.RequestedModel, finalCtx.Model, true)
		return applyModelCommandSelection(session, finalCtx, finalCtx.RequestedModel, reasoning)
	}

	providerName := currentModelCommandProvider(session)
	modelName := effectiveRuntimeModel(session)
	if request.ProviderExplicit {
		providerName = request.Provider
	}
	if request.ModelExplicit {
		modelName = request.Model
	} else if request.ProviderExplicit {
		modelName = ""
	}

	providerCtx, _, err := resolveModelCommandExecutionContext(session, providerName, modelName)
	if err != nil {
		return err
	}

	reasoning := runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort)
	if request.ReasoningExplicit {
		reasoning = request.ReasoningEffort
	} else if request.ClearReasoning {
		reasoning = ""
	} else if interactive && request.ModelExplicit && !request.DirectApply {
		reasoning, err = promptModelCommandReasoningSelection(session, providerCtx.Provider, providerCtx.Model, reasoning)
		if err != nil {
			return err
		}
	}

	if request.ReasoningExplicit {
		var warning string
		reasoning, warning, err = resolveChatReasoningEffort(providerCtx.Provider, providerCtx.Model, reasoning, true)
		if err != nil {
			return err
		}
		if warning != "" {
			fmt.Fprintln(os.Stderr, warning)
		}
	}

	printModelCommandMappingNotice(providerCtx.RequestedModel, providerCtx.Model, request.ModelExplicit)
	return applyModelCommandSelection(session, providerCtx, providerCtx.RequestedModel, reasoning)
}

func currentModelCommandProvider(session *ChatSession) string {
	if session == nil {
		return ""
	}
	if provider := strings.TrimSpace(session.ProviderName); provider != "" {
		return provider
	}
	return strings.TrimSpace(session.Provider.GetProtocol())
}

func resolveModelCommandExecutionContext(session *ChatSession, providerName, modelName string) (*providerExecutionContext, map[string]interface{}, error) {
	if session == nil {
		return nil, nil, fmt.Errorf("当前没有活动会话")
	}
	cfg := session.Config
	if cfg != nil {
		return resolveProviderExecutionContext(cfg, providerName, modelName)
	}

	providerName = strings.TrimSpace(providerName)
	if providerName == "" {
		providerName = currentModelCommandProvider(session)
	}
	if providerName == "" {
		return nil, nil, fmt.Errorf("provider 配置不可用")
	}
	if session.ProviderName != "" && !strings.EqualFold(providerName, strings.TrimSpace(session.ProviderName)) {
		return nil, nil, fmt.Errorf("当前会话未绑定配置文件，无法切换到 provider %s", providerName)
	}

	provider := session.Provider
	if strings.TrimSpace(modelName) == "" {
		modelName = provider.DefaultModel
	}
	if strings.TrimSpace(modelName) == "" {
		modelName = strings.TrimSpace(session.Model)
	}
	if strings.TrimSpace(modelName) == "" {
		return nil, nil, fmt.Errorf("provider '%s' 未配置默认模型", providerName)
	}
	requestedModel := strings.TrimSpace(modelName)
	mappedModel := config.ApplyModelMapping(&provider, requestedModel)
	if strings.Contains(requestedModel, "*") || strings.Contains(mappedModel, "*") {
		return nil, nil, fmt.Errorf("provider '%s' 需要具体的模型 id，不能使用通配符 *", providerName)
	}
	return &providerExecutionContext{
		ProviderName:   providerName,
		Provider:       provider,
		Adapter:        adapter.GetAdapterOrDefault(provider.GetProtocol()),
		Model:          mappedModel,
		RequestedModel: requestedModel,
		ModelMapped:    mappedModel != requestedModel,
	}, map[string]interface{}{}, nil
}

func applyModelCommandSelection(session *ChatSession, providerCtx *providerExecutionContext, requestedModel, reasoning string) error {
	if session == nil || providerCtx == nil {
		return fmt.Errorf("当前没有活动会话")
	}

	before := snapshotChatRuntimeSelection(session)
	if err := applyChatExecutionContext(session, providerCtx, reasoning); err != nil {
		return err
	}
	session.RequestedProvider = strings.TrimSpace(providerCtx.ProviderName)
	session.RequestedModel = strings.TrimSpace(firstNonEmptyChatValue(requestedModel, providerCtx.RequestedModel, providerCtx.Model))
	session.RequestedReasoningEffort = runtimetypes.NormalizeReasoningEffort(reasoning)
	session.RouteWarnings = nil
	session.FallbackUsed = false
	session.FallbackReason = ""
	// 同目标重选也要与最新配置能力对账：配置可能在会话运行期间被调大窗口，
	// 而会话缓存的旧窗口值优先级更高，不对账就会继续显示旧值。
	reconcileChatSessionAfterConfigReload(session)
	warnIfChatSessionSyncFails(session, "toggle model", syncRuntimeSessionFromChat(session))
	if err := refreshLocalRuntimeAfterSelection(session, before.changed(session), chatActorRebuildReasonModelSelection); err != nil {
		warnIfChatSessionSyncFails(session, "refresh local runtime after model switch", err)
	}
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
	return persistModelCommandPreferences(session)
}

func applyChatExecutionContext(session *ChatSession, providerCtx *providerExecutionContext, reasoning string) error {
	if session == nil || providerCtx == nil {
		return fmt.Errorf("当前没有活动会话")
	}
	if chatRouteChanged(session, providerCtx) {
		if err := preflightChatRouteSwitch(session, providerCtx.ProviderName, providerCtx.Provider, providerCtx.Model); err != nil {
			return err
		}
	}
	installChatExecutionContext(session, providerCtx, reasoning)
	return nil
}

func chatRouteChanged(s *ChatSession, target *providerExecutionContext) bool {
	p, q := &s.Provider, &target.Provider
	return s.ProviderName != target.ProviderName || s.Model != target.Model ||
		p.GetProtocol() != q.GetProtocol() || p.BaseURL != q.BaseURL || p.APIPath != q.APIPath ||
		p.Compatibility.Profile != q.Compatibility.Profile
}

func installChatExecutionContext(session *ChatSession, providerCtx *providerExecutionContext, reasoning string) {
	// provider/model 实际变化时，旧目标的上下文窗口快照必须作废：窗口解析优先
	// 取 session.ContextWindowTokenCount，残留的旧值会让状态栏继续显示上一个
	// 模型的窗口（例如配置从 128K 上调到 1M 后仍然显示 128K）。同一目标的重复
	// 选择不清空，保证 provider 上报的窗口快照不被误删。
	if chatRouteChanged(session, providerCtx) {
		resetChatContextTokenUsage(session)
	}

	session.ProviderName = providerCtx.ProviderName
	session.Provider = providerCtx.Provider
	updateChatAccountBalanceProvider(session, providerCtx.ProviderName, providerCtx.Provider)
	session.Adapter = providerCtx.Adapter
	session.Model = providerCtx.Model
	session.ReasoningEffort = runtimetypes.NormalizeReasoningEffort(reasoning)
	session.EffectiveProvider = session.ProviderName
	session.EffectiveModel = session.Model
	session.EffectiveReasoningEffort = session.ReasoningEffort
	if session.RequestedProvider == "" {
		session.RequestedProvider = session.ProviderName
	}
	if session.RequestedModel == "" {
		session.RequestedModel = strings.TrimSpace(providerCtx.RequestedModel)
	}
	if session.RequestedReasoningEffort == "" {
		session.RequestedReasoningEffort = session.ReasoningEffort
	}

	apiPath := ""
	if session.Adapter != nil {
		apiPath = session.Adapter.GetAPIPath()
	}
	session.BaseURL = buildProviderURL(session.Provider, apiPath, session.Model)
	if session.Config != nil {
		session.HTTPClient = httpclient.GetHTTPClientWithProvider(session.Config, &session.Provider)
	}
	session.FunctionBuilder = functions.GetFunctionCallBuilder(session.Provider.GetProtocol())
	if catalog := session.FunctionCatalog; catalog != nil {
		catalog.mu.Lock()
		catalog.builder = session.FunctionBuilder
		catalog.mu.Unlock()
	}
	syncChatLoggerModelState(session)
	refreshChatTitleMetadata(session)
	publishChatModelSelectionChanged(session)
}

// publishChatModelSelectionChanged 在 provider/model/reasoning 切换落地后向
// 会话 EventBus 发布 aicli.chat.model_selection_changed：经 SSE 映射为
// model_changed,web 客户端据此重新拉取 /web/api/runtime，补齐 TUI→web 的
// 切换同步（web→TUI 方向由注入 /model --direct + pollRuntimeMeta 轮询覆盖）。
// 无 EventBus（单机无运行时宿主）时静默跳过；订阅方写路径非阻塞（SSE
// 只入队），同步发布不会拖慢切换路径。
func publishChatModelSelectionChanged(session *ChatSession) {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.EventBus == nil {
		return
	}
	session.LocalRuntimeHost.EventBus.Publish(runtimeevents.Event{
		Type:      chatWebModelSelectionChangedBusEvent,
		SessionID: chatDebugSessionID(session),
		Timestamp: time.Now().UTC(),
		Payload: map[string]interface{}{
			"provider":         strings.TrimSpace(session.ProviderName),
			"model":            strings.TrimSpace(effectiveRuntimeModel(session)),
			"reasoning_effort": strings.TrimSpace(session.ReasoningEffort),
			"base_url":         strings.TrimSpace(session.BaseURL),
		},
	})
}

func persistModelCommandPreferences(session *ChatSession) error {
	if session == nil || session.Config == nil {
		return nil
	}
	if err := persistChatPreferences(session); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: 保存 /model 偏好失败: %v\n", err)
	}
	return nil
}

func printModelCommandMappingNotice(requestedModel, resolvedModel string, enabled bool) {
	if !enabled {
		return
	}
	requestedModel = strings.TrimSpace(requestedModel)
	resolvedModel = strings.TrimSpace(resolvedModel)
	if requestedModel == "" || strings.EqualFold(requestedModel, resolvedModel) {
		return
	}
	fmt.Printf("提示: 模型已映射 %s -> %s\n", requestedModel, resolvedModel)
}

func promptModelCommandProviderSelection(session *ChatSession, current string) (string, error) {
	if session == nil {
		return "", fmt.Errorf("当前没有活动会话")
	}
	if useRuntimeSelectionPopup(session) {
		return promptModelCommandProviderSelectionPopup(session, current)
	}
	return promptModelCommandProviderSelectionLegacy(session, current)
}

func promptModelCommandProviderSelectionPopup(session *ChatSession, current string) (string, error) {
	if session == nil {
		return "", fmt.Errorf("当前没有活动会话")
	}

	options := runtimeProviderSelectionOptions(session, current)
	if len(options) == 0 {
		return "", fmt.Errorf("没有可用的 providers")
	}

	currentMatch, currentValid := matchCaseInsensitive(options, current)
	defaultOption := ""
	if !currentValid {
		defaultOption = options[0]
	}
	state := newModelCommandProviderPickerState(options, currentMatch, defaultOption, modelCommandProviderPageSize)

	notice, restoreInput := prepareRuntimeSelectionInput(session, "provider 选择")
	defer restoreInput()
	prompt := modelCommandProviderPickerPrompt(currentValid, defaultOption)
	pageOptions, _, _, _ := state.pageWindow()
	selectedIndex := initialRuntimeSelectionIndex(pageOptions, currentMatch, defaultOption)
	render := func(selected int, warning string) []string {
		return renderModelCommandProviderPickerPopupLines(state, current, currentMatch, defaultOption, notice, warning, selected)
	}
	handle := beginRuntimeSelectionPopup(session, render(selectedIndex, ""), prompt)
	defer clearRuntimeSelectionPopupHandle(session, handle)
	controller := newRuntimeSelectionController(session, handle, prompt, pageOptions, selectedIndex, render)

	for {
		text, err := chatInteractiveReadSelectionLine(session, prompt, controller)
		if err != nil {
			return "", err
		}
		text = strings.TrimSpace(normalizeQueuedInputLine(text))
		blankSelection, _ := controller.SelectedOption()
		nextState, result := applyModelCommandProviderPickerInput(state, text, blankSelection)
		state = nextState
		if result.Done {
			return result.Selected, nil
		}
		if result.Redraw {
			pageOptions, _, _, _ = state.pageWindow()
			selectedIndex = initialRuntimeSelectionIndex(pageOptions, currentMatch, defaultOption)
			render = func(selected int, warning string) []string {
				return renderModelCommandProviderPickerPopupLines(state, current, currentMatch, defaultOption, notice, warning, selected)
			}
			controller = newRuntimeSelectionController(session, handle, prompt, pageOptions, selectedIndex, render)
		}
		controller.SetWarning(result.Message)
	}
}

func promptModelCommandProviderSelectionLegacy(session *ChatSession, current string) (string, error) {
	beginDirectInteractiveOutput(session)
	options := runtimeProviderSelectionOptions(session, current)
	if len(options) == 0 {
		return "", fmt.Errorf("没有可用的 providers")
	}

	currentMatch, currentValid := matchCaseInsensitive(options, current)
	defaultOption := ""
	if !currentValid {
		defaultOption = options[0]
	}
	state := newModelCommandProviderPickerState(options, currentMatch, defaultOption, modelCommandProviderPageSize)

	notice, restoreInput := prepareRuntimeSelectionInput(session, "provider 选择")
	defer restoreInput()
	if notice != "" {
		fmt.Printf("\n%s\n", formatInteractiveSupplementPromptLine(notice))
	}

	ui.PrintSection("选择 Provider")
	switch {
	case currentMatch != "":
		writeChatMutedSuffix(os.Stdout, "  当前 provider: ", currentMatch, " (当前)")
	case current != "":
		writeChatMutedSuffix(os.Stdout, "  当前 provider: ", current, " (当前无效或已禁用)")
	default:
		fmt.Println("  当前 provider: (无)")
	}
	printModelCommandProviderPickerLegacyPage(session, state, currentMatch, defaultOption)

	prompt := modelCommandProviderPickerPrompt(currentValid, defaultOption)
	ui.PrintEmptyLine()
	for {
		text, err := chatInteractiveReadPriorityLineWithPrompt(session, context.Background(), prompt)
		if err != nil {
			return "", err
		}
		text = strings.TrimSpace(normalizeQueuedInputLine(text))
		blankSelection := ""
		pageOptions, _, _, _ := state.pageWindow()
		if currentValid {
			if state.Filter == "" {
				blankSelection = currentMatch
			} else if matched, ok := matchCaseInsensitive(state.filteredOptions(), currentMatch); ok {
				blankSelection = matched
			}
		}
		if blankSelection == "" {
			if len(pageOptions) > 0 {
				blankSelection = pageOptions[0]
			} else {
				blankSelection = defaultOption
			}
		}
		nextState, result := applyModelCommandProviderPickerInput(state, text, blankSelection)
		state = nextState
		if result.Done {
			return result.Selected, nil
		}
		ui.PrintWarning("%s", result.Message)
		if result.Redraw {
			printModelCommandProviderPickerLegacyPage(session, state, currentMatch, defaultOption)
		}
	}
}

func newModelCommandProviderPickerState(options []string, currentMatch, defaultOption string, pageSize int) modelCommandProviderPickerState {
	preferred := strings.TrimSpace(currentMatch)
	if preferred == "" {
		preferred = strings.TrimSpace(defaultOption)
	}
	state := modelCommandProviderPickerState{
		Options:   append([]string(nil), options...),
		Preferred: preferred,
		PageSize:  pageSize,
	}
	state.Page = state.pageForOption(preferred)
	return state
}

func (s modelCommandProviderPickerState) normalizedPageSize() int {
	if s.PageSize <= 0 {
		return modelCommandProviderPageSize
	}
	return s.PageSize
}

func (s modelCommandProviderPickerState) filteredOptions() []string {
	return filterLoginProviders(s.Options, s.Filter)
}

func (s modelCommandProviderPickerState) pageWindow() (items []string, page, pageCount, total int) {
	filtered := s.filteredOptions()
	total = len(filtered)
	pageSize := s.normalizedPageSize()
	if total == 0 {
		return nil, 0, 1, 0
	}
	pageCount = (total + pageSize - 1) / pageSize
	page = s.Page
	if page < 0 {
		page = 0
	}
	if page >= pageCount {
		page = pageCount - 1
	}
	start := page * pageSize
	end := min(start+pageSize, total)
	return filtered[start:end], page, pageCount, total
}

func (s modelCommandProviderPickerState) pageForOption(option string) int {
	index := indexOfCaseInsensitive(s.filteredOptions(), option)
	if index < 0 {
		return 0
	}
	return index / s.normalizedPageSize()
}

func applyModelCommandProviderPickerInput(state modelCommandProviderPickerState, input, blankSelection string) (modelCommandProviderPickerState, modelCommandProviderPickerResult) {
	input = strings.TrimSpace(input)
	if input == "" {
		if selected, ok := matchCaseInsensitive(state.Options, blankSelection); ok {
			return state, modelCommandProviderPickerResult{Selected: selected, Done: true}
		}
		return state, modelCommandProviderPickerResult{Message: "当前没有可确认的 provider，请输入名称或搜索关键词"}
	}

	// Provider 名称优先于 n/p/c 等控制命令，避免同名 provider 无法选择。
	if selected, ok := matchCaseInsensitive(state.Options, input); ok {
		return state, modelCommandProviderPickerResult{Selected: selected, Done: true}
	}

	switch strings.ToLower(input) {
	case "n", "next", ">", "+":
		return moveModelCommandProviderPickerPage(state, 1)
	case "p", "prev", "previous", "<", "-":
		return moveModelCommandProviderPickerPage(state, -1)
	case "c", "clear":
		if strings.TrimSpace(state.Filter) == "" {
			return state, modelCommandProviderPickerResult{Message: "当前没有搜索条件"}
		}
		state.Filter = ""
		state.Page = state.pageForOption(state.Preferred)
		return state, modelCommandProviderPickerResult{Message: "已清除 provider 搜索", Redraw: true}
	case "h", "help", "?":
		return state, modelCommandProviderPickerResult{Message: "用法: 当前页编号/完整名称选择；关键词或 /关键词搜索；n/p 翻页；c 清除搜索；回车确认高亮项"}
	}

	if strings.HasPrefix(input, "/") {
		return applyModelCommandProviderPickerFilter(state, strings.TrimSpace(strings.TrimPrefix(input, "/")))
	}

	if number, err := strconv.Atoi(input); err == nil {
		pageOptions, _, _, total := state.pageWindow()
		if total > 0 && number >= 1 && number <= len(pageOptions) {
			return state, modelCommandProviderPickerResult{Selected: pageOptions[number-1], Done: true}
		}
		return state, modelCommandProviderPickerResult{
			Message: fmt.Sprintf("无效编号 %d；请输入当前页 1-%d，或输入关键词搜索", number, len(pageOptions)),
		}
	}

	matched := filterLoginProviders(state.Options, input)
	if len(matched) == 1 {
		return state, modelCommandProviderPickerResult{Selected: matched[0], Done: true}
	}
	return applyModelCommandProviderPickerFilter(state, input)
}

func applyModelCommandProviderPickerFilter(state modelCommandProviderPickerState, query string) (modelCommandProviderPickerState, modelCommandProviderPickerResult) {
	state.Filter = strings.TrimSpace(query)
	state.Page = 0
	matched := state.filteredOptions()
	if state.Filter == "" {
		state.Page = state.pageForOption(state.Preferred)
		return state, modelCommandProviderPickerResult{Message: "已清除 provider 搜索", Redraw: true}
	}
	if len(matched) == 0 {
		return state, modelCommandProviderPickerResult{
			Message: fmt.Sprintf("没有匹配 %q 的 provider；可继续搜索或输入 c 清除", state.Filter),
			Redraw:  true,
		}
	}
	return state, modelCommandProviderPickerResult{
		Message: fmt.Sprintf("已按 %q 搜索，匹配 %d 个 provider", state.Filter, len(matched)),
		Redraw:  true,
	}
}

func moveModelCommandProviderPickerPage(state modelCommandProviderPickerState, delta int) (modelCommandProviderPickerState, modelCommandProviderPickerResult) {
	_, page, pageCount, total := state.pageWindow()
	if total == 0 || pageCount <= 1 {
		return state, modelCommandProviderPickerResult{Message: "当前只有一页，无需翻页"}
	}
	next := page + delta
	if next < 0 {
		return state, modelCommandProviderPickerResult{Message: "已经是第一页"}
	}
	if next >= pageCount {
		return state, modelCommandProviderPickerResult{Message: "已经是最后一页"}
	}
	state.Page = next
	return state, modelCommandProviderPickerResult{
		Message: fmt.Sprintf("第 %d/%d 页", next+1, pageCount),
		Redraw:  true,
	}
}

func modelCommandProviderPickerTitle(state modelCommandProviderPickerState) string {
	_, page, pageCount, filteredTotal := state.pageWindow()
	title := fmt.Sprintf("选择 Provider（共 %d", len(state.Options))
	if strings.TrimSpace(state.Filter) != "" {
		title += fmt.Sprintf("，搜索 %q 匹配 %d", state.Filter, filteredTotal)
	}
	return title + fmt.Sprintf("，第 %d/%d 页）", page+1, pageCount)
}

func renderModelCommandProviderPickerPopupLines(state modelCommandProviderPickerState, current, currentMatch, defaultOption, notice, warning string, selected int) []string {
	pageOptions, _, _, total := state.pageWindow()
	if total == 0 && strings.TrimSpace(warning) == "" {
		warning = "没有匹配的 provider"
	}
	hint := "提示: ↑↓ 选择，回车确认；关键词搜索；n/p 翻页；c 清除搜索；编号按当前页"
	return renderSelectionPopupLines(
		modelCommandProviderPickerTitle(state),
		"provider",
		current,
		pageOptions,
		currentMatch,
		defaultOption,
		hint,
		notice,
		warning,
		selected,
	)
}

func printModelCommandProviderPickerLegacyPage(session *ChatSession, state modelCommandProviderPickerState, currentMatch, defaultOption string) {
	pageOptions, _, _, total := state.pageWindow()
	fmt.Printf("\n  %s\n", modelCommandProviderPickerTitle(state))
	if total == 0 {
		fmt.Println("  （无匹配 provider；可继续搜索或输入 c 清除）")
	} else {
		maxLen := 0
		for _, option := range pageOptions {
			maxLen = max(maxLen, len(option))
		}
		for i, option := range pageOptions {
			summary := runtimeProviderSelectionSummary(session, option)
			suffix := ""
			switch {
			case strings.EqualFold(option, currentMatch):
				suffix = " (当前)"
			case defaultOption != "" && strings.EqualFold(option, defaultOption):
				suffix = " (默认)"
			}
			primary := fmt.Sprintf("  [%d] %-*s", i+1, maxLen, option)
			if summary != "" {
				writeChatMutedSuffix(os.Stdout, primary, "  "+summary, suffix)
			} else {
				writeChatMutedSuffix(os.Stdout, primary, suffix)
			}
		}
	}
	fmt.Println("  提示: 输入关键词或 /关键词搜索；n/p 翻页；c 清除搜索；编号按当前页；完整名称直接选择")
}

func modelCommandProviderPickerPrompt(currentValid bool, defaultOption string) string {
	base := providerSelectionPrompt(currentValid, defaultOption)
	return strings.TrimSuffix(base, ": ") + "；支持关键词搜索、n/p 翻页: "
}

func promptModelCommandModelSelection(session *ChatSession, provider config.Provider, current string) (string, error) {
	if session == nil {
		return "", fmt.Errorf("当前没有活动会话")
	}

	savedProvider := session.Provider
	savedModel := session.Model
	session.Provider = provider
	session.Model = current
	defer func() {
		session.Provider = savedProvider
		session.Model = savedModel
	}()

	selected, _, err := promptRuntimeModelSelection(session)
	return selected, err
}

func promptModelCommandReasoningSelection(session *ChatSession, provider config.Provider, modelName, current string) (string, error) {
	catalog := reasoningEffortCatalogForModel(provider, modelName)
	if !catalog.supported {
		return runtimetypes.NormalizeReasoningEffort(current), nil
	}
	selected, _, err := selectRuntimeReasoningEffort(session, current, catalog.options)
	return selected, err
}

func runtimeProviderSelectionOptions(session *ChatSession, current string) []string {
	values := make([]string, 0, 1)
	values = append(values, current)
	if session != nil && session.Config != nil {
		values = append(values, session.Config.Providers.DefaultProvider)
		for name, provider := range session.Config.Providers.Items {
			if provider.Enabled {
				values = append(values, name)
			}
		}
	}
	if session != nil && strings.TrimSpace(session.ProviderName) != "" {
		values = append(values, session.ProviderName)
	}
	return normalizeChatPickerOptions(values)
}

func runtimeProviderSelectionSummary(session *ChatSession, providerName string) string {
	providerName = strings.TrimSpace(providerName)
	if providerName == "" {
		return ""
	}
	if session != nil && session.Config != nil {
		if provider, ok := session.Config.Providers.Items[providerName]; ok {
			return describeProviderSelection(provider)
		}
	}
	if session != nil && strings.EqualFold(providerName, strings.TrimSpace(session.ProviderName)) {
		return describeProviderSelection(session.Provider)
	}
	return ""
}

func providerSelectionPrompt(currentValid bool, defaultOption string) string {
	switch {
	case currentValid:
		return "请输入选项 (回车保持当前): "
	case defaultOption != "":
		return fmt.Sprintf("请输入选项 (回车默认: %s): ", defaultOption)
	default:
		return "请输入选项: "
	}
}
