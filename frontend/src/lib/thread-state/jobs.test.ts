import { describe, expect, it } from "vitest";

import type { SessionHistoryMessage, SessionRuntimeEvent } from "@/types/runtime";
import { apply, createLiveThread, toolFrame, toolSegments } from "./chat-sse-bridge.test-fixtures";
import { applySessionHistoryToThread, prependSessionHistoryToThread } from "./history-artifacts";
import { createThread } from "./test-fixtures";

const jobId = "job_real";
const promoted = { job_id: jobId, job_status: "running", promoted: true };
const start = toolFrame("chat.sse.tool_end", { metadata: promoted, content: "first bytes" });
const finished: SessionRuntimeEvent = {
  type: "job_finished", timestamp: "2026-12-30T00:00:00Z",
  payload: { job_id: jobId, status: "completed", exit_code: 7 },
};

const question: SessionHistoryMessage = { role: "user", content: "run" };
const receipt: SessionHistoryMessage = {
  role: "tool", tool_call_id: "start", content: "started",
  metadata: { tool_name: "job_start", job_id: jobId, job_alias: "job_ref_1", status: "pending" },
};
const notice: SessionHistoryMessage = {
  role: "developer", content: "internal state",
  metadata: { instruction_source: "background_job", job_id: jobId, job_status: "completed" },
};
function page(...history: SessionHistoryMessage[]) {
  return { session_id: "session-1", count: history.length, history };
}

const empty = { ...createThread(), messages: [] };

describe("background job projection", () => {
  it.each([true, false])("joins terminal events to promoted shell, terminal first: %s", (early) => {
    const thread = createLiveThread([]);
    const events = early ? [finished, start] : [start, finished];
    const next = [...events, start, finished, { ...finished, type: "job_started", payload: promoted }]
      .reduce(apply, thread);
    expect(next.messages).toHaveLength(2);
    expect(toolSegments(next)).toMatchObject([{
      name: "shell", status: "error", resultSummary: "first bytes",
      job: { id: jobId, status: "completed", exitCode: 7 },
    }]);
    expect(next.pendingJobUpdates ?? []).toHaveLength(0);
    expect(toolSegments(thread)).toHaveLength(0);
  });

  it("never binds ordinary shell or parses stdout as a job event", () => {
    const sync = apply(createLiveThread([]), toolFrame("chat.sse.tool_end", {
      metadata: { ...promoted, promoted: false },
    }));
    expect(toolSegments(apply(sync, finished))[0].job).toBeUndefined();
    const active = apply(createLiveThread([]), start);
    expect(apply(active, { ...finished, type: "job_output" }).messages).toBe(active.messages);
  });

  it("replays state across history pages without turning it into a conversation boundary", () => {
    const late = applySessionHistoryToThread(empty, page(notice));
    const restored = prependSessionHistoryToThread(late, page(question, receipt));
    const refreshed = applySessionHistoryToThread(restored, page(notice));
    expect(refreshed.messages.map((message) => message.role)).toEqual(["user", "assistant"]);
    expect(toolSegments(refreshed)).toMatchObject([{
      name: "job_start", status: "finished", job: { id: jobId, status: "completed" },
    }]);
  });

  it("keeps the output call separate and merges its exit code with the original job", () => {
    const history = page(question, receipt, notice, {
      role: "tool", tool_call_id: "read", content: "output",
      metadata: {
        tool_name: "job_output", job_id: jobId, job_output_id: jobId,
        status: "completed", job_exit_code: 3,
      },
    });
    const first = applySessionHistoryToThread(empty, history);
    const second = applySessionHistoryToThread(first, history);
    expect(second.messages).toEqual(first.messages);
    expect(second.messages).toHaveLength(2);
    expect(toolSegments(second)).toMatchObject([
      { name: "job_start", status: "error", job: { id: jobId, exitCode: 3 } },
      { name: "job_output", status: "finished", resultSummary: "output" },
    ]);
  });

  it("updates both starts of a reused interactive session but keeps its input receipt separate", () => {
    const history = page(question, receipt, { ...receipt, tool_call_id: "reused" }, {
      role: "tool", tool_call_id: "input", content: "last output",
      metadata: {
        tool_name: "job_input", job_id: jobId, job_input_id: jobId,
        status: "completed", job_exit_code: 7,
      },
    });
    const next = applySessionHistoryToThread(empty, history);
    const startRow = { name: "job_start", status: "error", job: { id: jobId, exitCode: 7 } };
    expect(toolSegments(next)).toMatchObject([
      startRow, startRow, { name: "job_input", status: "finished", resultSummary: "last output" },
    ]);
    expect(applySessionHistoryToThread(next, history).messages).toEqual(next.messages);
  });

  it("keeps the precise job outcome when replaying a coarse mailbox status first", () => {
    const next = applySessionHistoryToThread(empty, page(question, receipt, {
      ...notice, metadata: { ...notice.metadata, job_status: "canceled" },
    }, {
      role: "tool", tool_call_id: "read", content: "process interrupted",
      metadata: { tool_name: "job_output", job_id: jobId, job_output_id: jobId, status: "interrupted" },
    }));
    expect(toolSegments(next)[0].job?.status).toBe("interrupted");
  });

  it("hides legacy mailbox metadata but preserves identical user-entered text", () => {
    const content = '<system-reminder kind="child_mailbox">[Child mailbox]</system-reminder>';
    const legacy = {
      role: "user", content,
      metadata: { system_reminder: true, system_reminder_kind: "child_mailbox", mailbox_seq: "1" },
    };
    const history = page({ role: "user", content }, receipt, legacy, { role: "assistant", content: "end" });
    const first = applySessionHistoryToThread(empty, history);
    expect(first.messages.map((message) => message.role)).toEqual(["user", "assistant"]);
    expect(first.messages[0].segments[0]).toMatchObject({ content });
    expect(applySessionHistoryToThread(first, page(legacy)).messages).toEqual(first.messages);
  });
});
