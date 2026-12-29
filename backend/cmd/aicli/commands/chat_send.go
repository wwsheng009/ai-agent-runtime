package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeexecution "github.com/wwsheng009/ai-agent-runtime/internal/execution"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// chatExecutorArmsWaitingAfterBeginRun 报告 executor 是否自行负责等待态置位。
// 进程内 actor executor 在 bridge.BeginRun() 成功之后才调用 StartWaiting（见
// aicliActorChatExecutor.Execute）：没有开启 run 的提交永远不会显示 "Analyzing"，
// 预跑阶段（actor 重建 / turn gate / 就绪等待）的失败也不会留下幽灵等待态。
// 其余 executor（legacy/shared、runtime-server、测试替身）仍由 sendMessage 在
// 提交入口置位，保持既有语义。
// 详见 docs/plan/aicli-chat-submit-run-epoch-wedge-hardening.md（P0-1）。
func chatExecutorArmsWaitingAfterBeginRun(executor aicliChatExecutor) bool {
	_, ok := executor.(*aicliActorChatExecutor)
	return ok
}

// chatSubmitArmsWaitingAtEntry 报告提交入口是否在本轮 executor 执行前置位等待态。
// 仅用于把 P0-1 的判据收敛到一处，便于单测锁定（见
// chat_submit_run_epoch_wedge_test.go）。
func chatSubmitArmsWaitingAtEntry(session *ChatSession, executor aicliChatExecutor) bool {
	return session != nil && session.Interaction != nil && !chatExecutorArmsWaitingAfterBeginRun(executor)
}

type prewrittenChatInputKey struct{}

