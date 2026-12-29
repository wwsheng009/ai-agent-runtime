package commands

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimechatcore "github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextreconcile"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/tokenestimate"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const chatcoreReasoningMetadataKey = "chatcore_reasoning_content"

// sharedChatDefaultAutoCompactRatio is the single CLI fallback ratio used when a
// model capability does not declare AutoCompactTokenLimit / AutoCompactRatio.
// Keep aligned with agent preflight and compactruntime defaults (0.8).
const sharedChatDefaultAutoCompactRatio = 0.8
const sharedChatDefaultContextWindowTokens = 256000

// chatSessionImageArtifactDir returns the session-local directory for
// persisting image attachment copies. Returns empty string if unavailable.
func chatSessionImageArtifactDir(session *ChatSession) string {
	if session == nil {
		return ""
	}
	if session.RuntimeSession != nil && strings.TrimSpace(session.SessionDir) != "" {
		return filepath.Join(session.SessionDir, session.RuntimeSession.ID+".artifacts", "images")
	}
	if strings.TrimSpace(session.SessionDir) != "" {
		return filepath.Join(session.SessionDir, "images")
	}
	return ""
}

var executeToolLoop = runtimechatcore.ExecuteToolLoop
var autoCompactSharedChatHistory = maybeAutoCompactSharedChatHistory

type aicliChatExecutor interface {
	Execute(ctx context.Context, session *ChatSession, prompt string) (string, error)
	RuntimeDescriptor() aicliRuntimeExecutorDescriptor
	ToolAvailable(session *ChatSession, toolName string) bool
}

// runtimeServerURLProvider 是 aicliChatExecutor 的可选扩展接口：返回当前
// 连接的 runtime-server 基础地址（含 scheme 与 host，末尾不带 /）。
// 仅 HTTP 传输模式的 executor 需要实现；非 server 模式不必实现。
type runtimeServerURLProvider interface {
	RuntimeServerURL() string
}

type aicliRuntimeExecutorDescriptor struct {
	Core          runtimechat.RuntimeCoreDescriptor `json:"core"`
	Transport     string                            `json:"transport"`
	RuntimeEvents bool                              `json:"runtime_events"`
}

const (
	aicliRuntimeTransportInProcess = "in_process"
	aicliRuntimeTransportHTTP      = "http"
	aicliRuntimeTransportLegacy    = "legacy_in_process"
)

func newAICLIActorRuntimeDescriptor(transport string) aicliRuntimeExecutorDescriptor {
	return aicliRuntimeExecutorDescriptor{
		Core:          runtimechat.SessionActorRuntimeCore(),
		Transport:     strings.TrimSpace(transport),
		RuntimeEvents: true,
	}
}

func (d aicliRuntimeExecutorDescriptor) unifiedActorRuntime() bool {
	return runtimechat.IsSessionActorRuntimeCore(d.Core) && strings.TrimSpace(d.Transport) != "" && d.RuntimeEvents
}

type aicliGoalContinuationExecutor interface {
	ContinueGoal(ctx context.Context, session *ChatSession) (string, error)
	// ContinueGoalWithPrompt 与 ContinueGoal 相同，但用显式提示词覆盖默认续跑
	// 提示（预算耗尽后的收尾轮使用，对齐 Codex budget_limit steering）。
	ContinueGoalWithPrompt(ctx context.Context, session *ChatSession, prompt string) (string, error)
}

// aicliRuntimeInterruptExecutor 是 aicliChatExecutor 的可选扩展接口：
// server 模式（本地 runtime host 未挂载）把用户中断（Esc/Ctrl+C）转发给
// 远端宿主的 interrupt 命令通道；本地 actor 模式不实现该接口，仍由
// localChatRuntimeHost.interruptActiveRuns 处理。
type aicliRuntimeInterruptExecutor interface {
	InterruptTurn(ctx context.Context, session *ChatSession) error
}

// aicliRuntimeCompactExecutor 同样是可选扩展接口：server 模式下 /compact
// 走远端 compact 命令（本地没有可压缩的 actor）。返回的报告字段与本地路径
// 共用 chatCompactReport。
type aicliRuntimeCompactExecutor interface {
	CompactSession(ctx context.Context, session *ChatSession, requestedMode string) (*chatCompactReport, error)
}

// aicliRuntimeBacktrackExecutor 是 aicliChatExecutor 的可选扩展接口：
// server 模式（本地 runtime host 未挂载）把 /backtrack 的读取与回退转发给
// runtime-server 的会话 backtrack API（turns/audit/preview/apply）。
type aicliRuntimeBacktrackExecutor interface {
	ListBacktrackTurns(ctx context.Context, session *ChatSession) ([]runtimechat.UserTurn, error)
	ListBacktrackAudit(ctx context.Context, session *ChatSession) ([]runtimechat.BacktrackTombstone, error)
	PreviewBacktrack(ctx context.Context, session *ChatSession, req runtimechat.BacktrackRequest) (*runtimechat.BacktrackResult, error)
	ApplyBacktrack(ctx context.Context, session *ChatSession, req runtimechat.BacktrackRequest) (*runtimechat.BacktrackResult, error)
}

type aicliSharedChatExecutor struct{}

type sharedChatExecuteOptions struct {
	ContinuationPrompt string
}

type sharedChatAutoCompactReport struct {
	Result *compactruntime.Result
	Status compactruntime.Status
}

type sharedChatPromptBudget struct {
	ActiveTurnMaxTokens                  int
	BudgetSource                         string
	BudgetSourceDetail                   string
	ResolvedProvider                     string
	ResolvedModel                        string
	ProviderContextLimit                 int
	ModelCapabilityMaxContextTokens      int
	ModelCapabilityAutoCompactRatio      float64
	ModelCapabilityAutoCompactTokenLimit int
	ModelCapabilityAutoCompactRoundLimit int
	ModelCapabilityAutoCompactRoundMode  string
}

func newAICLISharedChatExecutor() aicliChatExecutor {
	return &aicliSharedChatExecutor{}
}

