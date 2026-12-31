/**
 * S5：composer 的「带图发送」接线（`submit_prompt.images`）。
 *
 * 为什么独立成 hook：`use-workspace-agent-chat-turn.ts` 已到 P0-2 的 500 非空行上限，
 * 而这段逻辑自洽——它只做三件事：把回合脚手架（prepareTurn）转成本地回合身份、
 * 投递运行时命令、把回执写回 UI。上传/发送的数据真值仍由调用方持有。
 *
 * 语义（与 `image-prompt-turn` 一致，绝无乐观伪造）：
 * - 只投递**已上传成功**的服务端路径（调用方传进来的就是这些）；
 * - 新聊天先初始化真实会话，202 转交运行时事件流，绝不自动重发。
 */

import { useCallback, useEffect, useRef, useState } from "react";
import { createImageSessionSetup, UnconfirmedSessionCreation } from "./image-session";
import type { submissionStore } from "./submissions";
import type { TurnStops } from "../stop-responding";
import { type Dispatch, type SetStateAction } from "react";

import { type Thread } from "@/data/mock";
import type { AgentChatTurnBootstrap } from "@/hooks/workspace/agent-chat-turn/turn-bootstrap";
import { type SessionTurnRegistry } from "@/hooks/workspace/agent-chat-turn/session-turn-registry";
import {
  startImagePromptTurn,
  type ComposerImageSubmitNotice,
} from "@/hooks/workspace/agent-chat-turn/image-prompt-turn";
import { normalizeSessionId } from "@/lib/session-id";
import { normalizeRuntimePromptImages } from "@/lib/runtime-api";
import {
  createStreamingAssistantMessage,
  type RuntimeDeltaCoordinator,
  upsertArtifact,
} from "@/lib/workspace-thread-state";
import type { RuntimeTeamReference } from "@/types/runtime";

export type UseComposerImageSubmitOptions = {
  /** 回合脚手架工厂（由宿主注入 `prepareAgentChatTurn` 的实参；会话由本 hook 校验后传入）。 */
  prepareTurn: (
    prompt: string,
    thread: Thread,
    teamRef?: RuntimeTeamReference,
  ) => AgentChatTurnBootstrap;
  selectedThread: Thread | undefined;
  selectedTurnKey: string;
  setDraft: (value: string) => void;
  setSelectedArtifactId: (artifactId: string | null) => void;
  setThreads: Dispatch<SetStateAction<Thread[]>>;
  turnRegistry: SessionTurnRegistry;
  deltaCoordinator?: RuntimeDeltaCoordinator;
  clearAttachments: () => void;
  bindSubmission?: (id: string, paths: readonly string[]) => () => void;
  onCreated?: (sessionId: string) => void;
  store?: ReturnType<typeof submissionStore>;
  stops?: TurnStops;
  draft?: string;
  onSessionTouched?: () => void;
};

export type ComposerImageSubmitController = {
  notice: ComposerImageSubmitNotice | null;
  pendingCommand?: { sessionId: string; localId: string; turnId?: string };
  dismissNotice: () => void;
  /** 返回 false = 未启动（无会话 / 会话忙 / 无图）。 */
  start: (
    prompt: string,
    images: readonly string[],
    teamRef?: RuntimeTeamReference,
  ) => boolean;
};