// sendMessage 发送消息
func sendMessage(session *ChatSession, userMessage string) (string, error) {
	if session == nil {
		return "", fmt.Errorf("chat session is nil")
	}
	// turn 入口做一次令牌/附件对齐：之后记录的用户消息、模型 prompt 与附件列表都基于
	// 同一份结果（按令牌出现顺序重排附件、令牌重编号 1..k、丢弃悬空令牌）。
	userMessage = normalizeChatTurnImagePrompt(session, userMessage)
	// SK-3：每回合重置技能调用事件的回合内去重（显式 pin 与点名函数只发一条）。
	session.resetSkillInvocationObservation()
	if session.IsInterrupted() {
		return "", userInterruptError()
	}
	// G4 rearm 入口 2（2026-10-18 修复）：用户在消息中明示继续（如「继续」/
	// 「continue」）时重新武装目标自动续跑闸——恢复态默认 disarmed，查询类
	// 普通消息不触发自主续跑，只有显式继续意图才放行（与 /goal resume 同语义）。
	maybeRearmGoalContinuationForUserIntent(session, userMessage)
	// 配置文件可能在进程运行期间被编辑（例如上调 max_context_tokens、增删
	// provider）。turn 入口按指纹检查一次：变化则按与启动相同的加载顺序重载
	// 并与会话视图对账，保证本轮的 prompt 预算与状态栏都基于最新配置，而不是
	// 进程启动时的内存快照。
	if _, err := refreshChatConfigIfChanged(session); err != nil {
		warnChatConfigRefreshFailure(session, err)
	}
	// Codex-aligned: only notify when the agent is truly waiting for the user.
	// Queued follow-up input starts the next turn immediately, so a completion
	// bell at that boundary would feel like false attention.
	defer func() {
		if shouldNotifyChatTurnComplete(session) {
			notifyChatSound(session, chatSoundTurnComplete)
		}
	}()
	turnSucceeded := false
	defer func() {
		if session.Interaction == nil {
			return
		}
		if turnSucceeded && !session.actorTurnWaitingForMailbox.Load() {
			// The API/actor turn is complete. Freeze the live elapsed clock into
			// the persistent "Worked for <duration>" summary.
			session.Interaction.CompleteWaiting()
		} else {
			// Failed, interrupted, and mailbox-parked turns must not publish a
			// success summary. A parked parent is still awaiting required child
			// results and will be settled by the mailbox continuation.
			session.Interaction.ClearWaiting()
		}
	}()
	session.actorTurnWaitingForMailbox.Store(false)
	stopBusyInputCapture := startBusyQueuedInputCapture(session)
	defer stopBusyInputCapture()
	ensureChatSystemPromptMessage(session)
	beginChatUserTurn(session, userMessage)
	executor, err := ensureChatExecutor(session)
	if err != nil {
		// Executor 构造失败时 actor 尚未取得本回合身份，保留 CLI 的兜底
		// 持久化，避免用户输入随构造错误丢失。
		appendChatTurnUserMessage(session, userMessage)
		logChatTurnFailureIfUnrecorded(session, userMessage, err)
		flushChatSessionLog(session)
		return "", err
	}
	var requestedTurnID, prewrittenID string
	if chatExecutorArmsWaitingAfterBeginRun(executor) {
		// 预写用户输入，actor 在准入时再次核对这个 turn identity。
		requestedTurnID = chatActorTurnIDForPrompt(session, userMessage)
		session.pendingActorTurnID = requestedTurnID
		defer func() { session.pendingActorTurnID = "" }()
		appendChatTurnUserMessageWithTurnID(session, userMessage, session.pendingActorTurnID)
	} else if _, shared := executor.(*aicliSharedChatExecutor); shared && strings.TrimSpace(userMessage) != "" {
		// The shared loop has no actor admission step. Give this submission
		// its identity before persisting, not when projecting the prompt.
		if prepared := prepareChatTurnUserMessage(session, userMessage); prepared != nil {
			if chatTurnUserMessageMatchesLast(session, prepared) {
				last := &session.Messages[len(session.Messages)-1]
				if chatRequestProgress(session).Inputs.Pending(*last) {
					prewrittenID = runtimetypes.MessageID(*last)
				}
			}
			if prewrittenID == "" {
				runtimetypes.EnsureMessageIdentity(prepared, "")
				prewrittenID = runtimetypes.MessageID(*prepared)
				appendRuntimeMessage(session, *prepared)
				withChatRuntimeSessionWrite(session, func(s *runtimechat.Session) {
					s.SetContext(historyguard.RequestProgressKey, s.RequestProgress().AdmitInputs(*prepared))
				})
				warnIfChatSessionSyncFails(session, "send-prompt persist", syncRuntimeSessionFromChat(session))
			}
		}
	} else if strings.TrimSpace(userMessage) != "" {
		// 非 actor executor 保留既有输入时持久化语义。
		appendChatTurnUserMessage(session, userMessage)
	}
	// P0-1（docs/plan/aicli-chat-submit-run-epoch-wedge-hardening.md）：
	// 进程内 actor executor 在 BeginRun 之后自行置位等待态（见
	// chat_actor_executor.go），提交入口不再提前显示 "Analyzing"；这里只服务
	// 其余 executor，保持既有提交侧等待语义。ClearWaiting/CompleteWaiting 对
	// 未置位的等待态是 no-op，因此上面的 defer 两端复用。
	if chatSubmitArmsWaitingAtEntry(session, executor) {
		session.Interaction.StartWaiting()
	}
	resetChatTurnTokenUsage(session)
	// turn 级自动重跑的前置条件依赖该计数：本 turn 一旦真正执行过工具，重放整轮
	// 就会重复副作用，因此计数在 turn 开始时清零、重跑期间只增不减。
	resetChatTurnToolExecutions(session)

	if !session.NoInteractive && shouldShowInitialThinkingIndicator(session, executor) {
		if session.Interaction != nil {
			session.Interaction.StartThinking()
		} else if !unifiedInteractiveOutputMustFailClosed(session) {
			fmt.Print("助手正在思考...")
		}
	}

	ctx := session.cancelCtx
	if ctx == nil {
		ctx = context.Background()
	}
	if prewrittenID != "" {
		ctx = context.WithValue(ctx, prewrittenChatInputKey{}, prewrittenID)
	}
	var cancel context.CancelFunc
	if session.RequestTimeout > 0 {
		ctx, cancel = runtimeexecution.WithTimeoutSource(ctx, session.RequestTimeout, runtimeexecution.TimeoutSourceChatTurnDeadline)
		defer cancel()
	}

	stopEscWatcher := startChatEscapeInterruptWatcher(session)
	defer stopEscWatcher()
	response, err := executor.Execute(ctx, session, userMessage)
	if session.Interaction != nil {
		session.Interaction.ClearThinking()
	} else if err != nil && !session.NoInteractive && !unifiedInteractiveOutputMustFailClosed(session) {
		fmt.Print("\r   \r")
	}
	if err != nil {
		// 无副作用的退化采样（invalid_tool_arguments：工具参数非法且从未执行）在
		// CLI 层做有界自动重跑；重跑仍失败时继续走下面的既有错误路径
		// （goal 续跑 / 失败记录 / 错误渲染），不需要用户手动重发。
		if retryResponse, retryErr, attempted := maybeAutoRetryDegenerateTurn(ctx, session, executor, userMessage, err); attempted {
			response, err = retryResponse, retryErr
			if err == nil {
				if continueErr := maybeAutoContinueActiveGoal(ctx, session, executor); continueErr != nil {
					reportGoalAutoContinuationWarning(session, continueErr)
				}
				turnSucceeded = true
				return response, nil
			}
		}
		if shouldAutoContinueAfterGoalTurnError(session, err) {
			writeSessionDebugInfo(session, fmt.Sprintf("[goal] initial turn ended with error; starting auto continuation error=%q", err.Error()), false)
			continueCtx, continueCancel := goalAutoContinuationAttemptContext(ctx, session)
			continueErr := maybeAutoContinueActiveGoal(continueCtx, session, executor)
			continueCancel()
			if continueErr != nil {
				reportGoalAutoContinuationWarning(session, continueErr)
				persistFailedActorPromptIfNeeded(session, requestedTurnID, userMessage)
				return response, err
			}
			turnSucceeded = true
			return response, nil
		}
		persistFailedActorPromptIfNeeded(session, requestedTurnID, userMessage)
		logChatTurnFailureIfUnrecorded(session, userMessage, err)
		flushChatSessionLog(session)
		return response, err
	}
	if continueErr := maybeAutoContinueActiveGoal(ctx, session, executor); continueErr != nil {
		reportGoalAutoContinuationWarning(session, continueErr)
	}
	turnSucceeded = true
	return response, nil
}

