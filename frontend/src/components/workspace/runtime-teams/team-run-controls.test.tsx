import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { RuntimeApiError } from "@/api/runtime/shared";
import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunOperationResponse,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  cancelRuntimeTeamRun: vi.fn(),
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
  pauseRuntimeTeamRun: vi.fn(),
  replanRuntimeTeamRun: vi.fn(),
  resumeRuntimeTeamRun: vi.fn(),
  retryRuntimeTeamRun: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  cancelRuntimeTeamRun: mocks.cancelRuntimeTeamRun,
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
  pauseRuntimeTeamRun: mocks.pauseRuntimeTeamRun,
  replanRuntimeTeamRun: mocks.replanRuntimeTeamRun,
  resumeRuntimeTeamRun: mocks.resumeRuntimeTeamRun,
  retryRuntimeTeamRun: mocks.retryRuntimeTeamRun,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, values?: Record<string, unknown>) =>
    values ? `${key} ${Object.values(values).join(" ")}` : key;
  return { useTranslation: () => ({ t }) };
});

import { TeamRunControls } from "./team-run-controls";

const activeRun: RuntimeTeamRun = {
  id: "run-active-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Run lifecycle controls",
  status: "active",
  phase: "running",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "snapshot-checksum",
  version: 4,
  event_seq: 12,
  summary_state: "pending",
  created_at: "2026-11-22T12:00:00Z",
};

const pausedRun: RuntimeTeamRun = {
  ...activeRun,
  id: "run-paused-1",
  status: "paused",
  phase: "paused",
  version: 5,
};

const failedRun: RuntimeTeamRun = {
  ...activeRun,
  id: "run-failed-1",
  status: "failed",
  phase: "terminal",
  version: 6,
};