func ensureChatExecutor(session *ChatSession) (aicliChatExecutor, error) {
	if session == nil {
		return nil, fmt.Errorf("chat session is nil")
	}
	// 「先渲染 UI、再异步装载能力面」的门控点：ChatExecutor 由后台装载 goroutine
	// 在 initializeChatCapabilities 里建立，而它要等工具面/skills/runtime host 就绪
	// （实测数秒到十几秒）。这里 await 而不是直接报 "not initialized"，保证第一个
	// turn 一定拿到完整工具面——只是首帧不再被它挡住。
	// 未安装后台装载的路径（同步构建 / runtime-server / 测试）直接返回 nil。
	if err := awaitChatCapabilitiesForTurn(context.Background(), session); err != nil {
		return nil, err
	}
	if session.ChatExecutor == nil {
		if session.ActorFirstReady && session.LocalRuntimeHost != nil {
			session.ChatExecutor = newAICLIActorChatExecutor()
		} else {
			return nil, fmt.Errorf("chat executor is not initialized")
		}
	}
	descriptor := session.ChatExecutor.RuntimeDescriptor()
	if !descriptor.unifiedActorRuntime() {
		return nil, fmt.Errorf("chat executor does not implement the unified SessionActor runtime contract: core=%s contract=%d transport=%s",
			descriptor.Core.Name, descriptor.Core.ContractVersion, descriptor.Transport)
	}
	return session.ChatExecutor, nil
}

func (e *aicliSharedChatExecutor) RuntimeDescriptor() aicliRuntimeExecutorDescriptor {
	return aicliRuntimeExecutorDescriptor{
		Core: runtimechat.RuntimeCoreDescriptor{
			Name:            "legacy_tool_loop",
			ContractVersion: 0,
			Lifecycle:       "turn_scoped",
			StateAuthority:  "chat_history",
			EventProtocol:   "tool_loop_events",
		},
		Transport:     aicliRuntimeTransportLegacy,
		RuntimeEvents: false,
	}
}

func (e *aicliSharedChatExecutor) Execute(ctx context.Context, session *ChatSession, prompt string) (string, error) {
	return e.execute(ctx, session, prompt, sharedChatExecuteOptions{})
}

func (e *aicliSharedChatExecutor) ContinueGoal(ctx context.Context, session *ChatSession) (string, error) {
	return e.ContinueGoalWithPrompt(ctx, session, goalAutoContinuationPrompt)
}

func (e *aicliSharedChatExecutor) ContinueGoalWithPrompt(ctx context.Context, session *ChatSession, prompt string) (string, error) {
	return e.execute(ctx, session, "", sharedChatExecuteOptions{ContinuationPrompt: prompt})
}

