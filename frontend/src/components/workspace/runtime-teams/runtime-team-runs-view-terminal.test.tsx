import { act } from "react";
import { describe, expect, it, vi, afterEach, beforeEach } from "vitest";
import type { RuntimeTeamRun } from "@/types/runtime";
import { MemoryRouter, RuntimeTeamRunsView, SearchParamsProbe, container, root, draftRun, setupRuntimeTeamRunsTest, cleanupRuntimeTeamRunsTest } from "./runtime-team-runs-view.test-support";
const mocks = vi.hoisted(() => ({
  getRuntimeTeamRun: vi.fn(),
  getRuntimeTeamRunBudget: vi.fn(),
  getRuntimeTeamRunPreflight: vi.fn(),
  listRuntimeTeamRunAttempts: vi.fn(),
  listRuntimeTeamRunEvents: vi.fn(),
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
              onOpenLegacyTeam={() => undefined}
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
              onOpenLegacyTeam={() => undefined}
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
            onOpenLegacyTeam={() => undefined}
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
