import { describe, expect, it, vi } from "vitest";

import { type ChatMessage } from "@/data/mock";
import { createThread } from "@/lib/thread-state/test-fixtures";
import { applyRuntimeEventToThread, buildAssistantMessageSegments } from "@/lib/workspace-thread-state";

import { appendStreamErrorNoticeToFinalizedMessage, createStreamingWriters } from "./streaming-writers";
import { createTurnRuntimeState } from "./turn-state";

function finalizedMessage(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: "turn-1-assistant",
    role: "assistant",
    author: "Runtime assistant",
    label: "runtime",
    streaming: false,
    segments: [{ type: "text", content: "ok" }],
    ...overrides,
  } as ChatMessage;
}

it.each([false, true])("工具桥接帧抢先到达时，直连进度仍在工具前（中间有快照：%s）", (flush) => {
  let thread = createThread();
  const message = finalizedMessage({
    streaming: true, runtimeTurnId: "turn-1", segments: [{ type: "text", content: "检查" }],
  });
  thread.messages = [message];
  const payload = { tool_call: { id: "call-1", name: "shell" }, turn_id: "turn-1" };
  const event = { type: "chat.sse.tool_start", timestamp: thread.updatedAt, payload };
  thread = applyRuntimeEventToThread(thread, "session-1", [event], event, "turn-1");
  const tool = expect.objectContaining({ type: "tool", toolCallId: "call-1" });
  expect(thread.messages[0].segments).toEqual([...message.segments, tool]);

  const turnState = createTurnRuntimeState(thread);
  const writers = createStreamingWriters({
    assistantMessageId: message.id, turnId: "turn-1", turnState,
    attachTurnArtifact: vi.fn(), frameScheduler: { cancel: vi.fn() },
    phaseRef: { current: null }, setPhase: vi.fn(),
    updateCurrentThread: (update) => { thread = update(thread); },
  });
  const snapshot = () => buildAssistantMessageSegments(turnState.streamedText, "runtime", "", {
    existingSegments: thread.messages[0].segments,
  });
  turnState.streamedText = "检查记录。";
  if (flush) thread.messages[0].segments = snapshot();
  writers.upsertLiveToolSegment(payload, "started", "tool_start");
  const progress = { type: "text", content: "检查记录。" };
  expect(thread.messages[0].segments).toEqual([progress, tool]);

  // 同一工具的状态更新不能把新答案也拉回工具之前。
  turnState.streamedText += "全部通过。";
  writers.handleToolEnd(payload);
  expect(turnState.textBeforeTool).toBe(progress.content);
  expect(snapshot()).toEqual([progress, tool, { type: "text", content: "全部通过。" }]);
});

describe("appendStreamErrorNoticeToFinalizedMessage", () => {
  it("keeps the finalized reply and appends a warning callout", () => {
    const next = appendStreamErrorNoticeToFinalizedMessage(
      finalizedMessage(),
      "Runtime stream failed.",
      "连接超时",
    );

    expect(next?.segments[0]).toEqual({ type: "text", content: "ok" });
    expect(next?.segments[1]).toMatchObject({
      type: "callout",
      tone: "warning",
      title: "Runtime stream failed.",
      content: "连接超时",
    });
    expect(next?.streaming).toBe(false);
  });

  it("falls back to null while the message is still streaming", () => {
    expect(
      appendStreamErrorNoticeToFinalizedMessage(
        finalizedMessage({ streaming: true }),
        "Runtime stream failed.",
        "连接超时",
      ),
    ).toBeNull();
  });

  it("falls back to null when there is no rendered content to preserve", () => {
    expect(
      appendStreamErrorNoticeToFinalizedMessage(
        finalizedMessage({ segments: [] }),
        "Runtime stream failed.",
        "连接超时",
      ),
    ).toBeNull();
  });

  it("does not append the same notice twice", () => {
    const first = appendStreamErrorNoticeToFinalizedMessage(
      finalizedMessage(),
      "Runtime stream failed.",
      "连接超时",
    );
    const second = first
      ? appendStreamErrorNoticeToFinalizedMessage(
          first,
          "Runtime stream failed.",
          "连接超时",
        )
      : null;

    expect(second).toBe(first);
  });
});