func chatActorTurnIDForPrompt(session *ChatSession, userMessage string) string {
	if session != nil && strings.TrimSpace(userMessage) != "" {
		prepared := prepareChatTurnUserMessage(session, userMessage)
		if chatTurnUserMessageMatchesLast(session, prepared) {
			// A resend of a still-pending trailing user prompt remains the same
			// logical turn. This keeps an old durable prompt compatible with the
			// actor's idempotent append path.
			if existing := strings.TrimSpace(runtimetypes.TurnID(session.Messages[len(session.Messages)-1])); existing != "" {
				return existing
			}
		}
	}
	return "turn_" + uuid.NewString()
}

func persistFailedActorPromptIfNeeded(session *ChatSession, requestedTurnID, userMessage string) {
	if requestedTurnID == "" || session == nil || strings.TrimSpace(userMessage) == "" {
		return
	}
	prepared := prepareChatTurnUserMessage(session, userMessage)
	for index := len(session.Messages) - 1; index >= 0; index-- {
		message := &session.Messages[index]
		if message.Role != "user" || message.Metadata.GetString("mailbox_seq", "") != "" {
			continue
		}
		turnID := runtimetypes.TurnID(*message)
		if turnID != "" && (turnID == requestedTurnID || turnID == session.pendingActorTurnID) && chatUserPromptMatches(message, prepared) {
			return
		}
	}
	appendChatTurnUserMessageWithTurnID(session, userMessage, session.pendingActorTurnID)
}

