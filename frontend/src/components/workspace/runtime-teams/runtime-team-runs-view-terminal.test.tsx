import { act } from "react";
import { describe, expect, it, vi, afterEach, beforeEach } from "vitest";
import type { RuntimeTeamRun } from "@/types/runtime";
import { MemoryRouter, RuntimeTeamRunsView, SearchParamsProbe, container, root, draftRun, render, setupRuntimeTeamRunsTest, cleanupRuntimeTeamRunsTest } from "./runtime-team-runs-view.test-support";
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

async function hideAndRestore() {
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
}

describe("RuntimeTeamRunsView", () => {
  const finished = {
    ...draftRun, status: "done", phase: "terminal", summary_state: "ready", event_seq: 3,
  };
  async function refresh() {
    const button = Array.from(container.querySelectorAll("button")).find(
      (item) => item.textContent === "panels.teamsPanels.runs.refresh",
    );
    expect(button).toBeDefined();
    await act(async () => button!.click());
  }

  it("shows current detail, labels a failed fallback and clears it on a diagnostic without changing Run version", async () => {
    const failed = { ...finished, summary_state: "failed" };
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({
        run: finished, latest_summary: "Current <b>evidence</b>", latest_summary_seq: 201,
      })
      .mockResolvedValueOnce({
        run: failed, latest_summary: "partial results", latest_summary_seq: 210, latest_summary_fallback: true,
      })
      .mockResolvedValueOnce({ run: failed });
    await render("unsupported", "unsupported", "/workspace?team_view=runs", "unsupported", finished);
    expect(container.textContent).toContain("Current <b>evidence</b>");
    expect(container.textContent).not.toContain("runs.summaryFallback");
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
    await refresh();
    expect(container.textContent).not.toContain("Current <b>");
    expect(container.textContent).toContain("runs.summaryFailed");
    expect(container.textContent).toContain("runs.summaryFallback");
    expect(container.textContent).toContain("partial results");
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
    await refresh();
    expect(container.textContent).toContain("runs.summaryFailed");
    expect(container.textContent).not.toContain("partial results");
    expect(container.textContent).not.toContain("runs.summaryFallback");
  });

  it("reuses a linked Run detail and does not display a late body for an explicit cancellation", async () => {
    const linked = { ...finished, id: "outside-list" };
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({ run: linked, latest_summary: "linked evidence", latest_summary_seq: 4 })
      .mockResolvedValueOnce({
        run: { ...linked, status: "canceled", summary_state: "not_applicable" },
        latest_summary: "ignore late evidence", latest_summary_seq: 5,
      });
    await render("unsupported", "unsupported", `/workspace?team_view=runs&team_run_id=${linked.id}`);
    expect(container.textContent).toContain("linked evidence");
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
    await refresh();
    expect(container.textContent).toContain("runs.summaryNotApplicable");
    expect(container.textContent).not.toContain("linked evidence");
    expect(container.textContent).not.toContain("ignore late evidence");
    await hideAndRestore();
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
  });

  it("discards the previous Run's late detail and does not re-fetch settled detail on focus", async () => {
    const second = { ...finished, id: "other-run" };
    let finishFirst!: () => void;
    mocks.getRuntimeTeamRun
      .mockImplementationOnce(() => new Promise((resolve) => {
        finishFirst = () => resolve({ run: finished, latest_summary: "late evidence" });
      }))
      .mockResolvedValueOnce({ run: second, latest_summary: "selected evidence" });
    const updated = vi.fn();
    await act(async () => {
      root.render(
        <MemoryRouter initialEntries={[`/workspace?team_view=runs&team_run_id=${finished.id}`]}>
          <RuntimeTeamRunsView
            capabilities={{}}
            error={null}
            isLoading={false}
            onRetry={() => undefined}
            onRunUpdated={updated}
            runs={[finished, second]}
          />
        </MemoryRouter>,
      );
    });
    const firstSignal = mocks.getRuntimeTeamRun.mock.calls[0][1].signal;
    const otherButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent?.includes(second.id),
    );
    await act(async () => otherButton!.click());
    expect(firstSignal.aborted).toBe(true);
    await act(async () => finishFirst());
    await hideAndRestore();
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
    expect(updated).toHaveBeenCalledExactlyOnceWith(second);
    expect(container.textContent).toContain("selected evidence");
    expect(container.textContent).not.toContain("late evidence");
  });

  it("bounds terminal summary polling without changing the pending state", async () => {
    vi.useFakeTimers();
    const terminalPendingRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-terminal-pending",
      status: "done",
      phase: "terminal",
      summary_state: "pending",
    };
    mocks.getRuntimeTeamRun.mockResolvedValue({
      run: terminalPendingRun,
    });

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${terminalPendingRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[terminalPendingRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      for (let observation = 1; observation < 8; observation += 1) {
        await act(async () => {
          vi.advanceTimersByTime(5_000);
          await Promise.resolve();
          await Promise.resolve();
        });
      }
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);
      expect(container.textContent).toContain(
        "panels.teamsPanels.runs.summaryStates.pending",
      );

      await act(async () => {
        vi.advanceTimersByTime(30_000);
        await Promise.resolve();
      });
      await hideAndRestore();
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);

      const refreshButton = Array.from(
        container.querySelectorAll("button"),
      ).find(
        (button) => button.textContent === "panels.teamsPanels.runs.refresh",
      );
      expect(refreshButton).toBeDefined();
      await act(async () => {
        refreshButton?.dispatchEvent(
          new MouseEvent("click", { bubbles: true }),
        );
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(9);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not reset terminal summary observation after a transient read failure", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-terminal-after-progress",
      status: "active",
      phase: "running",
    };
    const terminalPendingRun: RuntimeTeamRun = {
      ...activeRun,
      status: "done",
      phase: "terminal",
      event_seq: activeRun.event_seq + 1,
      version: activeRun.version + 1,
      summary_state: "pending",
    };
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({ run: terminalPendingRun })
      .mockRejectedValue(new Error("summary service temporarily unavailable"));

    const flushObservation = async (milliseconds: number) => {
      await act(async () => {
        vi.advanceTimersByTime(milliseconds);
        await Promise.resolve();
        await Promise.resolve();
      });
    };

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${activeRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      await flushObservation(5_000);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);

      for (const delay of [1_000, 2_000, 4_000, 8_000, 8_000, 8_000]) {
        await flushObservation(delay);
      }
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);

      await flushObservation(30_000);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);
      expect(container.textContent).toContain(
        "panels.teamsPanels.runs.summaryStates.pending",
      );
    } finally {
      vi.useRealTimers();
    }
  });

  it("writes the selected Run ID to the URL", async () => {
    const secondRun = {
      ...draftRun,
      id: "run-draft-2",
      goal: "Second Run",
    };
    await act(async () => {
      root.render(
        <MemoryRouter initialEntries={["/workspace?team_view=runs"]}>
          <RuntimeTeamRunsView
            capabilities={{
              run_start: "unsupported",
              run_preflight: "unsupported",
            }}
            error={null}
            isLoading={false}
            onRetry={() => undefined}
            onRunUpdated={() => undefined}
            runs={[draftRun, secondRun]}
          />
          <SearchParamsProbe />
        </MemoryRouter>,
      );
    });

    const secondRunButton = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent?.includes(secondRun.id));
    expect(secondRunButton).toBeDefined();
    await act(async () => {
      secondRunButton?.dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });

    expect(
      container.querySelector('[data-testid="team-run-search"]')?.textContent,
    ).toContain(`team_run_id=${secondRun.id}`);
  });
});