func (e *aicliSharedChatExecutor) execute(ctx context.Context, session *ChatSession, prompt string, opts sharedChatExecuteOptions) (execOut string, execErr error) {
	if session == nil {
		return "", fmt.Errorf("chat session is nil")
	}
	// mesh：一个 turn 的边界（S2）——翻转节点档案的 session.busy。
	// gateway：同一处边界驱动 attention（completed/error），供网关派生 Web Push。
	releaseMeshTurn := beginChatMeshTurn(session)
	defer func() { releaseMeshTurn(execErr) }()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = generatedImageToolContext(ctx, session)
	// `/skill` 默认路径的一次性 pin：消费即焚。guide 只进入本回合请求历史，
	// 工具叠加只作用于本回合 selection，均不写回会话级状态。
	skillPin := consumeSkillTurnPin(session)

	history := cloneRuntimeMessages(session.Messages)
	if len(history) == 0 && session.RuntimeSession != nil && len(session.RuntimeSession.History) > 0 {
		history = cloneRuntimeMessages(session.RuntimeSession.History)
	}
	isGoalContinuation := strings.TrimSpace(opts.ContinuationPrompt) != ""
	if isGoalContinuation {
		history = append(history, goalContinuationInstructionMessage(opts.ContinuationPrompt))
	}
	// sendMessage 已把当前 prompt 预追加到 session.Messages 并持久化；
	// executeToolLoop 会根据 req.Prompt 再次追加该用户消息，因此从历史中
	// 移除尾部重复项，避免同一 prompt 在请求上下文中出现两次。
	if !isGoalContinuation && len(history) > 0 {
		if last := &history[len(history)-1]; last.Role == "user" && last.Content == prompt {
			history = history[:len(history)-1]
		}
	}
	if skillPin != nil && strings.TrimSpace(skillPin.Guide) != "" {
		// 参考 goal 续写指令消息的先例：附加型 system 消息，只影响本次请求历史。
		history = append(history, *runtimetypes.NewSystemMessage(skillPin.Guide))
	}

	var selection *aicliFunctionSelection
	var exposureDetails *skillExposureDetails
	var exposureReport *aicliFunctionExposureReport
	if catalog := ensureFunctionCatalog(session); catalog != nil && catalog.Registry() != nil {
		selection, exposureDetails = stableSharedFunctionSelectionForRequest(session, prompt)
		selection = overlayPinnedFunctions(selection, skillPin)
		exposureReport = buildFunctionExposureReport(catalog, prompt, selection, exposureDetails)
		if session.SkillsDebug {
			printfDirectInteractiveOutput(session, "\n%s\n", formatSkillExposureDebug(exposureReport))
		}
	}

	renderer := newAICLIEventRenderer(session)
	var currentScope aicliLogScope
	scopePrompt := prompt
	provider := &aicliProviderTurnExecutor{
		session:        session,
		exposureReport: exposureReport,
		nextScope: func() aicliLogScope {
			currentScope = nextLogScope(session, scopePrompt)
			scopePrompt = ""
			return currentScope
		},
	}
	toolExec := &aicliToolExecutor{
		session: session,
		scopeProvider: func() aicliLogScope {
			return currentScope
		},
	}
	if !isGoalContinuation {
		if compactedHistory, compactReport, compactErr := autoCompactSharedChatHistory(ctx, session, history); compactErr != nil {
			emitSharedChatAutoCompactEvent(renderer, compactReport, compactErr)
			writeSessionDebugInfo(session, formatSharedChatAutoCompactDebug(compactReport, compactErr), true)
			if runtimellm.IsHistoryRejection(compactErr) {
				return "", compactErr
			}
		} else {
			history = compactedHistory
			if compactReport != nil && compactReport.Result != nil {
				emitSharedChatAutoCompactEvent(renderer, compactReport, nil)
				writeSessionDebugInfo(session, formatSharedChatAutoCompactDebug(compactReport, nil), true)
			}
		}
	}
	// P1 常驻 catalog（§4.5/§5 P1 行 1）：session-scope 抽象指令放在 auto-compact
	// 之后追加，不参与历史压缩决策；loop 的 composeInitialHistory 按 scope 把它
	// 重定位到 leading 稳定前缀，落盘时由 stripSystemMessages 剥离（prompt-only）。
	if resident := buildResidentSkillCatalogMessage(session); resident != nil {
		history = append(history, *resident)
	}
	promptBudget := resolveSharedChatPromptBudget(session)
	// P0 mention 注入（§4.4 共享 chatcore 注入点）：放在 auto-compact 之后追加，
	// 保证注入永远不参与历史压缩决策；追加前用 active-turn 预算做本地裁决
	// （§4.11），超限只降级注入本身（截断→丢弃→全弃）。
	if skillMentionTurnEligible(session, prompt, chatSkillMentionInteractiveTurn(session)) {
		if mentionFragments, _ := buildSkillMentionTurnMessages(ctx, session, skillMentionTurnInput{
			Prompt:          prompt,
			Interactive:     chatSkillMentionInteractiveTurn(session),
			SystemGenerated: isGoalContinuation,
			Pin:             skillPin,
			UsedTokens:      countSharedChatMessagesTokensForSession(session, history) + estimateSharedChatTokenCount(prompt) + 4,
			BudgetTokens:    promptBudget.ActiveTurnMaxTokens,
		}); len(mentionFragments) > 0 {
			history = append(history, mentionFragments...)
		}
	}
	historyCompactor := buildSharedChatPromptPreflightCompactor(session, renderer)
	if isGoalContinuation {
		historyCompactor = nil
	}
	toolLoopMetadata := buildToolLoopRequestMetadataFromExposureReport(exposureReport)
	if session.DisableTools {
		if toolLoopMetadata == nil {
			toolLoopMetadata = make(map[string]interface{})
		}
		toolLoopMetadata[runtimellm.MetadataKeyDisableTools] = true
		toolLoopMetadata["tool_choice"] = "none"
	}
	if session.RetryConfig.DisableRetries {
		if toolLoopMetadata == nil {
			toolLoopMetadata = make(map[string]interface{})
		}
		toolLoopMetadata[runtimellm.MetadataKeyDisableRetries] = true
	}

	loopResult, err := executeToolLoop(ctx, runtimechatcore.ToolLoopRequest{
		Prompt:                               prompt,
		ExplicitImagePaths:                   session.ImagePaths,
		ImageArtifactDir:                     chatSessionImageArtifactDir(session),
		History:                              history,
		ActiveTurnMaxTokens:                  promptBudget.ActiveTurnMaxTokens,
		CountTokens:                          countSharedChatMessagesTokens,
		PromptBudgetSource:                   promptBudget.BudgetSource,
		PromptBudgetDetail:                   promptBudget.BudgetSourceDetail,
		ResolvedProvider:                     promptBudget.ResolvedProvider,
		ResolvedModel:                        promptBudget.ResolvedModel,
		ModelCapabilityMaxContextTokens:      promptBudget.ModelCapabilityMaxContextTokens,
		ModelCapabilityAutoCompactRatio:      promptBudget.ModelCapabilityAutoCompactRatio,
		ModelCapabilityAutoCompactTokenLimit: promptBudget.ModelCapabilityAutoCompactTokenLimit,
		RequestProgress:                      chatRequestProgress(session),
		OnRequestProgress: func(progress historyguard.RequestProgress) {
			saveChatRequestProgress(session, progress)
		},
		HistoryCompactor: historyCompactor,
		Metadata:         toolLoopMetadata,
		Stream:           session.Stream,
		Tools:            toolDefinitionsFromSelection(selection),
		Provider:         provider,
		ToolExecutor:     toolExec,
		EventSink:        renderer.Handle,
	})
	if err != nil {
		if preflightErr, ok := agent.AsPromptPreflightError(err); ok {
			if replacement := preflightErr.CloneReplacementHistory(); len(replacement) > 0 {
				replacement = stripGoalContinuationInstructionMessages(replacement)
				if replaceErr := replaceRuntimeMessages(session, replacement); replaceErr != nil {
					err = fmt.Errorf("%w: 应用 prompt preflight 恢复历史失败: %v", err, replaceErr)
				} else {
					if session.RuntimeSession != nil {
						// The recovery replacement has compaction semantics: persist
						// it verbatim instead of letting the store rebuild the
						// projection from the canonical transcript.
						session.RuntimeSession.MarkHistoryReplaced()
					}
					if syncErr := syncRuntimeSessionFromChat(session); syncErr != nil {
						warnIfChatSessionSyncFails(session, "shared chatcore preflight recovery sync", syncErr)
					} else if session.RuntimeSession != nil {
						session.RuntimeSession.ClearHistoryReplaced()
					}
					preflightErr.ReplacementHistoryApplied = true
				}
			}
			return "", humanizeActorExecutorError(session, err)
		}
		return "", err
	}
	if loopResult == nil || loopResult.Response == nil {
		return "", fmt.Errorf("共享 chatcore 未返回结果")
	}

	resultHistory := stripGoalContinuationInstructionMessages(loopResult.History)
	if err := replaceRuntimeMessages(session, resultHistory); err != nil {
		return "", fmt.Errorf("共享 chat history 更新失败: %w", err)
	}
	if applied := applyChatContextTokensFromUsage(session, loopResult.Response.Usage, promptBudget.ModelCapabilityMaxContextTokens, true); applied <= 0 {
		applyChatContextTokensFromMessages(session, resultHistory, promptBudget.ModelCapabilityMaxContextTokens, true)
	}
	if err := syncRuntimeSessionFromChat(session); err != nil {
		warnIfChatSessionSyncFails(session, "shared chatcore sync", err)
	} else if session.RuntimeSession != nil {
		// A mid-turn prompt-preflight compaction marked this history as a
		// deliberate replacement; it has now been persisted verbatim.
		session.RuntimeSession.ClearHistoryReplaced()
	}
	warnIfChatSessionSyncFails(session, "shared chatcore post-turn reconcile", runPostTurnReconcilersAndSync(session))

	if session.Logger != nil && len(loopResult.Response.ToolExecutions) > 0 {
		callSummaries := make([]aicliToolExecutionCallSummary, 0, len(loopResult.Response.ToolExecutions))
		successCount := 0
		errorCount := 0
		for _, exec := range loopResult.Response.ToolExecutions {
			source, kind := compactToolExecutionMetadata(exec.Metadata)
			summary := aicliToolExecutionCallSummary{
				ToolCallID: exec.ToolCallID,
				Function:   exec.ToolName,
				Success:    exec.Success,
				ToolSource: source,
				OutputKind: kind,
			}
			applyToolExecutionOutputCaptureMetadata(&summary, exec.Metadata)
			applyToolExecutionShellMetadata(&summary, exec.Metadata)
			if exec.Success {
				successCount++
				summary.ResultPreview = truncateOutputPreview(exec.Output, maxToolResultPreviewLines, maxToolResultPreviewBytes)
				summary.ResultBytes = len(exec.Output)
			} else {
				errorCount++
				summary.Error = exec.Error
			}
			callSummaries = append(callSummaries, summary)
		}
		summary := buildToolExecutionSummary(callSummaries, successCount, errorCount)
		session.Logger.LogToolExecutionSummary(currentScope, summary)
		writeSessionDebugInfo(session, formatToolExecutionSummaryDebug(summary), true)
	}

	var finalMessage *runtimetypes.Message
	if count := len(resultHistory); count > 0 {
		finalMessage = &resultHistory[count-1]
	}
	renderer.Finalize(loopResult.Response, finalMessage)

	return loopResult.Response.Output, nil
}

