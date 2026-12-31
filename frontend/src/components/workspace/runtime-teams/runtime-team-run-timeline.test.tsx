import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunEventRecord,
  RuntimeTeamRunEventStreamHandlers,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
  listRuntimeTeamRunEvents: vi.fn(),
  streamRuntimeTeamEvents: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunEvents: mocks.listRuntimeTeamRunEvents,
  streamRuntimeTeamEvents: mocks.streamRuntimeTeamEvents,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, values?: Record<string, unknown>) =>
    values ? `${key} ${Object.values(values).join(" ")}` : key;
  return { useTranslation: () => ({ t }) };
});

import {
  RuntimeTeamRunTimeline,
} from "./runtime-team-run-timeline";
import {
  mergeRuntimeTeamRunEvents,
} from "./use-team-run-timeline";

const run: RuntimeTeamRun = {
  id: "run-events-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Timeline",
  status: "active",
  phase: "running",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "snapshot-checksum",
  version: 3,
  event_seq: 2,
  summary_state: "pending",
  created_at: "2026-11-22T12:00:00Z",
};

const events: RuntimeTeamRunEventRecord[] = [
  {
    seq: 1,
    type: "task.started",
    run_id: "teamrun-1",
    payload: { task_id: "build", summary: "Build started" },
    timestamp: "2026-11-22T12:01:00Z",
  },
  {
    seq: 2,
    type: "task.completed",
    run_id: "teamrun-1",
    payload: { task_id: "build", summary: "Build completed" },
    timestamp: "2026-11-22T12:02:00Z",
  },
];

function eventsResponse(
  incoming: RuntimeTeamRunEventRecord[],
  afterSeq = 0,
): {
  run_id: string;
  events: RuntimeTeamRunEventRecord[];
  count: number;
  after_seq: number;
  next_cursor: number;
} {
  return {
    run_id: run.id,
    events: incoming,
    count: incoming.length,
    after_seq: afterSeq,
    next_cursor: incoming.at(-1)?.seq ?? afterSeq,
  };
}

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