const retryDraft: RuntimeTeamRun = {
  ...failedRun,
  id: "run-retry-draft-1",
  status: "draft",
  phase: "draft",
  version: 1,
  event_seq: 0,
  summary_state: "not_applicable",
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function operationResponse(
  run: RuntimeTeamRun,
  kind: string,
): RuntimeTeamRunOperationResponse {
  return {
    run,
    operation: {
      id: `op-${kind}`,
      run_id: run.id,
      kind,
      status: "completed",
      event_seq: run.event_seq,
      created_at: run.created_at,
      completed_at: run.created_at,
    },
  };
}

function buttons() {
  return Array.from(document.querySelectorAll("button"));
}

function button(label: string) {
  return buttons().find((item) => item.textContent === label);
}

function Harness({
  capabilities,
  onRefreshRun = () => undefined,
  onRunSelected = () => undefined,
  run,
}: {
  capabilities: RuntimeTeamProductCapabilities;
  onRefreshRun?: () => Promise<RuntimeTeamRun | null> | void;
  onRunSelected?: (runId: string) => void;
  run: RuntimeTeamRun;
}) {
  const [current, setCurrent] = useState(run);
  return (
    <TeamRunControls
      capabilities={capabilities}
      onRefreshRun={onRefreshRun}
      onRunSelected={onRunSelected}
      onRunUpdated={(nextRun) => setCurrent(nextRun)}
      run={current}
    />
  );
}

describe("TeamRunControls", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    window.sessionStorage.clear();
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.cancelRuntimeTeamRun.mockReset();
    mocks.pauseRuntimeTeamRun.mockReset();
    mocks.replanRuntimeTeamRun.mockReset();
    mocks.resumeRuntimeTeamRun.mockReset();
    mocks.retryRuntimeTeamRun.mockReset();
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function render(
    run: RuntimeTeamRun,
    capabilities: RuntimeTeamProductCapabilities,
    callbacks: {
      onRefreshRun?: () => Promise<RuntimeTeamRun | null> | void;
      onRunSelected?: (runId: string) => void;
    } = {},
  ) {
    await act(async () => {
      root.render(<Harness capabilities={capabilities} run={run} {...callbacks} />);
      await Promise.resolve();
    });
  }

  it("does not fabricate lifecycle actions when no control capability is advertised", async () => {
    await render(activeRun, { run_start: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.controlsUnsupported",
    );
    expect(button("panels.teamsPanels.runs.controlActions.pause")).toBeUndefined();
    expect(mocks.pauseRuntimeTeamRun).not.toHaveBeenCalled();
  });

  it("pauses an active Run with CAS and the same idempotency key on retry", async () => {
    mocks.pauseRuntimeTeamRun
      .mockRejectedValueOnce(new Error("response lost"))
      .mockResolvedValueOnce(operationResponse(pausedRun, "pause"));
    await render(activeRun, {
      run_pause: "supported",
      run_cancel: "supported",
    });

    const pauseButton = button("panels.teamsPanels.runs.controlActions.pause");
    expect(pauseButton).toBeDefined();

    await act(async () => {
      pauseButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    const firstOptions = mocks.pauseRuntimeTeamRun.mock.calls[0]?.[2];
    expect(mocks.pauseRuntimeTeamRun).toHaveBeenCalledWith(
      activeRun.id,
      { expected_version: activeRun.version, reason: "web_team_run_pause" },
      {
        idempotencyKey: expect.stringMatching(/^web-team-run-pause-run-active-1-/),
        signal: expect.any(AbortSignal),
      },
    );
    expect(firstOptions.signal.aborted).toBe(false);

    await act(async () => {
      pauseButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.pauseRuntimeTeamRun).toHaveBeenCalledTimes(2);
    expect(mocks.pauseRuntimeTeamRun.mock.calls[1]?.[2].idempotencyKey).toBe(
      firstOptions.idempotencyKey,
    );
    expect(button("panels.teamsPanels.runs.controlActions.pause")).toBeUndefined();
  });

  it("resumes a paused Run and only offers actions advertised by the server", async () => {
    const resumedRun = {
      ...pausedRun,
      status: "active",
      phase: "running",
      version: pausedRun.version + 1,
    };
    mocks.resumeRuntimeTeamRun.mockResolvedValueOnce(
      operationResponse(resumedRun, "resume"),
    );
    await render(pausedRun, {
      run_resume: "supported",
      run_replan: "supported",
      run_cancel: "supported",
      run_pause: "unsupported",
    });

    expect(
      button("panels.teamsPanels.runs.controlActions.pause"),
    ).toBeUndefined();
    expect(
      button("panels.teamsPanels.runs.controlActions.resume"),
    ).toBeDefined();
    expect(
      button("panels.teamsPanels.runs.controlActions.replan"),
    ).toBeDefined();

    await act(async () => {
      button(
        "panels.teamsPanels.runs.controlActions.resume",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.resumeRuntimeTeamRun).toHaveBeenCalledWith(
      pausedRun.id,
      { expected_version: pausedRun.version, reason: "web_team_run_resume" },
      {
        idempotencyKey: expect.stringMatching(/^web-team-run-resume-/),
        signal: expect.any(AbortSignal),
      },
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.controlOperation resume completed",
    );
  });

  it("creates a retry Draft and selects the new Run lineage", async () => {
    mocks.retryRuntimeTeamRun.mockResolvedValueOnce(
      operationResponse(retryDraft, "retry"),
    );
    const onRunSelected = vi.fn();
    await render(
      failedRun,
      { run_retry: "supported", run_replan: "supported" },
      { onRunSelected },
    );

    expect(
      button("panels.teamsPanels.runs.controlActions.retry"),
    ).toBeDefined();
    await act(async () => {
      button(
        "panels.teamsPanels.runs.controlActions.retry",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.retryRuntimeTeamRun).toHaveBeenCalledWith(
      failedRun.id,
      { expected_version: failedRun.version, reason: "web_team_run_retry" },
      {
        idempotencyKey: expect.stringMatching(/^web-team-run-retry-/),
        signal: expect.any(AbortSignal),
      },
    );
    expect(onRunSelected).toHaveBeenCalledWith(retryDraft.id);
    expect(mocks.replanRuntimeTeamRun).not.toHaveBeenCalled();
  });

  it("reports a CAS conflict and refreshes the authoritative Run", async () => {
    mocks.pauseRuntimeTeamRun.mockRejectedValueOnce(
      new RuntimeApiError(409, {
        code: "TEAM_RUN_VERSION_CONFLICT",
        error: "Team Run version conflict",
      }),
    );
    const onRefreshRun = vi.fn().mockResolvedValue(activeRun);
    await render(
      activeRun,
      { run_pause: "supported", run_cancel: "supported" },
      { onRefreshRun },
    );

    await act(async () => {
      button(
        "panels.teamsPanels.runs.controlActions.pause",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.controlVersionConflict",
    );
    expect(onRefreshRun).toHaveBeenCalledTimes(1);
  });
});