func resolveSharedChatActiveTurnPromptBudget(session *ChatSession) int {
	return resolveSharedChatPromptBudget(session).ActiveTurnMaxTokens
}

func resolveSharedChatPromptBudget(session *ChatSession) sharedChatPromptBudget {
	budget := sharedChatPromptBudget{}
	if session == nil {
		return budget
	}
	budget.ResolvedProvider = strings.TrimSpace(session.ProviderName)
	if budget.ResolvedProvider == "" {
		budget.ResolvedProvider = strings.TrimSpace(session.Provider.Protocol)
	}
	budget.ResolvedModel = strings.TrimSpace(session.Model)
	capability, ok := runtimellm.ResolveModelCapabilitySpec(session.Model, session.Provider.ModelCapabilities)
	if ok {
		budget.ModelCapabilityMaxContextTokens = capability.MaxContextTokens
		budget.ModelCapabilityAutoCompactTokenLimit = capability.AutoCompactTokenLimit
		budget.ModelCapabilityAutoCompactRoundLimit = capability.AutoCompactRoundLimit
		budget.ModelCapabilityAutoCompactRoundMode = capability.AutoCompactRoundMode
		if capability.AutoCompactTokenLimit > 0 {
			budget.ActiveTurnMaxTokens = capability.AutoCompactTokenLimit
			budget.BudgetSource = "model_capability_auto_compact_token_limit"
			budget.BudgetSourceDetail = "model capability auto-compact token limit"
			return budget
		}
		if capability.MaxContextTokens > 0 {
			ratio := capability.AutoCompactRatio
			ratioDetail := fmt.Sprintf("model capability auto-compact ratio %.2f", capability.AutoCompactRatio)
			if ratio <= 0 || ratio >= 1 {
				ratio = sharedChatDefaultAutoCompactRatio
				ratioDetail = fmt.Sprintf("fallback auto-compact ratio %.2f", sharedChatDefaultAutoCompactRatio)
			}
			budget.ModelCapabilityAutoCompactRatio = ratio
			limit := int(math.Floor(float64(capability.MaxContextTokens) * ratio))
			if limit <= 0 || limit > capability.MaxContextTokens {
				budget.ActiveTurnMaxTokens = capability.MaxContextTokens
				budget.BudgetSource = "model_capability_max_context_tokens"
				budget.BudgetSourceDetail = fmt.Sprintf("model capability max_context_tokens=%d", capability.MaxContextTokens)
				return budget
			}
			budget.ActiveTurnMaxTokens = limit
			budget.BudgetSource = "model_capability_auto_compact_ratio"
			budget.BudgetSourceDetail = fmt.Sprintf("%s over max_context_tokens=%d", ratioDetail, capability.MaxContextTokens)
			return budget
		}
	}
	budget.ProviderContextLimit = sharedChatDefaultContextWindowTokens
	limit := int(math.Floor(float64(budget.ProviderContextLimit) * sharedChatDefaultAutoCompactRatio))
	if limit <= 0 || limit > budget.ProviderContextLimit {
		limit = budget.ProviderContextLimit
	}
	budget.ActiveTurnMaxTokens = limit
	budget.BudgetSource = "default_context_window_default_ratio"
	budget.BudgetSourceDetail = fmt.Sprintf("floor(default context window * %.2f)", sharedChatDefaultAutoCompactRatio)
	return budget
}

func countSharedChatMessagesTokens(messages []runtimetypes.Message) int {
	return tokenestimate.EstimateMessages(messages, tokenestimate.ProfileGeneric)
}

// countSharedChatMessagesTokensForSession prices the history with the profile
// matching the session's provider/model (o200k vs cl100k vs Claude) instead of
// the balanced generic fallback.
func countSharedChatMessagesTokensForSession(session *ChatSession, messages []runtimetypes.Message) int {
	return tokenestimate.EstimateMessages(messages, sharedChatTokenProfile(session))
}

func sharedChatTokenProfile(session *ChatSession) tokenestimate.Profile {
	if session == nil {
		return tokenestimate.ProfileGeneric
	}
	return tokenestimate.ProfileFor(session.ProviderName, session.Model)
}

func estimateSharedChatTokenCount(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	return tokenestimate.Estimate(text, tokenestimate.ProfileGeneric)
}

