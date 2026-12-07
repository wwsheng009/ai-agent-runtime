import { act } from "react";
import { describe, expect, it, afterEach, beforeEach, vi } from "vitest";
import type { RuntimeTeamRun } from "@/types/runtime";
import {
  Harness,
  container,
  root,
  draftRun,
  readyPreflight,
  render,
  setupRuntimeTeamRunsTest,
  cleanupRuntimeTeamRunsTest,
} from "./runtime-team-runs-view.test-support";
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
    t: (key: string, values?: Record<string, unknown> | string) =>
      // 第二个参数为字符串时等价 i18next 的 defaultValue：找不到 key 就回退该文案。
      typeof values === "string"
        ? values
        : values
          ? `${key} ${Object.values(values).join(" ")}`
          : key,
  }),
}));

beforeEach(() => setupRuntimeTeamRunsTest(mocks));
afterEach(cleanupRuntimeTeamRunsTest);

describe("RuntimeTeamRunsView", () => {
  it("shows server blockers and keeps Start disabled", async () => {
    mocks.getRuntimeTeamRunPreflight.mockResolvedValueOnce({
      run: draftRun,
      run_id: draftRun.id,
      preflight: {
        ...readyPreflight,
        ready: false,
        blocker_count: 1,
        findings: [
          {
            severity: "blocker",
            code: "task_assignee_offline",
            message: "The assigned teammate is offline.",
            remediation: "Bind an available teammate.",
            task_id: "task-1",
          },
        ],
        blockers: [
          {
            severity: "blocker",
            code: "task_assignee_offline",
            message: "The assigned teammate is offline.",
            remediation: "Bind an available teammate.",
            task_id: "task-1",
          },
        ],
        route_preview_capability: "resolved",
        route_previews: [
          {
            task_id: "task-1",
            teammate_id: "worker-1",
            session_id: "session-1",
            capability: "resolved",
            route: {
              provider: "route-provider",
              model: "route-model",
              reasoning_effort: "high",
              source: "snapshot-task",
              warnings: ["fallback considered"],
            },
          },
        ],
      },
      readiness: false,
      capabilities: { run_start: "supported", run_preflight: "supported" },
    });
    await render("supported");

    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(true);
    // 预检发现明细默认收在弹出面板里：摘要行先给出首个阻塞项，逐条发现
    // （含 code 与修复建议）在打开弹层后才渲染。
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightFirstBlocker The assigned teammate is offline.",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.routePreviews",
    );
    expect(container.textContent).toContain("route-provider");
    expect(container.textContent).toContain("route-model");
    expect(container.textContent).toContain("fallback considered");
    expect(container.textContent).not.toContain("task_assignee_offline");

    const detailsTrigger = Array.from(
      container.querySelectorAll("button"),
    ).find((button) =>
      button.textContent?.startsWith(
        "panels.teamsPanels.runs.preflightShowDetails",
      ),
    );
    expect(detailsTrigger).toBeDefined();
    expect(detailsTrigger?.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      detailsTrigger?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    const dialog = document.querySelector(
      '[role="dialog"][aria-labelledby="team-run-preflight-details-title"]',
    );
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain("task_assignee_offline");
    expect(dialog?.textContent).toContain("The assigned teammate is offline.");
    expect(dialog?.textContent).toContain("Bind an available teammate.");
    expect(startButton?.disabled).toBe(true);
    expect(mocks.startRuntimeTeamRun).not.toHaveBeenCalled();

    // Esc 关闭弹层并把焦点交还触发器。
    await act(async () => {
      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await Promise.resolve();
    });
    expect(
      document.querySelector(
        '[role="dialog"][aria-labelledby="team-run-preflight-details-title"]',
      ),
    ).toBeNull();
  });

  it("retains a same-version preflight after refresh failure but disables Start", async () => {
    await render("supported");

    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(false);

    mocks.getRuntimeTeamRunPreflight.mockRejectedValueOnce(
      new Error("preflight refresh unavailable"),
    );
    const retryPreflight = Array.from(
      container.querySelectorAll("button"),
    ).find(
      (button) =>
        button.textContent === "panels.teamsPanels.runs.retryPreflight",
    );
    expect(retryPreflight).toBeDefined();
    await act(async () => {
      retryPreflight?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightError preflight refresh unavailable",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightLastKnownGood",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightReady",
    );
    expect(startButton?.disabled).toBe(true);
    expect(mocks.startRuntimeTeamRun).not.toHaveBeenCalled();
  });

  it("keeps Start disabled when preflight is unsupported or unavailable", async () => {
    await render("supported", "unsupported");

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightUnsupported",
    );
    const unsupportedStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(unsupportedStart?.disabled).toBe(true);

    mocks.getRuntimeTeamRunPreflight.mockRejectedValueOnce(
      new Error("preflight service unavailable"),
    );
    await act(async () => {
      root.render(
        <Harness
          initialEntry="/workspace?team_view=runs"
          runStartCapability="supported"
          runPreflightCapability="supported"
        />,
      );
      await Promise.resolve();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightError preflight service unavailable",
    );
    const retryStart = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(retryStart?.disabled).toBe(true);

    const retryPreflight = Array.from(
      container.querySelectorAll("button"),
    ).find(
      (button) =>
        button.textContent === "panels.teamsPanels.runs.retryPreflight",
    );
    expect(retryPreflight).toBeDefined();
    await act(async () => {
      retryPreflight?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const recoveredStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(recoveredStart?.disabled).toBe(false);
  });

  it("refreshes the Runtime version and preflight after a Start failure", async () => {
    const refreshedRun: RuntimeTeamRun = {
      ...draftRun,
      version: draftRun.version + 1,
    };
    const activeRun: RuntimeTeamRun = {
      ...refreshedRun,
      status: "active",
      phase: "running",
      version: refreshedRun.version + 1,
    };
    let preflightCalls = 0;
    mocks.getRuntimeTeamRun.mockResolvedValueOnce({ run: refreshedRun });
    mocks.getRuntimeTeamRunPreflight.mockImplementation(async () => {
      preflightCalls += 1;
      const run = preflightCalls === 1 ? draftRun : refreshedRun;
      return {
        run,
        run_id: run.id,
        preflight: {
          ...readyPreflight,
          version: run.version,
        },
        readiness: true,
        capabilities: {
          run_start: "supported",
          run_preflight: "supported",
        },
      };
    });
    mocks.startRuntimeTeamRun
      .mockRejectedValueOnce(new Error("Team Run version conflict"))
      .mockResolvedValueOnce({ run: activeRun });

    await render("supported");
    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(false);

    await act(async () => {
      startButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledWith(refreshedRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(mocks.getRuntimeTeamRunPreflight).toHaveBeenCalled();
    expect(preflightCalls).toBeGreaterThanOrEqual(2);
    expect(container.textContent).toContain(
      `panels.teamsPanels.runs.version${refreshedRun.version}`,
    );
    const recoveredStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(recoveredStart?.disabled).toBe(false);

    await act(async () => {
      recoveredStart?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mocks.startRuntimeTeamRun).toHaveBeenCalledTimes(2);
    expect(mocks.startRuntimeTeamRun).toHaveBeenLastCalledWith(
      refreshedRun.id,
      { expected_version: refreshedRun.version },
      {
        idempotencyKey: expect.stringMatching(
          /^web-team-run-start-run-draft-1-/,
        ),
      },
    );
  });

  it("disables Start when Runtime refresh fails after a Start failure", async () => {
    mocks.getRuntimeTeamRun.mockRejectedValueOnce(
      new Error("Runtime refresh unavailable"),
    );
    mocks.startRuntimeTeamRun.mockRejectedValueOnce(
      new Error("Team Run version conflict"),
    );

    await render("supported");
    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(false);

    await act(async () => {
      startButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.stale Runtime refresh unavailable",
    );
    const recoveredStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(recoveredStart?.disabled).toBe(true);
    expect(mocks.getRuntimeTeamRunPreflight).toHaveBeenCalledTimes(1);
  });
});
