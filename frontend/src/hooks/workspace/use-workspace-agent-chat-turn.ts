import { startTransition, useEffect, useState, useSyncExternalStore } from "react";
import { useNavigate } from "react-router-dom";

import { useAppSettings } from "@/core/settings";
import { createConnectTimeoutGuard } from "@/hooks/workspace/agent-chat-turn/connect-timeout";
import { createTurnFinalizer } from "@/hooks/workspace/agent-chat-turn/finalize-turn";
import { maybeShowDesktopNotification } from "@/hooks/workspace/agent-chat-turn/notifications";
import {
  CHAT_STREAM_IDLE_TIMEOUT_MS,
  shouldIgnoreTerminalStreamError,
} from "@/hooks/workspace/agent-chat-turn/shared";
import { applyChatStreamStall } from "@/hooks/workspace/agent-chat-turn/stall";
import { useComposerAttachments } from "@/hooks/workspace/composer/use-composer-attachments";
import { useComposerDraft } from "@/hooks/workspace/composer/use-composer-draft";
import { useComposerImageSubmit } from "@/hooks/workspace/composer/use-composer-image-submit";
import { createAgentChatStreamHandlers } from "@/hooks/workspace/agent-chat-turn/stream-handlers";
import { createTurnFrameScheduler } from "@/hooks/workspace/agent-chat-turn/streaming-frame";
import { createStreamingWriters } from "@/hooks/workspace/agent-chat-turn/streaming-writers";
import { bindSessionTurn } from "@/hooks/workspace/agent-chat-turn/session-turn-registry";
import { prepareAgentChatTurn, type AgentChatSubmitOptions } from "@/hooks/workspace/agent-chat-turn/turn-bootstrap";
import { createTurnThreadBindings } from "@/hooks/workspace/agent-chat-turn/turn-bindings";
import { useSessionTurnView } from "@/hooks/workspace/agent-chat-turn/use-session-turn-view";
import { useChatTurnReasoningEffort } from "@/hooks/workspace/agent-chat-turn/use-reasoning-effort";
import { useRuntimeModelCatalog } from "@/hooks/workspace/use-runtime-model-catalog";
import { useRuntimeSkillCatalog } from "@/hooks/workspace/use-runtime-skill-catalog";
import { useOwnedTrajectoryStore } from "@/hooks/workspace/use-trajectory-store-pool";
import type { WorkspaceAgentChatTurnOptions } from "@/hooks/workspace/agent-chat-turn/workspace-agent-chat-turn-options";
import { createTurnStops, stopWorkspaceTurn } from "./stop-responding";
import { rejection, useSubmissions } from "./composer/submissions";
import { NEW_THREAD_ID } from "@/hooks/workspace/use-workspace-thread-selection";
import {
  streamAgentChat,
  normalizeRuntimePromptImages,
} from "@/lib/runtime-api";
import { isSseIdleTimeoutError } from "@/api/runtime/sse";
import { getSessionLeaseConflictTitle } from "@/api/runtime/shared";
import { normalizeSessionId } from "@/lib/session-id";
import {
  createStreamingAssistantMessage,
  getErrorMessage,
  upsertArtifact,
} from "@/lib/workspace-thread-state";

export {
  resolveChatTurnWorkspacePath,
  shouldIgnoreTerminalStreamError,
} from "@/hooks/workspace/agent-chat-turn/shared";