func maybeAutoCompactSharedChatHistory(ctx context.Context, session *ChatSession, history []runtimetypes.Message) ([]runtimetypes.Message, *sharedChatAutoCompactReport, error) {
	if session == nil || len(history) == 0 {
		return history, nil, nil
	}
	llmRuntime, err := buildSharedChatAutoCompactRuntime(session)
	if err != nil {
		return history, nil, err
	}
	if llmRuntime == nil {
		return history, nil, nil
	}

	sessionID := ""
	if session.RuntimeSession != nil {
		sessionID = strings.TrimSpace(session.RuntimeSession.ID)
	}
	result, status, err := compactruntime.New(llmRuntime, nil).MaybeCompact(ctx, compactruntime.Request{
		SessionID:         sessionID,
		TaskID:            sessionID,
		Provider:          strings.TrimSpace(session.ProviderName),
		Model:             strings.TrimSpace(session.Model),
		History:           history,
		Phase:             compactruntime.PhasePreTurn,
		CountTokens:       llmRuntime.CountMessagesTokens,
		ObservedTokens:    resolveChatContextSnapshotTokens(session, history),
		HasObservedTokens: true,
		Tools:             stableSharedToolDefinitions(session),
	})
	report := &sharedChatAutoCompactReport{
		Result: result,
		Status: status,
	}
	if err != nil || result == nil || len(result.ReplacementHistory) == 0 {
		applyChatCompactContextUsage(session, result, status, false)
		return history, report, err
	}
	if runtimeSession := chatRuntimeSessionSnapshot(session); runtimeSession != nil {
		replacement, reconciliation := contextreconcile.Reconcile(
			result.ReplacementHistory,
			runtimechat.CanonicalContextSnapshot(runtimeSession),
		)
		result.ReplacementHistory = replacement
		result.Reconciliation = &reconciliation
		result.TokenAfter = llmRuntime.CountMessagesTokens(replacement)
	}

	// Capture root title before history rewrite so the compaction summary cannot
	// become the display title when syncRuntimeSessionFromChat replaces history.
	// CompactRootTitleCandidate 会退化到 effectiveTitle()（历史派生），必须读 live
	// session；CloneWithoutHistory 快照会读到空历史。
	type compactRootIdentity struct {
		rootTitle string
		parentID  string
	}
	rootTitleHint := ""
	parentSessionID := ""
	if identity, ok := chatRuntimeSessionRead(session, func(runtimeSession *runtimechat.Session) compactRootIdentity {
		return compactRootIdentity{
			rootTitle: runtimeSession.CompactRootTitleCandidate(),
			parentID:  strings.TrimSpace(runtimeSession.ID),
		}
	}); ok {
		rootTitleHint = identity.rootTitle
		parentSessionID = identity.parentID
	}
	if err := replaceRuntimeMessages(session, result.ReplacementHistory); err != nil {
		return history, report, fmt.Errorf("共享 chat 自动压缩结果更新失败: %w", err)
	}
	// History rewrites must never reuse the previous provider cache
	// generation. The actor-first path does this inside
	// replaceSessionHistoryAndAdvancePromptCacheEpoch; the shared-chat
	// fallback advances the same durable session context so any request
	// built after this point derives the new epoch-scoped cache key.
	advanceSharedChatPromptCacheEpoch(session)
	if session.RuntimeSession != nil {
		// Shared-chat fallback path does not go through actor.Compact; apply the
		// same in-place compact title lineage used by the actor-first path.
		// ApplyCompactTitleLineage 会写入同一张运行时 context map（5 个 lineage 键），
		// 必须持 ChatSession 叶子锁，否则与 bridge worker 的读构成并发 map 读写。
		withChatRuntimeSessionWrite(session, func(runtimeSession *runtimechat.Session) {
			runtimeSession.ApplyCompactTitleLineage(parentSessionID, rootTitleHint)
		})
	}
	applyChatCompactContextUsage(session, result, status, true)
	if session.RuntimeSession != nil {
		// Persist the compacted replacement verbatim: without the flag the store
		// treats it as a stale window and rebuilds the projection from the
		// canonical transcript, resurrecting pre-compaction messages on the
		// next Load (2026-10-13 incident).
		session.RuntimeSession.MarkHistoryReplaced()
	}
	if err := syncRuntimeSessionFromChat(session); err != nil {
		warnIfChatSessionSyncFails(session, "shared chat auto compact sync", err)
	} else if session.RuntimeSession != nil {
		session.RuntimeSession.ClearHistoryReplaced()
	}
	refreshChatTitleMetadata(session)
	return cloneSharedChatRuntimeMessages(result.ReplacementHistory), report, nil
}

// chatSessionPromptCacheEpoch reads the durable prompt-cache generation that
// the actor-first path maintains under agent.PromptCacheEpochSessionContextKey.
func chatSessionPromptCacheEpoch(session *ChatSession) int {
	if session == nil {
		return 0
	}
	epoch := chatContextIntValue(chatRuntimeContextMapSnapshot(session), agent.PromptCacheEpochSessionContextKey)
	if epoch < 0 {
		return 0
	}
	return epoch
}

// advanceSharedChatPromptCacheEpoch marks a rewritten prompt history as a new
// provider cache generation. It mirrors the actor-side rule
// (replaceSessionHistoryAndAdvancePromptCacheEpoch): compaction / restore /
// rollback history rewrites must never associate the rewritten prefix with the
// previous generation's cache key.
func advanceSharedChatPromptCacheEpoch(session *ChatSession) int {
	if session == nil || session.RuntimeSession == nil {
		return 0
	}
	next := chatSessionPromptCacheEpoch(session) + 1
	withChatRuntimeSessionWrite(session, func(runtimeSession *runtimechat.Session) {
		runtimeSession.SetContext(agent.PromptCacheEpochSessionContextKey, next)
	})
	return next
}

// sharedChatPromptCacheKeyForEpoch mirrors agent.promptCacheKeyForEpoch so both
// request shapes derive the same cache key for a given session/generation:
// append-only turns keep the bare session key, rewritten history moves to
// "sessionID#prompt-cache-epoch-N".
func sharedChatPromptCacheKeyForEpoch(sessionID string, epoch int) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || epoch <= 0 {
		return sessionID
	}
	return fmt.Sprintf("%s#prompt-cache-epoch-%d", sessionID, epoch)
}

