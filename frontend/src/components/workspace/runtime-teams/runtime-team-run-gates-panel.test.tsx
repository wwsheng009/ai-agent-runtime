import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunGate,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
  listRuntimeTeamRunGates: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunGates: mocks.listRuntimeTeamRunGates,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, values?: Record<string, unknown>) =>
    values ? `${key} ${Object.values(values).join(" ")}` : key;
  return { useTranslation: () => ({ t }) };
});

import { RuntimeTeamRunGatesPanel } from "./runtime-team-run-gates-panel";

const run: RuntimeTeamRun = {
  id: "run-gates-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Review gates",
  status: "active",
  phase: "running",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "snapshot-checksum",
  version: 8,
  event_seq: 21,
  summary_state: "pending",
  created_at: "2026-11-22T12:00:00Z",
};

const gate: RuntimeTeamRunGate = {
  id: "gate-1",
  run_id: run.id,
  legacy_team_id: "teamrun-1",
  gate_key: "implementation-review",
  phase_key: "build",
  condition: "review_verdict == approved",
  on_fail: "fix_and_review",
  reviewer_member_key: "reviewer",
  review_task_id: "review.build",
  phase_task_ids: ["build-task"],
  status: "fix_required",
  verdict: "changes_requested",
  fix_cycle: 1,
  max_fix_cycles: 2,
  findings: [
    {
      severity: "major",
      summary: "Missing rollback coverage",
      file: "backend/internal/team/team_run_gate.go",
      line: 42,
    },
  ],
  version: 3,
  created_at: "2026-11-22T12:01:00Z",
  updated_at: "2026-11-22T12:02:00Z",
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

describe("RuntimeTeamRunGatesPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.listRuntimeTeamRunGates.mockReset();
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
        <RuntimeTeamRunGatesPanel capabilities={capabilities} run={run} />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  it("does not request gate state when gate_read is unsupported", async () => {
    await render({ gate_runtime: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.gatesUnsupported",
    );
    expect(mocks.listRuntimeTeamRunGates).not.toHaveBeenCalled();
  });

  it("renders verdict, findings, and bounded fix-cycle state", async () => {
    mocks.listRuntimeTeamRunGates.mockResolvedValueOnce({
      run_id: run.id,
      gates: [gate],
      count: 1,
    });
    await render({
      gate_read: "supported",
      gate_runtime: "supported",
      bounded_fix_cycle: "supported",
    });

    expect(mocks.listRuntimeTeamRunGates).toHaveBeenCalledWith(run.id, {
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain("implementation-review");
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.gateStatus.fix_required",
    );
    expect(container.textContent).toContain("changes_requested");
    expect(container.textContent).toContain("1 / 2");
    expect(container.textContent).toContain("Missing rollback coverage");
    expect(container.textContent).toContain(
      "backend/internal/team/team_run_gate.go:42",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.gatesRuntimeSupported",
    );
  });

  it("keeps gate reads available but warns when runtime rework is not advertised", async () => {
    mocks.listRuntimeTeamRunGates.mockResolvedValueOnce({
      run_id: run.id,
      gates: [gate],
      count: 1,
    });
    await render({ gate_read: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.gatesRuntimeUnsupported",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.gatesBoundedFixUnsupported",
    );
    expect(container.textContent).toContain("implementation-review");
  });

  it("shows a read error without inventing gate state", async () => {
    mocks.listRuntimeTeamRunGates.mockRejectedValueOnce(
      new Error("gate store unavailable"),
    );
    await render({ gate_read: "supported", gate_runtime: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.gatesError gate store unavailable",
    );
    expect(container.textContent).not.toContain("implementation-review");
  });

  it("rejects a response for a different Run", async () => {
    mocks.listRuntimeTeamRunGates.mockResolvedValueOnce({
      run_id: "run-other",
      gates: [gate],
      count: 1,
    });
    await render({ gate_read: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.gatesInvalidResponse",
    );
    expect(container.textContent).not.toContain("implementation-review");
  });
});