// sendMessageWithImages runs one chat turn with additional explicit local image
// attachments. ACP image blocks arrive as in-band base64 and are staged to
// local files by the ACP host; they are merged into the session's attachment
// list for this turn only, so no cross-turn attachment state leaks.
func sendMessageWithImages(session *ChatSession, userMessage string, imagePaths []string) (string, error) {
	if session == nil {
		return "", fmt.Errorf("chat session is nil")
	}
	if len(imagePaths) == 0 {
		return sendMessage(session, userMessage)
	}
	previous := session.ImagePaths
	merged := make([]string, 0, len(previous)+len(imagePaths))
	merged = append(merged, previous...)
	merged = append(merged, imagePaths...)
	session.ImagePaths = merged
	defer func() {
		// sendMessage clears ImagePaths on success; restore whatever the
		// session carried before this turn (nil on the ACP path).
		session.ImagePaths = previous
	}()
	return sendMessage(session, userMessage)
}

func finishSuccessfulChatSend(session *ChatSession, response string, noInteractive bool) {
	if session == nil {
		return
	}
	clearChatTurnRecovery(session)
	alreadyRendered := wasInteractiveActorResponseAlreadyRendered(session, response)
	handledByStreamFinalize := false
	if !alreadyRendered {
		handledByStreamFinalize = finalizeInteractiveActorStreamIfNeeded(session, response)
	}
	if shouldDisplayFinalResponse(session, response) && !handledByStreamFinalize && !alreadyRendered {
		renderChatResponse(session, response)
	} else if session.Stream && !noInteractive && !handledByStreamFinalize && !alreadyRendered {
		// Route the trailing blank through the surface so ClearPrompt shrink
		// debt is flushed here instead of attaching to the next content write.
		printDirectInteractiveOutput(session, "\n")
	}

	session.ImagePaths = nil
	clearChatImageTokenMarks(session)
	refreshChatComposerContext(session)
	flushChatSessionLog(session)
}

func flushChatSessionLog(session *ChatSession) {
	if session == nil {
		return
	}
	syncChatLoggerSessionMetadata(session)
	if session.Logger != nil && session.Logger.logDir != "" {
		if err := session.Logger.FlushSession(); err != nil {
			writeChatLogSaveError(session, err)
		}
		return
	}
	writeChatLogBufferedMarker(session)
}

func syncChatLoggerSessionMetadata(session *ChatSession) {
	if session == nil || session.Logger == nil || session.RuntimeSession == nil {
		return
	}
	title := strings.TrimSpace(session.RuntimeSession.Metadata.Title)
	if preview := session.RuntimeSession.BuildPreview(); preview != nil && strings.TrimSpace(preview.Title) != "" {
		title = preview.Title
	}
	session.Logger.SetRuntimeSessionMetadata(session.RuntimeSession.ID, title)
}

func logChatTurnFailureIfUnrecorded(session *ChatSession, userMessage string, turnErr error) {
	logChatFailureIfUnrecorded(session, userMessage, turnErr, "chat_turn")
}

func logActorExecutorFailureIfUnrecorded(session *ChatSession, prompt string, turnErr error) {
	logChatFailureIfUnrecorded(session, prompt, turnErr, "actor_executor")
}

func logChatFailureIfUnrecorded(session *ChatSession, userMessage string, turnErr error, path string) {
	if session == nil || session.Logger == nil || session.Logger.sessionLog == nil || turnErr == nil {
		return
	}
	if len(session.Logger.sessionLog.Messages) > 0 {
		return
	}
	if strings.TrimSpace(path) == "" {
		path = "chat_turn"
	}
	scope := aicliLogScope{TurnID: "turn-error", RequestID: "turn-error-req-01"}
	session.Logger.LogRequest(scope, map[string]interface{}{
		"prompt":   userMessage,
		"provider": session.ProviderName,
		"protocol": session.Provider.GetProtocol(),
		"model":    session.Model,
		"base_url": session.BaseURL,
		"path":     path,
	})
	session.Logger.LogResponse(scope, map[string]interface{}{
		"error": turnErr.Error(),
		"path":  path,
	}, nil, session.Stream, turnErr, 0)
}

