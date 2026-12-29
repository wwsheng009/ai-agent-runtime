import { describe, expect, it, vi } from "vitest";

import { createThread } from "@/lib/thread-state/test-fixtures";
import { applySessionHistoryToThread } from "@/lib/workspace-thread-state";
import type { SessionHistoryMessage } from "@/types/runtime";

import { createStreamingWriters } from "./streaming-writers";
import { createTurnRuntimeState } from "./turn-state";

function disconnect(prefix: string, source: "transport" | "server" = "transport") {
  let thread = createThread();
  const message = thread.messages[0];
  message.streaming = true;
  message.runtimeTurnId = "turn-1";
  const turnState = createTurnRuntimeState(thread);
  turnState.streamedText = prefix;
  turnState.receivedErrorEvent = source === "server";
  createStreamingWriters({
    assistantMessageId: message.id,
    attachTurnArtifact: vi.fn(),
    frameScheduler: { cancel: vi.fn() },
    phaseRef: { current: null },
    setPhase: vi.fn(),
    turnId: "turn-1",
    turnState,
    updateCurrentThread: (update) => { thread = update(thread); },
  }).updateStreamingError(source === "server" ? "Server interrupted the turn" : "Network connection lost");
  return thread;
}

function history(content: string, extra: Partial<SessionHistoryMessage> = {}) {
  return {
    session_id: "session-1",
    count: 1,
    history: [{
      role: "assistant", content,
      metadata: { turn_id: "turn-1", message_id: "persisted" },
      ...extra,
    }],
  };
}

describe("reconcile interrupted chat with persisted history", () => {
  it.each(["", "partial", "partial answer"])("replaces the transport failure after %j", (prefix) => {
    const thread = disconnect(prefix);
    expect(thread.messages[0].interrupted).toBe(true);
    expect(thread.messages[0].interruptionSource).toBe("transport");
    const warning = { type: "callout", tone: "warning", title: "Tool", content: "Check input" } as const;
    thread.messages[0].segments.push(warning);
    const response = history("partial answer");
    const recovered = applySessionHistoryToThread(thread, response);
    expect(recovered.messages).toHaveLength(1);
    const [message] = recovered.messages;
    expect(message.interrupted).toBeFalsy();
    expect(message.interruptionSource).toBeUndefined();
    expect(message).toMatchObject({
      id: "persisted", streaming: false, label: "assistant", author: "Runtime assistant",
    });
    expect(message.segments.filter((s) => s.type === "callout")).toEqual([warning]);
    expect(message.segments.filter((s) => s.type === "text")).toEqual([
      { type: "text", content: "partial answer" },
    ]);
    expect(applySessionHistoryToThread(recovered, response).messages).toEqual(recovered.messages);
  });

  it("keeps a server interruption when history contains the same partial answer", () => {
    const thread = disconnect("partial", "server");
    const snapshot = history("partial");
    const synced = applySessionHistoryToThread(thread, snapshot);
    const repeated = applySessionHistoryToThread(synced, snapshot);
    expect(repeated.messages).toHaveLength(1);
    const [message] = repeated.messages;
    expect(message).toMatchObject({
      id: "persisted", interrupted: true, interruptionSource: "server", label: "error",
    });
    expect(message.segments.filter((s) => s.type === "callout")).toEqual([
      expect.objectContaining({ content: "Server interrupted the turn" }),
    ]);
    expect(message.segments.filter((s) => s.type === "text")).toEqual([
      { type: "text", content: "partial" },
    ]);
  });

  it("keeps the partial answer when only a tool receipt was saved", () => {
    const thread = disconnect("partial");
    const response = history("ok", { role: "tool", tool_call_id: "call-1" });
    const [message] = applySessionHistoryToThread(thread, response).messages;
    expect(message.interrupted).toBe(true);
    expect(message.segments).toContainEqual({ type: "text", content: "partial" });
    expect(message.segments.some((s) => s.type === "callout")).toBe(true);
  });

  it("keeps a partial answer when the last assistant row only introduced a tool", () => {
    const thread = disconnect("the partial reply");
    const response = history("I will check", { tool_calls: [{ id: "call-1", name: "read_file" }] });
    const [message] = applySessionHistoryToThread(thread, response).messages;
    expect(message.interrupted).toBe(true);
    expect(message.segments).toContainEqual({ type: "text", content: "the partial reply" });
  });

  it("does not absorb the same text from an interrupted later turn", () => {
    const thread = disconnect("same");
    const response = history("same", { metadata: { turn_id: "old", message_id: "old-answer" } });
    const messages = applySessionHistoryToThread(thread, response).messages;
    expect(messages.map((m) => m.id)).toEqual(["old-answer", "assistant-existing"]);
    expect(messages[0].interrupted).toBeFalsy();
    expect(messages[1].interrupted).toBe(true);
  });

  it("does not clear an explicit stop when the same partial text was saved", () => {
    const thread = createThread();
    Object.assign(thread.messages[0], {
      runtimeTurnId: "turn-1", streaming: false, interrupted: true, label: "stopped",
      interruptionSource: "user",
    });
    const [message] = applySessionHistoryToThread(thread, history("Merged answer")).messages;
    expect(message.interrupted).toBe(true);
    expect(message.label).toBe("stopped");
    expect(message.interruptionSource).toBe("user");
  });
});
