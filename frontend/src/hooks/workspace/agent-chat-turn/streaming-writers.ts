// 由 hooks/workspace/use-workspace-agent-chat-turn.ts 机械拆分而来（P0-2），仅搬迁不改语义。
//
// 流式写入层：把 SSE 事件映射为线程消息段/阶段状态与运行时元数据的写入闭包
// （工具段 upsert、工具结束、阶段切换、流式错误落盘）。本模块不持有 React 状态。

import { type Artifact, type ChatMessage, type Thread } from "@/data/mock";
import {
  buildAssistantMessageSegments,
  buildToolSegmentFromPayload,
  buildTurnJsonArtifact,
  closeRunningReasoningSegments,
  getAssistantMessageText,
  getToolErrorMessage,
  updateThreadMessage,
  upsertToolSegment,
  type ToolMessageSegment,
} from "@/lib/workspace-thread-state";
import type {
  AgentChatStreamChunkPayload,
  ChatStreamPhase,
} from "@/types/runtime";
import { clearLiveStreamText } from "@/lib/live-stream-text";
import { applyToolJobReceipt } from "@/lib/thread-state/jobs";

import { type ChatTurnRuntimeState } from "./turn-state";

/**
 * 直连通道收尾错误（连接超时 / 静默看门狗 / error 帧）到达时，消息可能已被
 * runtime 终态帧定稿（见 thread-state/events-live.ts 的
 * finalizeRuntimeTurnInThread）。此时不能重写正文——runtime 通道渲染的回复
 * 仍然有效，只追加一条告警行；线程级降级由调用方写 transport/lastError 承担。
 *
 * 返回 null = 消息仍可被错误文本重写（调用方走既有路径）。
 */
export function appendStreamErrorNoticeToFinalizedMessage(
  message: ChatMessage,
  heading: string,
  content: string,
): ChatMessage | null {
  if (message.streaming === true || message.segments.length === 0) {
    return null;
  }
  const last = message.segments[message.segments.length - 1];
  if (
    last.type === "callout" &&
    last.title === heading &&
    last.content === content
  ) {
    // 重复的收尾错误（重试 / 双通道）不重复追加。
    return message;
  }
  return {
    ...message,
    segments: [
      ...message.segments,
      { type: "callout", title: heading, tone: "warning", content },
    ],
  };
}

export type StreamingWriterDeps = {
  assistantMessageId: string;
  attachTurnArtifact: (artifact: Artifact) => void;
  frameScheduler: { cancel: () => void };
  phaseRef: { current: ChatStreamPhase | null };
  setPhase: (phase: ChatStreamPhase | null) => void;
  turnId: string;
  turnState: ChatTurnRuntimeState;
  updateCurrentThread: (updater: (thread: Thread) => Thread) => void;
};

export type StreamingWriters = {
  handleToolEnd: (payload: AgentChatStreamChunkPayload) => void;
  setPhaseAndRef: (nextPhase: ChatStreamPhase | null) => void;
  updateStreamingError: (message: string, heading?: string) => void;
  upsertLiveToolSegment: (
    payload: AgentChatStreamChunkPayload,
    status: ToolMessageSegment["status"],
    eventType: string,
  ) => void;
};

// runtime 可能比直连流先插入同一工具。直连首次见到该调用时，累计正文都属于
// 工具之前；两帧之间的结构快照也可能已把进度尾巴暂时写在工具之后。
function settleTextBeforeTool(
  message: ChatMessage,
  toolCallId: string | undefined,
  text: string,
  source: string,
) {
  const segments = closeRunningReasoningSegments(message.segments);
  const rendered = getAssistantMessageText(message);
  if (!text.startsWith(rendered)) return segments;

  const index = toolCallId
    ? segments.findIndex((segment) => segment.type === "tool" && segment.toolCallId === toolCallId)
    : -1;
  const suffix = index < 0 ? [] : segments.slice(index);
  if (text === rendered && !suffix.some((segment) => segment.type === "text")) return segments;
  const before = buildAssistantMessageSegments(text, source, "", {
    existingSegments: index < 0 ? segments : segments.slice(0, index),
  });
  return [...before, ...suffix.filter((segment) => segment.type !== "text")];
}