func shouldShowInitialThinkingIndicator(session *ChatSession, executor aicliChatExecutor) bool {
	if session == nil || session.NoInteractive {
		return false
	}
	if session.LocalRuntimeHost != nil || session.ActorFirstReady {
		return false
	}
	if descriptor, ok := chatRuntimeExecutorDescriptor(executor); ok && descriptor.RuntimeEvents {
		return false
	}
	return true
}

func nextLogScope(session *ChatSession, userMessage string) aicliLogScope {
	if session == nil {
		return aicliLogScope{}
	}
	if strings.TrimSpace(userMessage) != "" {
		if session.turnPrimed && session.TurnRequestCount == 0 {
			session.turnPrimed = false
		} else {
			beginChatUserTurn(session, userMessage)
			session.turnPrimed = false
		}
	}

	turnIndex := session.MsgCount
	if turnIndex <= 0 {
		turnIndex = 1
	}
	session.TurnRequestCount++
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}

	turnID := turnIDForIndex(turnIndex)
	return aicliLogScope{
		TurnID:    turnID,
		RequestID: fmt.Sprintf("%s-req-%02d", turnID, session.TurnRequestCount),
	}
}

func beginChatUserTurn(session *ChatSession, userMessage string) {
	if session == nil || strings.TrimSpace(userMessage) == "" {
		return
	}
	if session.Logger != nil && session.Logger.sessionLog != nil && strings.TrimSpace(session.Logger.sessionLog.InitialMessage) == "" {
		session.Logger.SetInitialMessage(userMessage)
	}
	session.MsgCount++
	session.TurnRequestCount = 0
	session.turnPrimed = true
	session.StatusMessageCount = countChatStatusMessages(session.Messages) + 1
	resetChatTurnTokenUsage(session)
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
}

// appendChatTurnUserMessage 在用户输入 prompt 时立即把该 turn 的用户消息追加到
// session.Messages 并同步到会话存储，保证退出时不丢失最后 turn 的会话信息。
// 仅复用尚未被 actor 接受的同文预写行，不能覆盖已终结轮次的身份。
func appendChatTurnUserMessage(session *ChatSession, userMessage string) {
	appendChatTurnUserMessageWithTurnID(session, userMessage, "")
}

func appendChatTurnUserMessageWithTurnID(session *ChatSession, userMessage, turnID string) {
	if session == nil || strings.TrimSpace(userMessage) == "" {
		return
	}
	prepared := prepareChatTurnUserMessage(session, userMessage)
	if prepared == nil {
		return
	}
	if strings.TrimSpace(turnID) != "" {
		runtimechat.StampMessageTurnID(prepared, turnID)
	}
	if chatTurnUserMessageMatchesLast(session, prepared) {
		turnID = strings.TrimSpace(turnID)
		if turnID == "" || len(session.Messages) == 0 {
			return
		}
		lastIndex := len(session.Messages) - 1
		lastTurnID := strings.TrimSpace(runtimetypes.TurnID(session.Messages[lastIndex]))
		if lastTurnID == turnID {
			return
		}
		// Only a provisional row can be reconciled with actor admission.
		updated := *session.Messages[lastIndex].Clone()
		if updated.Metadata == nil {
			updated.Metadata = runtimetypes.NewMetadata()
		}
		updated.Metadata.Set(runtimetypes.MetadataKeyTurnID, turnID)
		session.promptMessagesMu.Lock()
		session.Messages[lastIndex] = updated
		session.promptMessagesMu.Unlock()

		session.resumeHistoryMu.Lock()
		if count := len(session.ResumeHistory); count > 0 {
			resumeIndex := count - 1
			resumeLast := session.ResumeHistory[resumeIndex]
			if resumeLast.Role == "user" && resumeLast.Content == prepared.Content &&
				runtimellm.MessageHasLocalInputImages(&resumeLast) == runtimellm.MessageHasLocalInputImages(prepared) {
				resumeUpdated := *resumeLast.Clone()
				if resumeUpdated.Metadata == nil {
					resumeUpdated.Metadata = runtimetypes.NewMetadata()
				}
				resumeUpdated.Metadata.Set(runtimetypes.MetadataKeyTurnID, turnID)
				session.ResumeHistory[resumeIndex] = resumeUpdated
			}
		}
		session.resumeHistoryMu.Unlock()
		warnIfChatSessionSyncFails(session, "send-prompt turn identity repair", syncRuntimeSessionFromChat(session))
		return
	}
	appendRuntimeMessage(session, *prepared)
	warnIfChatSessionSyncFails(session, "send-prompt persist", syncRuntimeSessionFromChat(session))
}

