import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  cancelRuntimeTeamRun,
  getRuntimeTeamRunBudget,
  listRuntimeTeamRunAttempts,
  listRuntimeTeamRunEvents,
  listRuntimeTeamRunGates,
  pauseRuntimeTeamRun,
  replanRuntimeTeamRun,
  resumeRuntimeTeamRun,
  retryRuntimeTeamRun,
  runtimeTeamRunEventStreamUrl,
  streamRuntimeTeamEvents,
} from "@/api/runtime/teams";

describe("Team Run lifecycle Runtime API", () => {
  const originalFetch = globalThis.fetch;
  let calls: Array<{ url: string; init?: RequestInit }> = [];

  beforeEach(() => {
    calls = [];
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(
          JSON.stringify({
            run: { id: "run/one", version: 2 },
            operation: { id: "op-1", kind: "pause", status: "completed" },
            attempts: [],
            events: [],
          }),
          {
            status: 200,
            headers: { "Content-Type": "application/json" },
          },
        );
      },
    ) as typeof fetch;
  });

  afterEach(() => {
    globalThis.fetch = originalFetch;
  });

  it("sends pause, resume, and cancel with CAS and idempotency", async () => {
    await pauseRuntimeTeamRun(
      "run/one",
      { expected_version: 2, reason: "maintenance" },
      { idempotencyKey: " pause-1 " },
    );
    await resumeRuntimeTeamRun(
      "run/one",
      { expected_version: 3 },
      { idempotencyKey: "resume-1" },
    );
    await cancelRuntimeTeamRun(
      "run/one",
      { expected_version: 4, reason: "cancel" },
      { idempotencyKey: "cancel-1" },
    );

    expect(calls.map((call) => call.init?.method)).toEqual([
      "POST",
      "POST",
      "POST",
    ]);
    expect(calls[0].url).toContain("/api/runtime/team-runs/run%2Fone/pause");
    expect(calls[0].init?.headers).toMatchObject({
      "Idempotency-Key": "pause-1",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      expected_version: 2,
      reason: "maintenance",
    });
  });

  it("creates retry and replan attempts", async () => {
    await retryRuntimeTeamRun(
      "run/one",
      { expected_version: 5, reason: "transient" },
      { idempotencyKey: "retry-1" },
    );
    await replanRuntimeTeamRun(
      "run/one",
      { expected_version: 5, goal: "New goal" },
      { idempotencyKey: "replan-1" },
    );
    expect(calls[0].url).toContain("/api/runtime/team-runs/run%2Fone/retry");
    expect(calls[1].url).toContain("/api/runtime/team-runs/run%2Fone/replan");
    expect(JSON.parse(String(calls[1].init?.body))).toEqual({
      expected_version: 5,
      goal: "New goal",
    });
  });

  it("reads attempts and event cursors", async () => {
    await listRuntimeTeamRunAttempts("run/one");
    await listRuntimeTeamRunEvents("run/one", {
      afterSeq: 12,
      eventType: "task.completed",
      limit: 50,
    });
    expect(calls[0].url).toContain("/api/runtime/team-runs/run%2Fone/attempts");
    expect(calls[1].url).toContain(
      "/api/runtime/team-runs/run%2Fone/events?after_seq=12&event_type=task.completed&limit=50",
    );
  });

  it("reads durable review gate state", async () => {
    await listRuntimeTeamRunGates("run/one");
    expect(calls[0].url).toContain("/api/runtime/team-runs/run%2Fone/gates");
    expect(calls[0].init?.method).toBeUndefined();
  });

  it("reads frozen budget state", async () => {
    await getRuntimeTeamRunBudget("run/one");
    expect(calls[0].url).toContain("/api/runtime/team-runs/run%2Fone/budget");
    expect(calls[0].init?.method).toBeUndefined();
  });

  it("builds the SSE URL and refuses empty idempotency keys", async () => {
    expect(runtimeTeamRunEventStreamUrl("run/one", 9)).toContain(
      "/api/runtime/team-runs/run%2Fone/events/stream?after_seq=9",
    );
    await expect(
      pauseRuntimeTeamRun(
        "run/one",
        { expected_version: 2 },
        { idempotencyKey: " " },
      ),
    ).rejects.toThrow("idempotencyKey is required");
  });

  it("streams parsed event records with the requested cursor", async () => {
    const encoder = new TextEncoder();
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(
                encoder.encode(
                  [
                    ": keepalive",
                    "",
                    "id: 7",
                    "event: task.completed",
                    `data: ${JSON.stringify({
                      seq: 7,
                      type: "task.completed",
                      run_id: "teamrun-1",
                      payload: { task_id: "build" },
                      timestamp: "2026-11-22T12:02:00Z",
                    })}`,
                    "",
                    "data: {\"seq\":\"invalid\"}",
                    "",
                    `data: ${JSON.stringify({
                      seq: 8,
                      type: "task.completed",
                      team_id: "legacy-team-1",
                      timestamp: "2026-11-22T12:03:00Z",
                    })}`,
                    "",
                  ].join("\n"),
                ),
              );
              controller.close();
            },
          }),
          {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          },
        );
      },
    ) as typeof fetch;
    const onClose = vi.fn();
    const onEvent = vi.fn();
    const onOpen = vi.fn();

    await streamRuntimeTeamEvents("run/one", {
      after: 6,
      idleTimeoutMs: 5_000,
      onClose,
      onEvent,
      onOpen,
    });

    expect(calls[0]?.url).toContain(
      "/api/runtime/team-runs/run%2Fone/events/stream?after_seq=6",
    );
    expect(onOpen).toHaveBeenCalledTimes(1);
    expect(onEvent).toHaveBeenCalledTimes(1);
    expect(onEvent).toHaveBeenCalledWith({
      seq: 7,
      type: "task.completed",
      run_id: "teamrun-1",
      payload: { task_id: "build" },
      timestamp: "2026-11-22T12:02:00Z",
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