export function createStreamingWriters(
  deps: StreamingWriterDeps,
): StreamingWriters {
  const {
    assistantMessageId,
    attachTurnArtifact,
    frameScheduler,
    phaseRef,
    setPhase,
    turnId,
    turnState,
    updateCurrentThread,
  } = deps;

  const seenToolCalls = new Set<string>();
  const upsertLiveToolSegment = (
    payload: AgentChatStreamChunkPayload,
    status: ToolMessageSegment["status"],
    eventType: string,
  ) => {
    const tool = buildToolSegmentFromPayload(payload, status);
    const firstFrame = !tool.toolCallId || !seenToolCalls.has(tool.toolCallId);
    if (tool.toolCallId) seenToolCalls.add(tool.toolCallId);
    turnState.toolPayloads.push(payload);
    // 工具帧 = 推理块边界（见 turn-state 的 reasoningBlockToolCounts）：之后的推理
    // 增量属于新的一块，结构快照据此把新块插到这行工具之后。
    turnState.toolFrameCount += 1;
    // 文字可能还在等待低频结构提交。按工具到达时的快照封住上一段，
    // 不能在 React 执行 updater 时再读已经继续增长的 turnState。
    const { streamedText, currentSource } = turnState;
    if (firstFrame) turnState.textBeforeTool = streamedText;
    setPhaseAndRef("tool");
    attachTurnArtifact(
      buildTurnJsonArtifact(
        turnId,
        "tool-events",
        "Tool events observed during agent chat SSE.",
        turnState.toolPayloads,
      ),
    );
    // 工具帧 = 推理阶段已结束：收尾消息里仍在跑的推理段，并让后续流式帧按
    // 新阶段渲染（渲染层曾把 reasoningRunning 写死为 true，推理行会一直转圈）。
    turnState.reasoningRunning = false;
    updateCurrentThread((thread) => {
      const updated = updateThreadMessage(thread, assistantMessageId, (message) => {
        const segments = firstFrame && streamedText
          ? settleTextBeforeTool(message, tool.toolCallId, streamedText, currentSource)
          : closeRunningReasoningSegments(message.segments);
        return { ...message, segments: upsertToolSegment(segments, tool) };
      });
      const next = status === "finished"
        ? applyToolJobReceipt(updated, tool.name, payload.metadata)
        : updated;
      return { ...next, lastRuntimeEventType: `${eventType}:${tool.name}` };
    });
  };

  const handleToolEnd = (payload: AgentChatStreamChunkPayload) => {
    const hasError = Boolean(getToolErrorMessage(payload));
    upsertLiveToolSegment(payload, hasError ? "error" : "finished", "tool_end");
    if (hasError) {
      setPhaseAndRef("tool");
    }
  };

  const setPhaseAndRef = (nextPhase: ChatStreamPhase | null) => {
    phaseRef.current = nextPhase;
    setPhase(nextPhase);
  };

  const updateStreamingError = (
    message: string,
    heading = "Runtime stream failed.",
  ) => {
    frameScheduler.cancel();
    const hasStreamedText = turnState.streamedText.trim().length > 0;
    updateCurrentThread((thread) =>
      updateThreadMessage(thread, assistantMessageId, (currentMessage) => {
        // 2026-09-18：直连通道的收尾错误（连接超时 / 静默看门狗 / error 帧）
        // 到达时，消息可能已被 runtime 终态帧定稿（见 thread-state/events-live.ts
        // 的 finalizeRuntimeTurnInThread）。此时不能重写正文——runtime 通道渲染
        // 的回复仍然有效，直连侧只追加一条告警行；线程级降级由调用方写
        // transport/lastError 承担。
        const finalizedNotice = appendStreamErrorNoticeToFinalizedMessage(
          currentMessage,
          heading,
          message,
        );
        if (finalizedNotice) {
          return finalizedNotice;
        }
        const segments = buildAssistantMessageSegments(
          hasStreamedText ? turnState.streamedText : `${heading}\n\n${message}`,
          turnState.currentSource,
          turnState.reasoningText,
          {
            existingSegments: currentMessage.segments,
            reasoningBlocks: turnState.reasoningBlocks,
            reasoningBlockToolCounts: turnState.reasoningBlockToolCounts,
          },
        );
        if (hasStreamedText) {
          segments.push({
            type: "callout",
            source: "stream-error",
            title: heading,
            tone: "warning",
            content: message,
          });
        }
        return {
          ...currentMessage,
          author: "Runtime error",
          label: "error",
          // 两种中断都要保住历史还没有的正文和告警。只有收到服务端错误帧
          // 才能确认回合失败，读端断开后 detached 回合仍可继续。
          interrupted: true,
          interruptionSource: turnState.receivedErrorEvent ? "server" : "transport",
          streaming: false,
          segments,
        };
      }),
    );
    // 错误定稿同样写回了完整文本，live 记录作废（见 finalize-turn 同处注释）。
    clearLiveStreamText(assistantMessageId);
  };
  return {
    handleToolEnd,
    setPhaseAndRef,
    updateStreamingError,
    upsertLiveToolSegment,
  };
}