describe("RuntimeTeamRunTimeline", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.listRuntimeTeamRunEvents.mockReset();
    mocks.streamRuntimeTeamEvents.mockReset();
  });

  afterEach(() => {
    act(() => root.unmount());
    vi.useRealTimers();
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function render(capabilities: RuntimeTeamProductCapabilities, selected = run) {
    await act(async () => {
      root.render(
        <RuntimeTeamRunTimeline capabilities={capabilities} run={selected} />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  it("opens the recent window, follows full terminal pages and then waits for manual refresh", async () => {
    vi.useFakeTimers();
    const terminal = { ...run, status: "done", summary_state: "ready", event_seq: 405 };
    const page = Array.from({ length: 200 }, (_, i) => ({ ...events[0], seq: i + 206 }));
    mocks.listRuntimeTeamRunEvents
      .mockResolvedValueOnce(eventsResponse(page, 205))
      .mockResolvedValueOnce(eventsResponse([{
        ...events[1], seq: 406, type: "team.summary",
        payload: { summary: "Recovered evidence", summary_source: "fallback" },
      }], 405))
      .mockResolvedValueOnce(eventsResponse([], 406));
    await render({ run_event_cursor: "supported" }, terminal);
    expect(mocks.listRuntimeTeamRunEvents.mock.calls.map(([, q]) => q.afterSeq)).toEqual([205, 405]);
    expect(container.textContent).toContain("Recovered evidence");
    expect(container.textContent).toContain("runs.summaryFallback");
    expect(container.textContent).toContain("timelineConnection.settled");
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(mocks.listRuntimeTeamRunEvents).toHaveBeenCalledTimes(2);
    await act(async () => container.querySelector("button")!.click());
    expect(mocks.listRuntimeTeamRunEvents.mock.calls[2][1].afterSeq).toBe(406);
  });

  // Rendering 1,000 rows in jsdom can exceed 5s under parallel load. Keep the
  // real page size and fake clock; only this test needs a larger wall budget.
  it("stops after five full terminal pages and continues from the last cursor on demand", { timeout: 15_000 }, async () => {
    vi.useFakeTimers();
    for (let after = 0; after < 1000; after += 200) {
      const page = Array.from({ length: 200 }, (_, index) => ({
        ...events[0],
        seq: after + index + 1,
      }));
      mocks.listRuntimeTeamRunEvents.mockResolvedValueOnce(eventsResponse(page, after));
    }
    mocks.listRuntimeTeamRunEvents.mockResolvedValueOnce(eventsResponse([], 1000));
    await render(
      { run_event_cursor: "supported", event_stream: "supported" },
      { ...run, status: "done", summary_state: "ready" },
    );
    expect(container.querySelector('[role="status"]')?.textContent)
      .toContain("timelineConnection.more");
    const visibility = vi.spyOn(document, "visibilityState", "get");
    try {
      for (const state of ["hidden", "visible"] as const) {
        visibility.mockReturnValue(state);
        await act(async () => {
          document.dispatchEvent(new Event("visibilitychange"));
        });
      }
    } finally {
      visibility.mockRestore();
    }
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(container.querySelector('[role="status"]')?.textContent)
      .toContain("timelineConnection.more");
    expect(mocks.listRuntimeTeamRunEvents).toHaveBeenCalledTimes(5);
    expect(mocks.streamRuntimeTeamEvents).not.toHaveBeenCalled();
    await act(async () => container.querySelector("button")!.click());
    expect(mocks.listRuntimeTeamRunEvents.mock.calls.map(([, q]) => q.afterSeq))
      .toEqual([0, 200, 400, 600, 800, 1000]);
    expect(container.querySelector('[role="status"]')?.textContent)
      .toContain("timelineConnection.settled");
  });

  it.each([
    ["non-advancing", eventsResponse([events[1]], 2)],
    ["unsafe", { ...eventsResponse([], 2), next_cursor: Number.MAX_SAFE_INTEGER + 1 }],
    ["empty jump", { ...eventsResponse([], 2), next_cursor: 3 }],
    ["wrong start", eventsResponse([{ ...events[1], seq: 3 }], 1)],
    ["out of order", eventsResponse([4, 3].map((seq) => ({ ...events[1], seq })), 2)],
  ])("rejects invalid pages (%s) without advancing the terminal cursor", async (_, page) => {
    vi.useFakeTimers();
    mocks.listRuntimeTeamRunEvents
      .mockResolvedValueOnce(page)
      .mockResolvedValueOnce(eventsResponse([], 2));
    await render(
      { run_event_cursor: "supported" },
      { ...run, status: "failed", summary_state: "failed", event_seq: 202 },
    );
    expect(container.querySelector('[role="alert"]')?.textContent).toContain("timelineError");
    expect(container.textContent).not.toContain("Build completed");
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(mocks.listRuntimeTeamRunEvents).toHaveBeenCalledTimes(1);
    await act(async () => container.querySelector("button")!.click());
    expect(mocks.listRuntimeTeamRunEvents.mock.calls[1][1].afterSeq).toBe(2);
    expect(container.querySelector('[role="alert"]')).toBeNull();
    expect(container.textContent).toContain("timelineConnection.settled");
  });

  it("closes the live stream on completion and catches up when a pending summary settles", async () => {
    const capabilities = { run_event_cursor: "supported", event_stream: "supported" };
    mocks.listRuntimeTeamRunEvents
      .mockResolvedValueOnce(eventsResponse(events))
      .mockResolvedValueOnce(eventsResponse([], 2))
      .mockResolvedValueOnce(eventsResponse([{ ...events[1], seq: 3, type: "team.summary" }], 2));
    mocks.streamRuntimeTeamEvents.mockImplementation(
      (_, handlers) => new Promise<void>((resolve) =>
        handlers.signal.addEventListener("abort", () => resolve())),
    );
    await render(capabilities);
    const signal = mocks.streamRuntimeTeamEvents.mock.calls[0][1].signal;
    const terminal = { ...run, status: "canceled" };
    await render(capabilities, terminal);
    expect(signal.aborted).toBe(true);
    await render(capabilities, { ...terminal, summary_state: "ready" });
    expect(mocks.streamRuntimeTeamEvents).toHaveBeenCalledTimes(1);
    expect(mocks.listRuntimeTeamRunEvents.mock.calls.map(([, q]) => q.afterSeq)).toEqual([0, 2, 2]);
    expect(container.textContent).toContain("team / summary");
  });

  it("deduplicates events by sequence and keeps chronological order", () => {
    const merged = mergeRuntimeTeamRunEvents(
      [events[1]],
      [events[0], { ...events[1], payload: { summary: "newer" } }],
    );

    expect(merged.map((event) => event.seq)).toEqual([1, 2]);
    expect(merged[1]?.payload).toEqual({ summary: "newer" });
  });

  it("does not request events when run_event_cursor is unsupported", async () => {
    await render({ event_stream: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.timelineUnsupported",
    );
    expect(mocks.listRuntimeTeamRunEvents).not.toHaveBeenCalled();
    expect(mocks.streamRuntimeTeamEvents).not.toHaveBeenCalled();
  });

  it("loads recent events by cursor and renders only safe summaries", async () => {
    mocks.listRuntimeTeamRunEvents.mockResolvedValueOnce(eventsResponse(events));
    await render({ run_event_cursor: "supported", event_stream: "unsupported" });

    expect(mocks.listRuntimeTeamRunEvents).toHaveBeenCalledWith(run.id, {
      afterSeq: 0,
      limit: 200,
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain("task / started");
    expect(container.textContent).toContain("Build completed");
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.timelineConnection.polling",
    );
    expect(mocks.streamRuntimeTeamEvents).not.toHaveBeenCalled();
  });

  it("appends streamed events after the initial cursor", async () => {
    let streamHandlers: RuntimeTeamRunEventStreamHandlers | null = null;
    mocks.listRuntimeTeamRunEvents.mockResolvedValueOnce(eventsResponse([]));
    mocks.streamRuntimeTeamEvents.mockImplementation(
      (
        _runId: string,
        handlers: RuntimeTeamRunEventStreamHandlers,
      ) =>
        new Promise<void>((resolve) => {
          streamHandlers = handlers;
          handlers.onOpen?.();
          handlers.signal?.addEventListener("abort", () => resolve());
        }),
    );
    await render({ run_event_cursor: "supported", event_stream: "supported" });

    expect(mocks.streamRuntimeTeamEvents).toHaveBeenCalledWith(run.id, {
      after: 0,
      idleTimeoutMs: expect.any(Number),
      signal: expect.any(AbortSignal),
      onClose: expect.any(Function),
      onEvent: expect.any(Function),
      onOpen: expect.any(Function),
    });

    await act(async () => {
      streamHandlers?.onEvent?.({
        seq: 7,
        type: "gate.approved",
        run_id: "teamrun-1",
        payload: { gate_key: "review" },
        timestamp: "2026-11-22T12:03:00Z",
      });
      await Promise.resolve();
    });

    expect(container.textContent).toContain("gate / approved");
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.timelineConnection.streaming",
    );
  });

  it("falls back to polling when the event stream fails", async () => {
    mocks.listRuntimeTeamRunEvents.mockResolvedValueOnce(eventsResponse([]));
    mocks.streamRuntimeTeamEvents.mockRejectedValueOnce(
      new Error("stream unavailable"),
    );
    await render({ run_event_cursor: "supported", event_stream: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.timelineError stream unavailable",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.timelineConnection.polling",
    );
  });
});
