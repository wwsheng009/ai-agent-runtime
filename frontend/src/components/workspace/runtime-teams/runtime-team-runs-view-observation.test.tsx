import { act } from "react";
import { describe, expect, it, afterEach, beforeEach, vi } from "vitest";
import type { RuntimeTeamRun } from "@/types/runtime";
import { container, draftRun, render, setupRuntimeTeamRunsTest, cleanupRuntimeTeamRunsTest } from "./runtime-team-runs-view.test-support";
const mocks = vi.hoisted(() => ({
  getRuntimeTeamRun: vi.fn(),
  getRuntimeTeamRunBudget: vi.fn(),
  getRuntimeTeamRunPreflight: vi.fn(),
  listRuntimeTeamRunAttempts: vi.fn(),
  listRuntimeTeamRunEvents: vi.fn(),
  listRuntimeTeamRunTasks: vi.fn(),
  listRuntimeTeamRunTeammates: vi.fn(),
  listRuntimeTeamRunGates: vi.fn(),
  previewRuntimeTeamPrompt: vi.fn(),
  startRuntimeTeamRun: vi.fn(),
  streamRuntimeTeamEvents: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  ...mocks,
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values ? `${key} ${Object.values(values).join(" ")}` : key,
  }),
}));

beforeEach(() => setupRuntimeTeamRunsTest(mocks));
afterEach(cleanupRuntimeTeamRunsTest);


describe("RuntimeTeamRunsView", () => {
  it("wires capability-gated gate, attempt, and event panels into the Run monitor", async () => {
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-observe-1",
      status: "active",
      phase: "running",
      version: 9,
      event_seq: 4,
    };
    mocks.listRuntimeTeamRunGates.mockResolvedValueOnce({
      run_id: activeRun.id,
      gates: [
        {
          id: "gate-observe-1",
          run_id: activeRun.id,
          gate_key: "implementation-review",
          phase_key: "build",
          condition: "approved",
          on_fail: "fix_and_review",
          reviewer_member_key: "reviewer",
          review_task_id: "review.build",
          status: "waiting_review",
          fix_cycle: 1,
          max_fix_cycles: 2,
          findings: [],
          version: 2,
          created_at: "2026-11-22T12:01:00Z",
          updated_at: "2026-11-22T12:02:00Z",
        },
      ],
      count: 1,
    });
    mocks.listRuntimeTeamRunAttempts.mockResolvedValueOnce({
      run_id: activeRun.id,
      attempts: [
        {
          run_id: activeRun.id,
          attempt_number: 1,
          status: "active",
          phase: "running",
          created_at: activeRun.created_at,
        },
      ],
      count: 1,
    });
    mocks.listRuntimeTeamRunEvents.mockResolvedValueOnce({
      run_id: activeRun.id,
      events: [
        {
          seq: 4,
          type: "task.completed",
          team_id: "teamrun-observe-1",
          payload: { task_id: "build", summary: "Build complete" },
          timestamp: "2026-11-22T12:02:00Z",
        },
      ],
      count: 1,
      after_seq: 0,
      next_cursor: 4,
    });
    mocks.getRuntimeTeamRunBudget.mockResolvedValueOnce({
      run_id: activeRun.id,
      budget: {
        run_id: activeRun.id,
        active: true,
        configured: true,
        limits: {
          token_budget: 1000,
          tool_call_budget: 20,
          wall_time_seconds: 120,
        },
        used: { tokens: 200, tool_calls: 4, elapsed_ms: 30_000 },
        remaining: { tokens: 800, tool_calls: 16, wall_time_ms: 90_000 },
        exhausted: false,
        updated_at: "2026-11-22T12:02:00Z",
      },
    });
    await render(
      "unsupported",
      "unsupported",
      "/workspace?team_view=runs",
      "unsupported",
      activeRun,
      {
        gate_read: "supported",
        gate_runtime: "supported",
        bounded_fix_cycle: "supported",
        attempt_lineage: "supported",
        run_event_cursor: "supported",
        event_stream: "unsupported",
        budget_hard_stop: "supported",
      },
    );
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.listRuntimeTeamRunGates).toHaveBeenCalledWith(activeRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(mocks.listRuntimeTeamRunAttempts).toHaveBeenCalledTimes(1);
    expect(mocks.listRuntimeTeamRunEvents).toHaveBeenCalledTimes(1);
    expect(container.querySelectorAll("#team-run-timeline-title")).toHaveLength(1);
    expect(mocks.listRuntimeTeamRunAttempts).toHaveBeenCalledWith(
      activeRun.id,
      { signal: expect.any(AbortSignal) },
    );
    expect(mocks.listRuntimeTeamRunEvents).toHaveBeenCalledWith(activeRun.id, {
      afterSeq: 0,
      limit: 200,
      signal: expect.any(AbortSignal),
    });
    expect(mocks.getRuntimeTeamRunBudget).toHaveBeenCalledWith(activeRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain("implementation-review");
    expect(container.textContent).toContain("panels.teamsPanels.runs.attemptNumber 1");
    expect(container.textContent).toContain("task / completed");
    expect(container.textContent).toContain("Build complete");
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetHealthy",
    );
  });
});
