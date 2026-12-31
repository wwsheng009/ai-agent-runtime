import { describe, expect, it } from "vitest";

import type { ChatMessage } from "@/data/mock";
import type { SessionHistoryMessage } from "@/types/runtime";
import { applySessionHistoryToThread, buildTurnJsonArtifact } from "./history-artifacts";
import { upsertArtifact } from "./shared";
import { createThread } from "./test-fixtures";

function row(role: string, id: string, turn?: string): SessionHistoryMessage {
  return {
    role,
    content: role === "user" ? "pwd" : id,
    metadata: { message_id: id, turn_id: turn },
  };
}

function interrupted(turn: string): ChatMessage {
  return {
    id: `error-${turn}`, role: "assistant", author: "Runtime error", label: "error",
    runtimeTurnId: turn, interrupted: true, interruptionSource: "server",
    segments: [{ type: "text", content: "Runtime stream failed." }],
  };
}

function sync(messages: ChatMessage[], history: SessionHistoryMessage[]) {
  return applySessionHistoryToThread(
    { ...createThread(), messages },
    { session_id: "session-1", count: history.length, history },
  ).messages;
}

describe("history timeline order", () => {
  const system = row("system", "sys");
  const retry = [row("user", "question", "B"), row("assistant", "answer", "B")];

  it("keeps consecutive local failures before a retry whose draft ids are replaced", () => {
    const local = [
      interrupted("X"), interrupted("A"),
      { ...sync([], retry)[0], id: "draft", runtimeTurnId: undefined },
      { ...sync([], retry)[1], id: "live" },
    ];
    const history = [system, ...retry];
    const merged = sync(local, history);
    expect(merged.map((m) => m.id)).toEqual(["sys", "error-X", "error-A", "question", "answer"]);
    expect(sync(merged, history)).toEqual(merged);
  });

  it("keeps the error next to its saved prompt even when a later turn is only in history", () => {
    const first = row("user", "first", "A");
    const local = [...sync([], [system, first]), interrupted("A")];
    const history = [system, first, ...retry];
    const merged = sync(local, history);
    expect(merged.map((m) => m.id)).toEqual(["sys", "first", "error-A", "question", "answer"]);
    // 两次提问正文相同，下一次同步不能按 UUID 字典序把不同回合的提问互换。
    expect(sync(merged, history)).toEqual(merged);
  });

  it("does not repeat a local failure already in the resident prefix of a tail page", () => {
    const local = [...sync([], [system]), interrupted("A"), ...sync([], retry)];
    expect(sync(local, retry)).toEqual(local);
  });

  it("matches the retry draft rather than an identical prompt from an earlier page", () => {
    const previous = [...sync([], [system, row("user", "first", "A")]), interrupted("A")];
    const [question, answer] = sync([], retry);
    const local = [
      ...previous,
      { ...question, id: "draft", runtimeTurnId: undefined },
      { ...answer, id: "live" },
    ];
    const merged = sync(local, retry);
    expect(merged.map((m) => m.id)).toEqual(["sys", "first", "error-A", "question", "answer"]);
    expect(merged[3].runtimeTurnId).toBe("B");
    expect(sync(merged, retry)).toEqual(merged);
  });

  it("repairs a displaced error using submission order without moving a newer failure", () => {
    const history = [system, ...retry];
    const page = { session_id: "session-1", count: history.length, history };
    const thread = createThread();
    thread.messages = [...sync([], history), interrupted("Z"), interrupted("A")];
    for (const turn of ["Z", "B", "A"]) {
      const request = buildTurnJsonArtifact(turn, "agent-chat-request", "request", {});
      thread.artifacts = upsertArtifact(thread.artifacts, request);
    }
    const merged = applySessionHistoryToThread(thread, page);
    expect(merged.messages.map((m) => m.id)).toEqual([
      "sys", "error-Z", "question", "answer", "error-A",
    ]);
    expect(applySessionHistoryToThread(merged, page).messages).toEqual(merged.messages);
  });

  it("does not split the next question and answer when only its assistant matches locally", () => {
    const local = [interrupted("A"), { ...sync([], retry)[1], id: "live" }];
    expect(sync(local, [system, ...retry]).map((m) => m.id)).toEqual([
      "sys", "error-A", "question", "answer",
    ]);
  });

  it("leaves an unmatched active turn at the tail", () => {
    const active = { ...interrupted("C"), interrupted: false, streaming: true };
    const local = [...sync([], retry), active];
    expect(sync(local, retry)).toEqual(local);
  });
});