func prepareChatTurnUserMessage(session *ChatSession, userMessage string) *runtimetypes.Message {
	if session == nil || strings.TrimSpace(userMessage) == "" {
		return nil
	}
	if len(session.ImagePaths) > 0 {
		withImages, err := runtimellm.NewUserPromptMessageWithImages(userMessage, session.ImagePaths)
		if err == nil {
			return withImages
		}
	}
	return runtimellm.NewUserPromptMessage(userMessage)
}

// chatTurnUserMessageMatchesLast is shared by rendering, ID selection and
// persistence. Identical text is not a retry once the actor owns the old ID.
func chatTurnUserMessageMatchesLast(session *ChatSession, prepared *runtimetypes.Message) bool {
	if session == nil || prepared == nil {
		return false
	}
	count := len(session.Messages)
	if count == 0 {
		return false
	}
	last := &session.Messages[count-1]
	if !chatUserPromptMatches(last, prepared) {
		return false
	}
	id := runtimetypes.TurnID(*last)
	host := session.LocalRuntimeHost
	if id == "" || id == runtimetypes.TurnID(*prepared) || host == nil {
		return true
	}
	sessionID := currentRuntimeSessionID(session)
	if host.SessionHub != nil {
		if actor, ok := host.SessionHub.Get(sessionID); ok {
			if prior, ok := actor.StateSummary(); ok {
				return !prior.IsCurrentOrFinalizedTurn(id)
			}
		}
	}
	// Resume or model switch: the actor may not have been rebuilt yet.
	ctx, cancel := context.WithTimeout(context.Background(), chatRestoredPendingLoadTimeout)
	defer cancel()
	prior, err := host.loadRuntimeStatus(ctx, sessionID)
	return err == nil && !prior.Summary().IsCurrentOrFinalizedTurn(id)
}

func chatUserPromptMatches(message, prepared *runtimetypes.Message) bool {
	return message.Role == "user" && message.Content == prepared.Content &&
		runtimellm.MessageHasLocalInputImages(prepared) == runtimellm.MessageHasLocalInputImages(message)
}

// chatTurnUserPromptIsPendingRetry reports whether userMessage is a resend of the
// trailing provisional user message. In that case canonical history keeps a
// single user message (appendChatTurnUserMessage / SessionActor dedupe), so the
// renderer must not add a second user cell: the extra cell has no canonical
// counterpart and is replayed as a duplicate prompt on the next resume.
//
// Image attachments are excluded because appendChatTurnUserMessage compares the
// prepared message (tokens/metadata), which the render path does not have before
// sendMessage normalizes the input.
func chatTurnUserPromptIsPendingRetry(session *ChatSession, userMessage string) bool {
	if session == nil || len(session.ImagePaths) > 0 {
		return false
	}
	prepared := prepareChatTurnUserMessage(session, userMessage)
	if !chatTurnUserMessageMatchesLast(session, prepared) {
		return false
	}
	// Canonical session.Messages can lag the render plane (for example an
	// executor that returned a reply without syncing the assistant message back
	// into the CLI, or a resumed session whose trailing canonical user message
	// was never rendered). A same-text prompt is a retry only if that user cell
	// is still the last thing rendered. If an assistant/tool/command cell has
	// landed after it, this is a new turn and must be echoed; otherwise the
	// production presenter (which omits finalized transcript rows from the
	// viewport and delivers them only through HistoryCommit) leaves the user
	// with no prompt at all.
	if bridge := session.RuntimeEventBridge; bridge != nil {
		if retry, known := bridge.trailingUserCellRetryState(prepared.Content); known {
			return retry
		}
	}
	return true
}