export function useWorkspaceAgentChatTurn({
  deltaCoordinator,
  onSessionTouched,
  pendingPermissionMode = "",
  pendingPermissionModeConfirm = false,
  pendingProfileRef = "",
  selectedThread,
  setSelectedArtifactId,
  setThreads,
  trajectoryStore: providedTrajectoryStore,
  trajectoryStorePool,
  userId,
  workspacePath,
  draftScope = userId ?? "",
  directoryMissing = false,
}: WorkspaceAgentChatTurnOptions) {
  const { settings } = useAppSettings();
  const navigate = useNavigate();
  // P1-4：草稿按会话持久化（sessionId 优先、线程 id 兜底），提交/清空即删除条目。
  const composer = useComposerDraft({
    thread: selectedThread,
  });
  const { threadKey } = composer;
  const [stops] = useState(createTurnStops);
  const notices = useSyncExternalStore(stops.subscribe, stops.getSnapshot);
  // P1-4 子片 2：附件草稿轨与草稿同口径（sessionId 优先、线程 id 兜底）。
  const composerAttachments = useComposerAttachments({ threadKey });
  const { draft, setDraft, recovery, store } = useSubmissions(
    draftScope, composer, composerAttachments.attachments.length,
  );
  // Batch 1（去单例）：回合状态按会话分键，页面只消费「选中会话」的那份视图。
  const {
    activeSessionKeys,
    activeTurnId,
    clearStreamStall,
    isResponding,
    phase,
    selectedTurnKey,
    streamStalled,
    turnRegistry,
  } = useSessionTurnView(selectedThread);
  const notice = notices.find((item) => item.sessionId === threadKey ||
    (!!activeTurnId && item.localId === activeTurnId));
  const stopPending = !!notice && !notice.idle && notice.status !== "changed";
  const trajectoryStore = useOwnedTrajectoryStore(providedTrajectoryStore);
  const {
    modelOptions,
    providerOptions,
    runtimeModels,
    runtimeModelsError,
    runtimeModelsLoading,
    selectedModel,
    selectedProvider,
    setSelectedModel,
    setSelectedProvider,
  } = useRuntimeModelCatalog();

  const {
    runtimeSkills,
    runtimeSkillsError,
    runtimeSkillsLoading,
  } = useRuntimeSkillCatalog();

  const {
    flushDraftReasoningEffort,
    reasoningEffortDefault,
    reasoningEffortError,
    reasoningEffortOptions,
    selectedReasoningEffort,
    setReasoningEffort,
  } = useChatTurnReasoningEffort({
    onSessionTouched,
    runtimeModels,
    selectedModel,
    selectedProvider,
    selectedThread,
  });

  useEffect(() => {
    return () => {
      // 卸载中止所有在途会话请求（单会话时与旧实现等价）。
      turnRegistry.abortAll();
      stops.reset();
    };
  }, [turnRegistry, stops]);

  // S5：带图发送（submit_prompt.images）。回执与在途闸门都由该 hook 持有：
  // 回合脚手架仍走同一份 prepareAgentChatTurn，保证身份 / 轨迹 / 停止语义一致。
  const imageSubmit = useComposerImageSubmit({
    stops,
    clearAttachments: composerAttachments.clearAttachments,
    bindSubmission: composerAttachments.bindSubmission,
    onCreated: (id) => {
      composer.migrate(NEW_THREAD_ID, id);
      navigate(`/workspace/sessions/${encodeURIComponent(id)}`);
    },
    store, draft,
    deltaCoordinator,
    onSessionTouched,
    prepareTurn: (prompt, thread, teamRef) =>
      prepareAgentChatTurn({
        deltaCoordinator,
        prompt,
        selectedModel,
        selectedProvider,
        selectedReasoningEffort,
        selectedThread: thread,
        settings,
        trajectoryStore,
        trajectoryStorePool,
        userId,
        workspacePath,
        permissionMode: pendingPermissionMode,
        permissionModeConfirm: pendingPermissionModeConfirm,
        profile: pendingProfileRef,
        teamRef,
      }),
    selectedThread,
    selectedTurnKey,
    setDraft,
    setSelectedArtifactId,
    setThreads,
    turnRegistry,
  });

  /**
   * 提交回合；options 供 `/skill` 覆盖 prompt 与 expose_skills，
   * `images`（S5）走运行时命令通道（`submit_prompt.images`）。返回是否已启动。
   */
  function submitPrompt(options?: AgentChatSubmitOptions): boolean {
    const prompt = (options?.prompt ?? draft).trim();
    if (!prompt || !selectedThread || directoryMissing) {
      return false;
    }
    // 提交闸门按会话（Batch 1 G1）：同会话单飞（服务端 ErrSessionBusy 的镜像），
    // 跨会话并行——A 在跑不再阻塞 B 的提交。
    if (!threadKey || store.busy(threadKey) || stopPending || turnRegistry.isBusy(selectedTurnKey)) {
      return false;
    }
    if (recovery?.blockedReason) return false;
    const images = normalizeRuntimePromptImages(options?.images);
    if (recovery?.hadImages && !images.length) return false;
    if (images.length > 0) {
      return imageSubmit.start(prompt, images, options?.teamRef);
    }

    const {
      assistantMessageId,
      controller,
      requestArtifact,
      requestPayload,
      sessionIdBeforeTurn,
      threadId,
      threadSnapshot,
      turnId,
      turnKey,
      turnState,
      turnTrajectoryStore,
      userMessage,
    } = prepareAgentChatTurn({
      deltaCoordinator,
      prompt,
      selectedModel,
      selectedProvider,
      selectedReasoningEffort,
      selectedThread,
      settings,
      trajectoryStore,
      trajectoryStorePool,
      userId,
      workspacePath,
      exposeSkills: options?.exposeSkills,
      permissionMode: options?.permissionMode ?? pendingPermissionMode,
      permissionModeConfirm:
        options?.permissionModeConfirm ?? pendingPermissionModeConfirm,
      profile: options?.profile ?? pendingProfileRef,
      teamRef: options?.teamRef,
    });
    turnRegistry.beginTurn({
      key: turnKey,
      threadId,
      turnId,
      controller,
      turnState,
    });
    // 既有写入器按 ref / setter 形状接收相位与在途身份：桥接到本回合的条目。
    const { activeTurnIdRef, phaseRef, setActiveTurnId, setPhase } =
      bindSessionTurn(turnRegistry, turnId);

    const {
      attachTurnArtifact,
      pushTrajectory,
      setStreamingMessage,
      updateCurrentThread,
    } = createTurnThreadBindings({
      assistantMessageId,
      setThreads,
      threadId,
      threadSnapshot,
      turnState,
      turnTrajectoryStore,
    });

    const frameScheduler = createTurnFrameScheduler(turnState, setStreamingMessage);

    const notifyFailure = (message: string) => {
      maybeShowDesktopNotification(
        settings.notification.enabled && settings.notification.desktop,
        `${threadSnapshot.title} failed`,
        message,
        turnState.currentSessionId || threadId,
      );
    };

    const {
      handleToolEnd,
      setPhaseAndRef,
      updateStreamingError,
      upsertLiveToolSegment,
    } = createStreamingWriters({
      assistantMessageId,
      attachTurnArtifact,
      frameScheduler,
      phaseRef,
      setPhase,
      turnId,
      turnState,
      updateCurrentThread,
    });

    const finalizeTurn = createTurnFinalizer({
      activeTurnIdRef,
      assistantMessageId,
      frameScheduler,
      onSessionTouched,
      setActiveTurnId,
      setPhaseAndRef,
      setSelectedArtifactId,
      settings,
      threadId,
      threadSnapshot,
      trajectoryStore: turnTrajectoryStore,
      turnId,
      turnState,
      updateCurrentThread,
    });

    store.start(turnId, threadKey, threadId, draft);
    composer.setDraft("");
    // 新 turn 开始：轨迹快照 reset（同步于首个 SSE 事件之前，避免
    // 导航渲染迟到的 effect reset 打断流事件收集造成 seq gap）。
    turnTrajectoryStore.reset();
    turnRegistry.setStalled(turnKey, false);
    setPhaseAndRef("connecting");
    frameScheduler.attachVisibilityListener();
    const connectTimeout = createConnectTimeoutGuard({
      controller,
      onTimeout: () => {
        const message =
          "连接 runtime 超时（可能被其他 aicli 进程占用的共享数据库锁定），请稍后重试。";
        updateStreamingError(message);
        updateCurrentThread((thread) => ({
          ...thread,
          updatedAt: new Date().toISOString(),
          transport: "error",
          lastError: message,
        }));
      },
      turnState,
    });
    connectTimeout.start();
    if (selectedThread.id === NEW_THREAD_ID) {
      startTransition(() => {
        navigate(`/workspace/chats/${threadId}`);
      });
    }
    updateCurrentThread((thread) => ({
      ...thread,
      updatedAt: new Date().toISOString(),
      transport: thread.transport === "live" ? "live" : "mock",
      lastError: null,
      artifacts: upsertArtifact(thread.artifacts, requestArtifact),
      messages: [
        ...thread.messages,
        userMessage,
        createStreamingAssistantMessage(
          assistantMessageId,
          [requestArtifact.id],
          turnId,
        ),
      ],
    }));
    setSelectedArtifactId(requestArtifact.id);

    // 直连 chat 流的占位身份：草稿（尚无会话）没有 runtime 通道，天然无冲突。
    const directStreamSessionId =
      sessionIdBeforeTurn || turnState.currentSessionId;

    void (async () => {
      try {
        // 跨通道单写者选举：持有时 /runtime/stream 只消费不应用，避免同一
        // 推理块被两条通道各写一半后在结构提交里互相覆盖（丢词/重复）。
        deltaCoordinator?.holdDirectStream(directStreamSessionId);
        await streamAgentChat(
          requestPayload,
          {
            idleTimeoutMs: CHAT_STREAM_IDLE_TIMEOUT_MS,
            // 任意字节（含注释帧）即视为连接已建立：与 sse.ts 读侧看门狗同口径，
            // 服务端排队/前置阶段也会每 15s 补 `: keepalive`，连接守卫不再误杀。
            onActivity: () => {
              turnState.receivedStreamBytes = true;
            },
            signal: controller.signal,
            ...createAgentChatStreamHandlers({
              onIdentity(sessionId, serverId) {
                if (!sessionIdBeforeTurn) {
                  composer.migrate(threadId, sessionId);
                  turnRegistry.resolveThreadKey(threadId, sessionId);
                  store.update(turnId, { origin: sessionId });
                }
                stops.bind(turnId, sessionId, serverId);
              },
              onTerminal(cancelled) {
                store.update(turnId);
                stops.finish(turnState.currentSessionId, turnState.serverTurnId || turnId, cancelled);
              },
              assistantMessageId,
              attachTurnArtifact,
              controller,
              deltaCoordinator,
              finalizeTurn,
              frameScheduler,
              handleToolEnd,
              notifyFailure,
              pushTrajectory,
              sessionId: threadSnapshot.sessionId,
              setPhaseAndRef,
              turnId,
              turnState,
              updateCurrentThread,
              updateStreamingError,
              upsertLiveToolSegment,
            }),
          },
        );
        if (!turnState.turnFinalized && !turnState.receivedErrorEvent) {
          if (turnState.finalResult) {
            finalizeTurn();
            store.update(turnId);
            stops.finish(turnState.currentSessionId, turnState.serverTurnId || turnId);
          } else {
            applyChatStreamStall({ notifyFailure, updateCurrentThread, updateStreamingError });
          }
        }
      } catch (error) {
        const rejected = !turnState.receivedStreamBytes && rejection(error);
        if (rejected) {
          store.update(turnId, { state: rejected });
          composer.migrate(threadId, threadKey);
          setThreads((threads) => threads.flatMap((t) => {
            if (t.id !== threadId) return [t];
            if (!sessionIdBeforeTurn) return [];
            return [{ ...t, messages: t.messages.filter((m) =>
              m.id !== userMessage.id && m.id !== assistantMessageId),
              artifacts: t.artifacts.filter((a) => a.id !== requestArtifact.id) }];
          }));
          stops.finish(sessionIdBeforeTurn, turnId);
          return;
        }
        if (turnState.connectTimedOut) {
          // 连接超时错误已在超时回调中写入线程状态（transport/lastError 及
          // 消息段错误提示），此处直接返回，避免 finalizeTurn 清空 lastError。
          return;
        }
        if (isSseIdleTimeoutError(error)) {
          // 读侧静默看门狗命中：本页流已死，但回合 detached，服务端可能仍在跑。
          turnRegistry.setStalled(turnKey, true);
          applyChatStreamStall({ notifyFailure, updateCurrentThread, updateStreamingError });
          return;
        }
        if (controller.signal.aborted) {
          return;
        }
        if (
          shouldIgnoreTerminalStreamError({
            finalized: turnState.turnFinalized,
            aborted: false,
          })
        ) {
          return;
        }
        const message = getErrorMessage(error, "agent chat stream failed");
        updateStreamingError(
          message,
          getSessionLeaseConflictTitle(error),
        );
        updateCurrentThread((thread) => ({
          ...thread,
          updatedAt: new Date().toISOString(),
          transport: "error",
          lastError: message,
        }));
        notifyFailure(message);
      } finally {
        stops.releaseLocal(turnId);
        if (store.snapshot().items.some((item) => item.id === turnId && item.state === "sending")) {
          const executed = turnState.streamedText || turnState.reasoningText || turnState.finalResult;
          store.update(turnId, executed ? undefined : { state: "unknown" });
          onSessionTouched?.();
        }
        connectTimeout.clear();
        frameScheduler.cancel();
        frameScheduler.detachVisibilityListener();
        if (turnRegistry.isTurnRunning(turnId)) {
          activeTurnIdRef.current = null;
          setActiveTurnId(null);
        }
        deltaCoordinator?.releaseDirectStream(directStreamSessionId);
        deltaCoordinator?.endTurn(turnId);
        // 条目删除 = isResponding→false、phase→null（与旧 finally 同步）。
        turnRegistry.finishTurn(turnId);
        setPhaseAndRef(null);

        // 草稿线程首轮结束后会话才落库：补写用户预先选择的档位。
        if (!sessionIdBeforeTurn) {
          flushDraftReasoningEffort(normalizeSessionId(turnState.currentSessionId));
        }
      }
    })();
    return true;
  }

  function stopResponding(key = selectedTurnKey, remoteId?: string) {
    stopWorkspaceTurn(stops, turnRegistry, key, remoteId);
  }

  return {
    stops, notice, recovery, stopPending,
    activeSessionKeys,
    composerAttachments,
    draft,
    imageSubmitFeedback: imageSubmit,
    isResponding,
    streamStalled,
    activeTurnId,
    phase,
    clearStreamStall,
    trajectoryStore,
    modelOptions,
    providerOptions,
    // P2-7 子片 3：原始运行时目录（`/model` 弹窗按 provider 分组的唯一数据源）。
    runtimeModels,
    runtimeModelsError,
    runtimeModelsLoading,
    runtimeSkills,
    runtimeSkillsError,
    runtimeSkillsLoading,
    reasoningEffortError,
    reasoningEffortOptions,
    reasoningEffortDefault,
    selectedModel,
    selectedProvider,
    selectedReasoningEffort,
    setDraft,
    setReasoningEffort,
    setSelectedModel,
    setSelectedProvider,
    stopResponding,
    submitPrompt,
  };
}
