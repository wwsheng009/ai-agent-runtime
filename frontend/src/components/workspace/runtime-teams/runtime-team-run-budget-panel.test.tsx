import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunBudget,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  getRuntimeTeamRunBudget: vi.fn(),
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
}));

vi.mock("@/lib/runtime-api", () => ({
  getRuntimeTeamRunBudget: mocks.getRuntimeTeamRunBudget,
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, values?: Record<string, unknown>) =>
    values ? `${key} ${Object.values(values).join(" ")}` : key;
  return { useTranslation: () => ({ t }) };
});

import { RuntimeTeamRunBudgetPanel } from "./runtime-team-run-budget-panel";

const run: RuntimeTeamRun = {
  id: "run-budget-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Stay within budget",
  status: "active",
  phase: "running",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "snapshot-checksum",
  version: 6,
  event_seq: 18,
  summary_state: "pending",
  created_at: "2026-11-22T12:00:00Z",
  started_at: "2026-11-22T12:01:00Z",
};

const budget: RuntimeTeamRunBudget = {
  run_id: run.id,
  legacy_team_id: "teamrun-budget-1",
  active: true,
  configured: true,
  limits: {
    token_budget: 1000,
    tool_call_budget: 20,
    wall_time_seconds: 120,
  },
  used: {
    tokens: 250,
    tool_calls: 5,
    elapsed_ms: 30_000,
  },
  remaining: {
    tokens: 750,
    tool_calls: 15,
    wall_time_ms: 90_000,
  },
  exhausted: false,
  started_at: run.started_at,
  updated_at: "2026-11-22T12:01:30Z",
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

describe("RuntimeTeamRunBudgetPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.getRuntimeTeamRunBudget.mockReset();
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
        <RuntimeTeamRunBudgetPanel capabilities={capabilities} run={run} />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  it("does not derive budget state when capability is unsupported", async () => {
    await render({ run_start: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetUnsupported",
    );
    expect(mocks.getRuntimeTeamRunBudget).not.toHaveBeenCalled();
  });

  it("renders frozen limits, usage, remaining, and progress", async () => {
    mocks.getRuntimeTeamRunBudget.mockResolvedValueOnce({
      run_id: run.id,
      budget,
    });
    await render({ budget_hard_stop: "supported" });

    expect(mocks.getRuntimeTeamRunBudget).toHaveBeenCalledWith(run.id, {
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetHealthy",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetUsage 250 1000",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetRemaining 750",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetUsage 5 20",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetSeconds 30",
    );
    expect(container.querySelectorAll('[role="progressbar"]')).toHaveLength(3);
  });

  it("shows the persisted exhaustion reason", async () => {
    mocks.getRuntimeTeamRunBudget.mockResolvedValueOnce({
      run_id: run.id,
      budget: {
        ...budget,
        exhausted: true,
        exhausted_reason: "tool_call_budget",
        exhausted_at: "2026-11-22T12:02:00Z",
        remaining: { tokens: 750, tool_calls: 0, wall_time_ms: 90_000 },
      },
    });
    await render({ budget_hard_stop: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetExhausted",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetExhaustedWithReason panels.teamsPanels.runs.budgetReasons.tool_call_budget",
    );
  });

  it("uses unlimited labels without fake meters for a Run without limits", async () => {
    mocks.getRuntimeTeamRunBudget.mockResolvedValueOnce({
      run_id: run.id,
      budget: {
        ...budget,
        configured: false,
        limits: { token_budget: 0, tool_call_budget: 0, wall_time_seconds: 0 },
        used: { tokens: 0, tool_calls: 0, elapsed_ms: 0 },
        remaining: {},
      },
    });
    await render({ budget_hard_stop: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetUnlimited",
    );
    expect(container.querySelector('[role="progressbar"]')).toBeNull();
  });

  it("rejects budget state for a different Run", async () => {
    mocks.getRuntimeTeamRunBudget.mockResolvedValueOnce({
      run_id: "run-other",
      budget: { ...budget, run_id: "run-other" },
    });
    await render({ budget_hard_stop: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.budgetInvalidResponse",
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.runs.budgetHealthy",
    );
  });
});