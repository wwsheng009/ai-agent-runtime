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
  compatibility_mode: "none",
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
    team_id: "teamrun-1",
    payload: { task_id: "build", summary: "Build started" },
    timestamp: "2026-11-22T12:01:00Z",
  },
  {
    seq: 2,
    type: "task.completed",
    team_id: "teamrun-1",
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
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function render(capabilities: RuntimeTeamProductCapabilities) {
    await act(async () => {
      root.render(
        <RuntimeTeamRunTimeline capabilities={capabilities} run={run} />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
  }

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
        team_id: "teamrun-1",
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