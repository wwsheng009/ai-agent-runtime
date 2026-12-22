import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamPlanConfig,
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  getRuntimeTeamRunPlan: vi.fn(),
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
  proposeRuntimeTeamRunPlan: vi.fn(),
  updateRuntimeTeamRunPlan: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  getRuntimeTeamRunPlan: mocks.getRuntimeTeamRunPlan,
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
  proposeRuntimeTeamRunPlan: mocks.proposeRuntimeTeamRunPlan,
  updateRuntimeTeamRunPlan: mocks.updateRuntimeTeamRunPlan,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, values?: Record<string, unknown>) =>
    values ? `${key} ${Object.values(values).join(" ")}` : key;
  return { useTranslation: () => ({ t }) };
});

import { RuntimeTeamRunPlanPanel } from "./runtime-team-run-plan-panel";

const planConfig: RuntimeTeamPlanConfig = {
  schema_version: 1,
  goal: "Ship a verified feature",
  template_key: "engineering",
  workflow_key: "reviewed-delivery",
  role_assignments: [
    { role: "lead", member_key: "lead", capacity: 1 },
    { role: "reviewer", member_key: "reviewer", capacity: 1 },
  ],
  tasks: [
    {
      id: "build",
      task_key: "build",
      phase_key: "build",
      phase_name: "Build",
      role: "lead",
      assignee: "lead",
      goal: "Implement the change",
      required: true,
      priority: 1,
    },
    {
      id: "review.build",
      task_key: "review.build",
      phase_key: "build",
      phase_name: "Build",
      kind: "review_gate",
      gate_key: "build-review",
      role: "reviewer",
      assignee: "reviewer",
      goal: "Review the change",
      depends_on: ["build"],
      required: true,
      priority: 2,
    },
  ],
  gates: [
    {
      phase_key: "build",
      gate_key: "build-review",
      condition: "review_verdict == approved",
      on_fail: "fix_and_review",
      task_ids: ["build"],
      reviewer_role: "reviewer",
      review_task_id: "review.build",
    },
  ],
  limits: {
    max_tasks: 20,
    max_dynamic_tasks: 4,
    max_fix_cycles: 2,
    max_replan_cycles: 1,
  },
};
const draftRun: RuntimeTeamRun = {
  id: "run-plan-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: planConfig.goal,
  status: "draft",
  phase: "draft",
  plan_content_hash: "compiled-plan-hash",
  snapshot_schema_version: 1,
  config_snapshot: { plan_config: planConfig, plan_source: "compiled" },
  snapshot_checksum: "snapshot-checksum",
  version: 5,
  event_seq: 0,
  summary_state: "not_applicable",
  created_at: "2026-11-22T12:00:00Z",
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function buttons() {
  return Array.from(document.querySelectorAll("button"));
}

function button(label: string) {
  return buttons().find((item) => item.textContent === label);
}

function setTextAreaValue(textarea: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLTextAreaElement.prototype,
    "value",
  )?.set;
  setter?.call(textarea, value);
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("RuntimeTeamRunPlanPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.getRuntimeTeamRunPlan.mockReset();
    mocks.proposeRuntimeTeamRunPlan.mockReset();
    mocks.updateRuntimeTeamRunPlan.mockReset();
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function render(
    capabilities: RuntimeTeamProductCapabilities,
    run = draftRun,
    onRunUpdated = vi.fn(),
  ) {
    await act(async () => {
      root.render(
        <RuntimeTeamRunPlanPanel
          capabilities={capabilities}
          onRefreshRun={() => undefined}
          onRunUpdated={onRunUpdated}
          run={run}
        />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    return onRunUpdated;
  }

  it("does not request Plan content when run_plan_read is unsupported", async () => {
    await render({ run_plan_edit: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planUnsupported",
    );
    expect(mocks.getRuntimeTeamRunPlan).not.toHaveBeenCalled();
  });

  it("loads the compiled Plan from the Run snapshot as read-only content", async () => {
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: draftRun,
    });
    await render({ run_plan_read: "supported" });

    expect(mocks.getRuntimeTeamRunPlan).toHaveBeenCalledWith(draftRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain("build-review");
    expect(container.textContent).toContain("Implement the change");
    expect(container.textContent).toContain("compiled-plan-hash");
    expect(
      button("panels.teamsPanels.runs.planOpenEditor"),
    ).toBeUndefined();
  });

  it("submits the existing Plan JSON with CAS and updates the Run", async () => {
    const updatedRun = {
      ...draftRun,
      version: draftRun.version + 1,
      plan_content_hash: "new-plan-hash",
      config_snapshot: { plan_config: planConfig, plan_source: "manual" },
    };
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: draftRun,
    });
    mocks.updateRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: updatedRun,
    });
    const onRunUpdated = await render({
      run_plan_read: "supported",
      run_plan_edit: "supported",
    });

    await act(async () => {
      button(
        "panels.teamsPanels.runs.planOpenEditor",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const textarea = container.querySelector("textarea");
    expect(textarea?.value).toContain('"schema_version": 1');

    await act(async () => {
      button(
        "panels.teamsPanels.runs.planSave",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.updateRuntimeTeamRunPlan).toHaveBeenCalledWith(
      draftRun.id,
      { expected_version: draftRun.version, plan: planConfig },
      { signal: expect.any(AbortSignal) },
    );
    expect(onRunUpdated).toHaveBeenCalledWith(updatedRun);
    expect(container.querySelector("textarea")).toBeNull();
    expect(container.textContent).toContain("manual new-plan-hash");
  });

  it("keeps the editor open and sends nothing for invalid JSON", async () => {
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: draftRun,
    });
    await render({
      run_plan_read: "supported",
      run_plan_edit: "supported",
    });
    await act(async () => {
      button(
        "panels.teamsPanels.runs.planOpenEditor",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const textarea = container.querySelector("textarea");
    expect(textarea).not.toBeNull();
    if (textarea) {
      await act(async () => {
        setTextAreaValue(textarea, "{");
        await Promise.resolve();
      });
      await act(async () => {
        button(
          "panels.teamsPanels.runs.planSave",
        )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
        await Promise.resolve();
      });
    }

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planInvalidJson",
    );
    expect(mocks.updateRuntimeTeamRunPlan).not.toHaveBeenCalled();
  });

  it("does not edit after Start freezes the Run snapshot", async () => {
    const activeRun = { ...draftRun, status: "active", phase: "running" };
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: activeRun,
    });
    await render(
      {
        run_plan_read: "supported",
        run_plan_edit: "supported",
      },
      activeRun,
    );

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planFrozen",
    );
    expect(
      button("panels.teamsPanels.runs.planOpenEditor"),
    ).toBeUndefined();
    expect(mocks.updateRuntimeTeamRunPlan).not.toHaveBeenCalled();
  });
});