// chatContextIntValue reads a numeric value from session context, tolerating
// the JSON round-trip shapes (float64) and in-memory int shapes (int/int64).
func chatContextIntValue(ctx map[string]interface{}, key string) int {
	if ctx == nil {
		return 0
	}
	raw, ok := ctx[key]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float32:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func applyChatCompactContextUsage(session *ChatSession, result *compactruntime.Result, status compactruntime.Status, forceRefresh bool) {
	if session == nil {
		return
	}
	windowTokens := status.MaxContextTokens
	if result != nil {
		session.TurnContextTokenCount = 0
		contextTokens := result.TokenAfter
		if contextTokens <= 0 && len(result.ReplacementHistory) > 0 {
			contextTokens = countChatContextTokensForMessages(session, result.ReplacementHistory)
		}
		if contextTokens > 0 {
			applyChatContextTokensReset(session, contextTokens, windowTokens, forceRefresh)
			clearChatRuntimeSessionContextAnchor(session)
			return
		}
		if forceRefresh && session.Interaction != nil {
			session.Interaction.RefreshStatus("")
		}
		return
	}
	if windowTokens > 0 && session.ContextWindowTokenCount != windowTokens {
		session.ContextWindowTokenCount = windowTokens
		if forceRefresh && session.Interaction != nil {
			session.Interaction.RefreshStatus("")
		}
	}
}

func buildSharedChatPromptPreflightCompactor(session *ChatSession, renderer *aicliEventRenderer) runtimechatcore.HistoryCompactor {
	if session == nil {
		return nil
	}
	llmRuntime, err := buildSharedChatAutoCompactRuntime(session)
	if err != nil || llmRuntime == nil {
		return nil
	}
	compactor := compactruntime.New(llmRuntime, nil)

	sessionID := ""
	if session.RuntimeSession != nil {
		sessionID = strings.TrimSpace(session.RuntimeSession.ID)
	}
	providerName := strings.TrimSpace(session.ProviderName)
	model := strings.TrimSpace(session.Model)

	return func(ctx context.Context, history []runtimetypes.Message) ([]runtimetypes.Message, bool, error) {
		if len(history) == 0 {
			return history, false, nil
		}
		result, status, err := compactor.MaybeCompact(ctx, compactruntime.Request{
			SessionID:         sessionID,
			TaskID:            sessionID,
			Provider:          providerName,
			Model:             model,
			Mode:              compactruntime.ModeAuto,
			Force:             true,
			History:           history,
			Phase:             "mid_turn",
			CountTokens:       countSharedChatMessagesTokens,
			ObservedTokens:    resolveChatContextSnapshotTokens(session, history),
			HasObservedTokens: true,
			Tools:             stableSharedToolDefinitions(session),
		})
		report := &sharedChatAutoCompactReport{
			Result: result,
			Status: status,
		}
		if err != nil {
			emitSharedChatAutoCompactEvent(renderer, report, err)
			writeSessionDebugInfo(session, formatSharedChatAutoCompactDebug(report, err), true)
			return history, false, err
		}
		if result == nil || len(result.ReplacementHistory) == 0 {
			return history, false, nil
		}
		emitSharedChatAutoCompactEvent(renderer, report, nil)
		writeSessionDebugInfo(session, formatSharedChatAutoCompactDebug(report, nil), true)
		if session.RuntimeSession != nil {
			// The compacted history replaces what this turn (and every later
			// restore) sends. Flag it so the post-turn sync persists the
			// replacement verbatim instead of a canonical rebuild.
			session.RuntimeSession.MarkHistoryReplaced()
		}
		return cloneSharedChatRuntimeMessages(result.ReplacementHistory), true, nil
	}
}

func buildSharedChatAutoCompactRuntime(session *ChatSession) (*runtimellm.LLMRuntime, error) {
	if session == nil {
		return nil, nil
	}
	providerType := strings.TrimSpace(session.Provider.GetType())
	if providerType == "" {
		return nil, nil
	}

	providerName := strings.TrimSpace(session.ProviderName)
	if providerName == "" {
		providerName = "shared-chat-provider"
	}
	defaultModel := strings.TrimSpace(session.Model)
	if defaultModel == "" {
		defaultModel = strings.TrimSpace(session.Provider.DefaultModel)
	}
	maxRetries := runtimellm.ProviderMaxRetriesFromAgentConfig(session.Config)
	// Auto-compact must not inherit "unlimited" retries (config nil / -1).
	// Summary mode already disables per-request retries and falls back to a
	// deterministic summary; keep the runtime/provider caps finite too.
	if maxRetries < 0 {
		maxRetries = 0
	}
	retryTuning := runtimellm.RetryTuningFromAgentConfig(session.Config)
	retryRules := runtimellm.RetryRulesFromAgentConfig(session.Config)

	llmRuntime := runtimellm.NewLLMRuntime(&runtimellm.RuntimeConfig{
		DefaultProvider: providerName,
		DefaultModel:    defaultModel,
		MaxRetries:      maxRetries,
		RetryTuning:     retryTuning,
		RetryRules:      retryRules,
	})
	provider, err := runtimellm.NewProvider(&runtimellm.ProviderConfig{
		SessionTitle:            session.Provider.SessionTitle,
		Privacy:                 session.Provider.Privacy.Effective(session.Provider.GlobalPrivacy),
		Type:                    providerType,
		APIKey:                  session.Provider.GetAPIKey(),
		BaseURL:                 session.Provider.BaseURL,
		APIPath:                 session.Provider.APIPath,
		CompatibilityProfile:    session.Provider.Compatibility.Profile,
		Timeout:                 session.Provider.Timeout,
		MaxRetries:              maxRetries,
		MaxTransportRetries:     runtimellm.ProviderMaxTransportRetriesFromAgentConfig(session.Config),
		RetryTuning:             retryTuning,
		RetryRules:              retryRules,
		DefaultModel:            strings.TrimSpace(session.Provider.DefaultModel),
		SupportedModels:         append([]string(nil), session.Provider.SupportedModels...),
		ModelMappings:           cloneStringMap(session.Provider.ModelMappings),
		ModelCapabilities:       cloneProviderModelCapabilities(session.Provider.ModelCapabilities),
		Headers:                 effectiveChatProviderHeaders(session),
		HeaderMappings:          cloneStringMap(session.Provider.HeaderMappings),
		HeaderMappingRules:      cloneHeaderMappingRules(session.Provider.HeaderMappingRules),
		ResponseMarkerRules:     cloneResponseMarkerRules(session.Provider.ResponseMarkerRules),
		SupportsMaxOutputTokens: session.Provider.SupportsMaxOutputTokens,
		Proxy:                   session.Provider.Proxy.Clone(),
		RequestsPerMinute:       session.Provider.RequestsPerMinute,
		StreamReadTimeout:       runtimellm.ProviderStreamReadTimeoutFromAgentConfig(session.Config),
		ResponseHeaderTimeout:   runtimellm.ProviderResponseHeaderTimeoutFromAgentConfig(session.Config),
	})
	if err != nil {
		return nil, err
	}
	if err := llmRuntime.RegisterProvider(providerName, provider); err != nil {
		return nil, err
	}

	aliases := []string{session.Model, session.Provider.DefaultModel}
	aliases = append(aliases, session.Provider.SupportedModels...)
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		_ = llmRuntime.RegisterProviderAlias(alias, providerName)
	}
	return llmRuntime, nil
}