export function useComposerImageSubmit({
  prepareTurn,
  selectedThread,
  selectedTurnKey,
  setDraft,
  setSelectedArtifactId,
  setThreads,
  turnRegistry,
  deltaCoordinator,
  clearAttachments,
  bindSubmission, onCreated, store, stops, draft,
  onSessionTouched,
}: UseComposerImageSubmitOptions): ComposerImageSubmitController {
  const [notice, setNotice] = useState<ComposerImageSubmitNotice | null>(null);
  const [pendingCommand, setPendingCommand] =
    useState<ComposerImageSubmitController["pendingCommand"]>();
  const [setup] = useState(createImageSessionSetup);
  const current = useRef(selectedTurnKey);
  useEffect(() => { current.current = selectedTurnKey; }, [selectedTurnKey]);

  const dismissNotice = useCallback(() => {
    setNotice(null);
  }, []);

  const start = useCallback(
    (
      prompt: string,
      images: readonly string[],
      teamRef?: RuntimeTeamReference,
    ): boolean => {
      const normalized = normalizeRuntimePromptImages(images);
      if (!selectedThread || normalized.length === 0) {
        return false;
      }
      const existing = normalizeSessionId(selectedThread.sessionId ?? "");
      if (!existing && (selectedThread.id !== "new" || !onCreated)) {
        setNotice({
          tone: "error",
          messageKey: "composer.attachments.needsSession",
        });
        return false;
      }
      // 提交闸门按会话（同会话单飞）：注册表条目在收尾前一直挡住第二次提交。
      if (turnRegistry.isBusy(selectedTurnKey)) {
        return false;
      }
      const prepared = prepareTurn(prompt, selectedThread, teamRef);
      prepared.turnState.imagePrompt = true;
      turnRegistry.beginTurn({
        key: selectedTurnKey,
        threadId: prepared.threadId,
        turnId: prepared.turnId,
        controller: prepared.controller,
        turnState: prepared.turnState,
      });
      turnRegistry.setStalled(selectedTurnKey, false);
      store?.start(prepared.turnId, selectedTurnKey, selectedTurnKey, draft ?? prompt, true);
      setDraft("");
      setNotice(null);
      prepared.turnTrajectoryStore.reset();
      const finishTurn = () => {
        deltaCoordinator?.endTurn(prepared.turnId);
        turnRegistry.finishTurn(prepared.turnId);
      };
      const dispatch = (sessionId: string) => {
      if (!existing) {
        prepared.threadSnapshot = { ...prepared.threadSnapshot, id: sessionId, sessionId };
        prepared.threadId = sessionId;
        prepared.turnState.currentSessionId = sessionId;
        turnRegistry.adopt(selectedTurnKey, sessionId);
        store?.update(prepared.turnId, { thread: sessionId, origin: sessionId });
        if (current.current === selectedTurnKey) onCreated?.(sessionId);
      }

      const updateCurrentThread = (updater: (thread: Thread) => Thread) => {
        setThreads((current) => {
          const existingIndex = current.findIndex(
            (thread) => thread.id === prepared.threadId,
          );
          if (existingIndex === -1) {
            return [updater(prepared.threadSnapshot), ...current];
          }
          return current.map((thread) =>
            thread.id === prepared.threadId ? updater(thread) : thread,
          );
        });
      };
      updateCurrentThread((thread) => ({
        ...thread,
        updatedAt: new Date().toISOString(),
        transport: thread.transport === "live" ? "live" : "mock",
        lastError: null,
        artifacts: upsertArtifact(thread.artifacts, prepared.requestArtifact),
        messages: [
          ...thread.messages,
          prepared.userMessage,
          createStreamingAssistantMessage(
            prepared.assistantMessageId,
            [prepared.requestArtifact.id],
            prepared.turnId,
          ),
        ],
      }));
      setSelectedArtifactId(prepared.requestArtifact.id);

      startImagePromptTurn({
        sessionId,
        prompt,
        images: normalized,
        teamRef,
        threadId: prepared.threadId,
        turnId: prepared.turnId,
        assistantMessageId: prepared.assistantMessageId,
        userMessage: prepared.userMessage,
        controller: prepared.controller,
        updateCurrentThread,
        setNotice,
        clearAttachments: bindSubmission?.(sessionId, normalized) ?? clearAttachments,
        settle: (state, serverTurnId) => {
          if (state === "pending") {
            setPendingCommand({ sessionId, localId: prepared.turnId, turnId: serverTurnId });
          }
          if (!state || state === "rejected") stops?.finish(sessionId, prepared.turnId);
          store?.update(prepared.turnId, state && state !== "pending" ? { state } : undefined);
        },
        onSessionTouched: () => {
          onSessionTouched?.();
        },
        finishTurn,
      });
      };
      if (existing) dispatch(existing);
      else void setup(prepared.requestPayload, prepared.controller.signal).then(dispatch, (error) => {
        const unconfirmed = error instanceof UnconfirmedSessionCreation;
        store?.update(prepared.turnId, { state: unconfirmed ? "creationUnknown" : "rejected" });
        if (!prepared.controller.signal.aborted && !(unconfirmed && store)) {
          setNotice({ tone: "error", messageKey: "composer.attachments.setupFailed",
            values: { reason: String(error) } });
        }
        onSessionTouched?.();
        finishTurn();
      });
      return true;
    },
    [
      clearAttachments,
      bindSubmission, setup, onCreated, store, stops, draft,
      deltaCoordinator,
      onSessionTouched,
      prepareTurn,
      selectedThread,
      selectedTurnKey,
      setDraft,
      setSelectedArtifactId,
      setThreads,
      turnRegistry,
    ],
  );

  return { notice, pendingCommand, dismissNotice, start };
}
