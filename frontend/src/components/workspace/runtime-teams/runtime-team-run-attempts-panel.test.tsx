import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunAttempt,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
  listRuntimeTeamRunAttempts: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunAttempts: mocks.listRuntimeTeamRunAttempts,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, values?: Record<string, unknown>) =>
    values ? `${key} ${Object.values(values).join(" ")}` : key;
  return { useTranslation: () => ({ t }) };
});

import { RuntimeTeamRunAttemptsPanel } from "./runtime-team-run-attempts-panel";

const run: RuntimeTeamRun = {
  id: "run-attempt-2",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Attempt lineage",
  status: "draft",
  phase: "draft",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "snapshot-checksum",
  version: 1,
  event_seq: 0,
  summary_state: "not_applicable",
  created_at: "2026-11-22T12:00:00Z",
};

const attempts: RuntimeTeamRunAttempt[] = [
  {
    run_id: "run-attempt-2",
    retry_of_run_id: "run-attempt-1",
    attempt_number: 2,
    status: "draft",
    phase: "draft",
    created_at: "2026-11-22T12:03:00Z",
  },
  {
    run_id: "run-attempt-1",
    attempt_number: 1,
    status: "failed",
    phase: "terminal",
    plan_edit_revision: 4,
    execution_snapshot_checksum: "snapshot-hash-1",
    created_at: "2026-11-22T12:00:00Z",
    started_at: "2026-11-22T12:01:00Z",
    terminal_at: "2026-11-22T12:02:00Z",
  },
];

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

describe("RuntimeTeamRunAttemptsPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.listRuntimeTeamRunAttempts.mockReset();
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
        <RuntimeTeamRunAttemptsPanel capabilities={capabilities} run={run} />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  it("does not request lineage when attempt_lineage is unsupported", async () => {
    await render({ run_start: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.attemptsUnsupported",
    );
    expect(mocks.listRuntimeTeamRunAttempts).not.toHaveBeenCalled();
  });

  it("renders the attempt chain in numeric order", async () => {
    mocks.listRuntimeTeamRunAttempts.mockResolvedValueOnce({
      run_id: run.id,
      attempts,
      count: attempts.length,
    });
    await render({ attempt_lineage: "supported" });

    expect(mocks.listRuntimeTeamRunAttempts).toHaveBeenCalledWith(run.id, {
      signal: expect.any(AbortSignal),
    });
    const text = container.textContent ?? "";
    expect(text.indexOf("run-attempt-1")).toBeLessThan(
      text.indexOf("run-attempt-2"),
    );
    expect(text).toContain("panels.teamsPanels.runs.attemptNumber 1");
    expect(text).toContain("panels.teamsPanels.runs.attemptNumber 2");
    expect(text).toContain("snapshot-hash-1");
    expect(text).toContain("run-attempt-1");
  });

  it("rejects lineage from a different Run", async () => {
    mocks.listRuntimeTeamRunAttempts.mockResolvedValueOnce({
      run_id: "run-other",
      attempts,
      count: attempts.length,
    });
    await render({ attempt_lineage: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.attemptsInvalidResponse",
    );
    expect(container.textContent).not.toContain("snapshot-hash-1");
  });
});