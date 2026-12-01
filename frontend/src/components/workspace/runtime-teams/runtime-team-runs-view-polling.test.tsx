import { act } from "react";
import { describe, expect, it, vi, afterEach, beforeEach } from "vitest";
import type { RuntimeTeamRun } from "@/types/runtime";
import { MemoryRouter, RuntimeTeamRunsView, container, root, draftRun, render, setupRuntimeTeamRunsTest, cleanupRuntimeTeamRunsTest } from "./runtime-team-runs-view.test-support";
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
  it("restores a linked Run outside the recent list from the URL", async () => {
    const linkedRun = {
      ...draftRun,
      id: "run-outside-recent-list",
      goal: "Restore this exact Run",
    };
    mocks.getRuntimeTeamRun.mockResolvedValueOnce({ run: linkedRun });
    await render(
      "unsupported",
      "supported",
      `/workspace?team_view=runs&team_run_id=${linkedRun.id}`,
    );

    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledWith(linkedRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain(linkedRun.goal);
  });

  it("backs off active Run polling from one to eight seconds", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-active-backoff",
      status: "active",
      phase: "running",
    };
    mocks.getRuntimeTeamRun.mockResolvedValue({ run: activeRun });

    const advance = async (milliseconds: number) => {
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
      await advance(999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      await advance(1_999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(3);
      await advance(3_999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(3);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(4);
      await advance(7_999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(4);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(5);
    } finally {
      vi.useRealTimers();
    }
  });

  it("resets the active Run polling delay when the snapshot cursor advances", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-active-progress",
      status: "active",
      phase: "running",
    };
    const progressedRun: RuntimeTeamRun = {
      ...activeRun,
      event_seq: 1,
      version: activeRun.version + 1,
    };
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({ run: activeRun })
      .mockResolvedValueOnce({ run: progressedRun })
      .mockResolvedValue({ run: progressedRun });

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

      await act(async () => {
        vi.advanceTimersByTime(1_000);
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);

      await act(async () => {
        vi.advanceTimersByTime(999);
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      await act(async () => {
        vi.advanceTimersByTime(1);
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(3);
    } finally {
      vi.useRealTimers();
    }
  });

  it("applies parent snapshots when summary and event sequence change without a version change", async () => {
    const initialRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-parent-summary-progress",
    };
    const updatedRun: RuntimeTeamRun = {
      ...initialRun,
      event_seq: initialRun.event_seq + 1,
      summary_state: "ready",
    };
    const renderRun = (run: RuntimeTeamRun) => (
      <MemoryRouter
        initialEntries={[
          `/workspace?team_view=runs&team_run_id=${initialRun.id}`,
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
          runs={[run]}
        />
      </MemoryRouter>
    );

    await act(async () => {
      root.render(renderRun(initialRun));
      await Promise.resolve();
      await Promise.resolve();
    });

    const versionLabel = Array.from(container.querySelectorAll("dt")).find(
      (label) => label.textContent === "panels.teamsPanels.runs.version",
    );
    expect(versionLabel?.nextElementSibling?.textContent).toBe(
      String(initialRun.version),
    );
    expect(container.textContent).toContain("summaryStates.not_applicable");
    expect(container.textContent).toContain(String(initialRun.event_seq));

    await act(async () => {
      root.render(renderRun(updatedRun));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(versionLabel?.nextElementSibling?.textContent).toBe(
      String(updatedRun.version),
    );
    expect(container.textContent).toContain("summaryStates.ready");
    expect(container.textContent).toContain(String(updatedRun.event_seq));
  });

  it("does not let a late older Run snapshot overwrite newer observed state", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-out-of-order-read",
      status: "active",
      phase: "running",
    };
    const newerRun: RuntimeTeamRun = {
      ...activeRun,
      version: activeRun.version + 1,
      event_seq: activeRun.event_seq + 1,
    };
    const onRunUpdated = vi.fn();
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({ run: newerRun })
      .mockResolvedValueOnce({ run: activeRun })
      .mockResolvedValue({ run: newerRun });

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
              onRunUpdated={onRunUpdated}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      expect(onRunUpdated).toHaveBeenCalledTimes(1);
      expect(onRunUpdated).toHaveBeenLastCalledWith(newerRun);

      const versionLabel = Array.from(container.querySelectorAll("dt")).find(
        (label) => label.textContent === "panels.teamsPanels.runs.version",
      );
      expect(versionLabel?.nextElementSibling?.textContent).toBe(
        String(newerRun.version),
      );

      await act(async () => {
        vi.advanceTimersByTime(1_000);
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      expect(onRunUpdated).toHaveBeenCalledTimes(1);
      expect(versionLabel?.nextElementSibling?.textContent).toBe(
        String(newerRun.version),
      );
      expect(container.textContent).toContain(String(newerRun.event_seq));
      expect(container.textContent).toContain(
        "panels.teamsPanels.runs.compatibilityTeamEventSequence",
      );
      expect(container.textContent).not.toContain(
        "panels.teamsPanels.runs.eventCursor",
      );
    } finally {
      vi.useRealTimers();
    }
  });
});