func cloneSharedChatRuntimeMessages(messages []runtimetypes.Message) []runtimetypes.Message {
	if len(messages) == 0 {
		return nil
	}
	cloned := make([]runtimetypes.Message, len(messages))
	for index := range messages {
		cloned[index] = *messages[index].Clone()
	}
	return cloned
}

func formatSharedChatAutoCompactDebug(report *sharedChatAutoCompactReport, err error) string {
	if report == nil {
		if err == nil {
			return ""
		}
		return fmt.Sprintf("[context-debug] shared auto-compact failed: %v", err)
	}
	if err != nil {
		statusReason := strings.TrimSpace(report.Status.Reason)
		if statusReason == "" {
			statusReason = "unknown"
		}
		return fmt.Sprintf("[context-debug] shared auto-compact failed reason=%s error=%v", statusReason, err)
	}
	if report.Result == nil {
		return ""
	}
	return fmt.Sprintf(
		"[context-debug] shared auto-compact applied mode=%s token_before=%d token_after=%d compacted_messages=%d history_messages=%d",
		report.Result.Mode,
		report.Result.TokenBefore,
		report.Result.TokenAfter,
		report.Result.CompactedMessages,
		len(report.Result.ReplacementHistory),
	)
}

func emitSharedChatAutoCompactEvent(renderer *aicliEventRenderer, report *sharedChatAutoCompactReport, err error) {
	if renderer == nil {
		return
	}
	event, ok := sharedChatAutoCompactChatEvent(report, err)
	if !ok {
		return
	}
	renderer.Handle(event)
}

func sharedChatAutoCompactChatEvent(report *sharedChatAutoCompactReport, err error) (runtimechatcore.ChatEvent, bool) {
	if report == nil {
		return runtimechatcore.ChatEvent{}, false
	}
	metadata := map[string]interface{}{
		"category": "context",
		"name":     "shared_auto_compact",
	}
	if err != nil {
		if reason := strings.TrimSpace(report.Status.Reason); reason != "" {
			metadata["reason"] = reason
		}
		return runtimechatcore.ChatEvent{
			Type:     runtimechatcore.EventWarning,
			Content:  formatSharedChatAutoCompactWarning(report, err),
			Metadata: metadata,
		}, true
	}
	if report.Result == nil {
		return runtimechatcore.ChatEvent{}, false
	}
	metadata["mode"] = report.Result.Mode
	metadata["token_before"] = report.Result.TokenBefore
	metadata["token_after"] = report.Result.TokenAfter
	metadata["compacted_messages"] = report.Result.CompactedMessages
	metadata["history_messages"] = len(report.Result.ReplacementHistory)
	if reconciliation := report.Result.Reconciliation; reconciliation != nil {
		metadata["context_drift_count"] = reconciliation.DriftCount
		metadata["context_correction_made"] = reconciliation.CorrectionMade
		metadata["context_corrections"] = reconciliation.Corrections
	}
	return runtimechatcore.ChatEvent{
		Type:     runtimechatcore.EventWarning,
		Content:  formatSharedChatAutoCompactApplied(report.Result),
		Metadata: metadata,
	}, true
}

func formatSharedChatAutoCompactApplied(result *compactruntime.Result) string {
	if result == nil {
		return ""
	}
	return fmt.Sprintf(
		"[context] shared auto-compact applied mode=%s token %d -> %d compacted_messages=%d history_messages=%d",
		firstNonEmptyChatValue(strings.TrimSpace(result.Mode), compactruntime.ModeSummary),
		result.TokenBefore,
		result.TokenAfter,
		result.CompactedMessages,
		len(result.ReplacementHistory),
	)
}

func formatSharedChatAutoCompactWarning(report *sharedChatAutoCompactReport, err error) string {
	if err == nil {
		return ""
	}
	reason := "unknown"
	if report != nil && strings.TrimSpace(report.Status.Reason) != "" {
		reason = strings.TrimSpace(report.Status.Reason)
	}
	return fmt.Sprintf("[context] shared auto-compact failed reason=%s error=%v", reason, err)
}

func renderSharedChatWarningEvent(event runtimechatcore.ChatEvent) string {
	if event.Type != runtimechatcore.EventWarning {
		return ""
	}
	if len(event.Metadata) == 0 {
		return ""
	}
	if !strings.EqualFold(strings.TrimSpace(firstNonEmptyString(event.Metadata["category"])), "context") {
		return ""
	}
	return strings.TrimSpace(event.Content)
}

type aicliEventRenderer struct {
	session        *ChatSession
	transcript     *aicliTranscriptRenderer
	streamBuffer   strings.Builder
	streamLines    int
	reasoningOpen  bool
	spinnerCleared bool
}

func newAICLIEventRenderer(session *ChatSession) *aicliEventRenderer {
	return &aicliEventRenderer{
		session:    session,
		transcript: newAICLITranscriptRenderer(session),
	}
}

func (r *aicliEventRenderer) Handle(event runtimechatcore.ChatEvent) {
	if r == nil || r.session == nil {
		return
	}
	if r.session.ExecEventBridge != nil {
		r.session.ExecEventBridge.HandleChatCoreEvent(event)
	}
	// TerminalSession ownership survives coordinator teardown. The runtime event
	// bridge above must still observe the semantic event, but this compatibility
	// renderer must not reopen its stdout branches afterwards.
	if unifiedInteractiveOutputMustFailClosed(r.session) {
		return
	}
	switch event.Type {
	case runtimechatcore.EventPlanning:
		if !r.session.Stream || !shouldRenderChatReasoning(r.session) {
			return
		}
		if event.Content == "" {
			return
		}
		r.clearSpinner()
		if r.session.Interaction != nil {
			r.session.Interaction.RenderReasoningDelta(&runtimetypes.ReasoningBlock{
				Format:     "stream_delta",
				Summary:    event.Content,
				Streamable: true,
				Visibility: runtimetypes.ReasoningVisibilitySummary,
			})
			r.reasoningOpen = true
			return
		}
		if !r.reasoningOpen {
			fmt.Println("\n--- Thinking ---")
			r.reasoningOpen = true
		}
		fmt.Print(event.Content)
	case runtimechatcore.EventResult:
		if !r.session.Stream || !shouldRenderInteractiveOutput(r.session) {
			return
		}
		if event.Content == "" {
			return
		}
		r.clearSpinner()
		if r.session.Interaction != nil {
			if r.reasoningOpen {
				// Feed the first result while reasoning is still open. The
				// coordinator can then retain the provisional assistant source
				// until its final presentation (plain vs Markdown) is known,
				// instead of flushing an irreversible plain "• " prefix before
				// a later result chunk reveals Markdown.
				r.streamBuffer.WriteString(event.Content)
				r.streamLines += strings.Count(event.Content, "\n")
				r.session.Interaction.RenderAssistantDelta(event.Content)
				r.session.Interaction.FinalizeReasoningDelta()
				r.reasoningOpen = false
				return
			}
			r.streamBuffer.WriteString(event.Content)
			r.streamLines += strings.Count(event.Content, "\n")
			r.session.Interaction.RenderAssistantDelta(event.Content)
			return
		}
		if r.reasoningOpen {
			fmt.Print("\n--- End Thinking ---\n\n")
			r.reasoningOpen = false
		}
		r.streamBuffer.WriteString(event.Content)
		r.streamLines += strings.Count(event.Content, "\n")
		fmt.Print(event.Content)
	case runtimechatcore.EventTool:
		if !shouldRenderInteractiveOutput(r.session) {
			return
		}
		if event.Stage == "batch_start" {
			r.flushAssistantTurnForToolBatch()
		}
		r.transcript.RenderToolEvent(event)
	case runtimechatcore.EventWarning:
		if !shouldRenderInteractiveOutput(r.session) {
			return
		}
		if event.Content == "" {
			return
		}
		r.clearSpinner()
		if rendered := renderSharedChatWarningEvent(event); rendered != "" {
			r.transcript.RenderSupplement(rendered)
			return
		}
		r.transcript.RenderSupplement(fmt.Sprintf("⚠ %s", event.Content))
	}
}

func (r *aicliEventRenderer) Finalize(response *runtimechatcore.ChatResult, finalMessage *runtimetypes.Message) {
	if r == nil || r.session == nil {
		return
	}
	if unifiedInteractiveOutputMustFailClosed(r.session) {
		return
	}

	reasoningBlock := finalReasoningBlock(finalMessage)
	if reasoningBlock != nil && shouldRenderChatReasoning(r.session) && !r.session.Stream {
		r.clearSpinner()
		r.transcript.RenderReasoning(reasoningBlock)
	}

	if r.session.Stream && shouldRenderInteractiveOutput(r.session) {
		if r.session.Interaction != nil {
			if r.reasoningOpen {
				r.session.Interaction.FinalizeReasoningDelta()
				r.reasoningOpen = false
			}
			if response != nil && (strings.TrimSpace(response.Output) != "" || r.streamBuffer.Len() > 0) {
				if !r.session.Interaction.CompleteAssistantResponse(response.Output) {
					r.session.Interaction.FinalizeAssistantDelta()
				}
			} else {
				r.session.Interaction.FinalizeAssistantDelta()
			}
			return
		}
		if r.reasoningOpen {
			fmt.Print("\n--- End Thinking ---\n\n")
			r.reasoningOpen = false
		}
		content := r.streamBuffer.String()
		if content != "" && r.session.Formatter != nil && r.session.Formatter.IsMarkdown(content) {
			fmt.Printf("\033[%dF", r.streamLines+1)
			fmt.Printf("\033[J")
			fmt.Printf("%s\n\n", r.session.Formatter.Format(content))
		} else if r.spinnerCleared {
			fmt.Println()
		}
		return
	}

	r.clearSpinner()
}

func finalReasoningBlock(finalMessage *runtimetypes.Message) *runtimetypes.ReasoningBlock {
	if finalMessage == nil || finalMessage.Metadata == nil {
		return nil
	}
	if block := runtimetypes.GetReasoningBlock(finalMessage.Metadata); block != nil {
		return block
	}
	if reasoning := finalMessage.Metadata.GetString(chatcoreReasoningMetadataKey, ""); strings.TrimSpace(reasoning) != "" {
		return &runtimetypes.ReasoningBlock{
			Summary:    strings.TrimSpace(reasoning),
			Visibility: runtimetypes.ReasoningVisibilitySummary,
		}
	}
	return nil
}

func (r *aicliEventRenderer) clearSpinner() {
	if r.spinnerCleared {
		return
	}
	if r.session == nil || r.session.NoInteractive {
		r.spinnerCleared = true
		return
	}
	if r.session.Interaction != nil {
		r.session.Interaction.ClearThinking()
		r.spinnerCleared = true
		return
	}
	if unifiedInteractiveOutputMustFailClosed(r.session) {
		r.spinnerCleared = true
		return
	}
	fmt.Print("\r   \r")
	r.spinnerCleared = true
}

func (r *aicliEventRenderer) flushAssistantTurnForToolBatch() {
	if r == nil || r.session == nil {
		return
	}
	r.clearSpinner()
	if r.session.Interaction != nil {
		if r.reasoningOpen {
			r.session.Interaction.FinalizeReasoningDelta()
			r.reasoningOpen = false
		}
		r.session.Interaction.FinalizeAssistantDelta()
		r.resetAssistantStreamState()
		return
	}
	if unifiedInteractiveOutputMustFailClosed(r.session) {
		r.resetAssistantStreamState()
		return
	}
	if r.reasoningOpen {
		fmt.Print("\n--- End Thinking ---\n\n")
		r.reasoningOpen = false
	}
	r.resetAssistantStreamState()
}

func (r *aicliEventRenderer) resetAssistantStreamState() {
	if r == nil {
		return
	}
	r.streamBuffer.Reset()
	r.streamLines = 0
}

func shouldRenderInteractiveOutput(session *ChatSession) bool {
	return session != nil && !session.NoInteractive && !session.JSONOutput
}

func chatEventInt(event runtimechatcore.ChatEvent, key string) int {
	if event.Metadata == nil {
		return 0
	}
	switch value := event.Metadata[key].(type) {
	case int:
		return value
	case int32:
		return int(value)
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}
