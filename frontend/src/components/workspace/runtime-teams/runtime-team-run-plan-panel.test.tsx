import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamPlanConfig,
  RuntimeTeamPlanRevision,
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunPlanEdit,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  getRuntimeTeamPlanRevision: vi.fn(),
  getRuntimeTeamRunPlan: vi.fn(),
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
  updateRuntimeTeamRunPlan: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  getRuntimeTeamPlanRevision: mocks.getRuntimeTeamPlanRevision,
  getRuntimeTeamRunPlan: mocks.getRuntimeTeamRunPlan,
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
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
  blueprint_key: "engineering",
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
};const draftRun: RuntimeTeamRun = {
  id: "run-plan-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: planConfig.goal,
  status: "draft",
  phase: "draft",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "snapshot-checksum",
  version: 5,
  event_seq: 0,
  summary_state: "not_applicable",
  plan_id: "plan-1",
  plan_revision: 2,
  created_at: "2026-11-22T12:00:00Z",
};

const planEdit: RuntimeTeamRunPlanEdit = {
  id: "plan-edit-1",
  run_id: draftRun.id,
  revision: 1,
  source: "manual",
  plan_config: planConfig,
  content_hash: "plan-content-hash",
  created_by: "owner-1",
  created_at: "2026-11-22T12:01:00Z",
};

const boundRevision: RuntimeTeamPlanRevision = {
  id: "plan-revision-2",
  plan_id: "plan-1",
  revision: 2,
  schema_version: 1,
  blueprint_definition_id: "blueprint-1",
  blueprint_version: 1,
  blueprint_revision_id: "blueprint-revision-1",
  blueprint_content_hash: "blueprint-content-hash",
  resolved_profiles: [],
  resolved_workflow: null,
  config: planConfig,
  content_hash: "plan-content-hash",
  created_by: "owner-1",
  created_at: "2026-11-22T12:00:00Z",
  compiled: true,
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
    mocks.getRuntimeTeamPlanRevision.mockReset();
    mocks.getRuntimeTeamRunPlan.mockReset();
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
    expect(mocks.getRuntimeTeamPlanRevision).not.toHaveBeenCalled();
  });

  it("loads a bound immutable Plan revision as read-only content", async () => {
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: draftRun,
      plan_edit: null,
      execution_snapshot: null,
    });
    mocks.getRuntimeTeamPlanRevision.mockResolvedValueOnce({
      revision: boundRevision,
    });
    await render({ run_plan_read: "supported" });

    expect(mocks.getRuntimeTeamRunPlan).toHaveBeenCalledWith(draftRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(mocks.getRuntimeTeamPlanRevision).toHaveBeenCalledWith(
      draftRun.plan_id,
      draftRun.plan_revision,
      { signal: expect.any(AbortSignal) },
    );
    expect(container.textContent).toContain("build-review");
    expect(container.textContent).toContain("Implement the change");
    expect(
      button("panels.teamsPanels.runs.planOpenEditor"),
    ).toBeUndefined();
  });

  it("submits the existing Plan JSON with CAS and updates the Run", async () => {
    const updatedRun = { ...draftRun, version: draftRun.version + 1 };
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: draftRun,
      plan_edit: planEdit,
      execution_snapshot: null,
    });
    mocks.updateRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: updatedRun,
      plan_edit: { ...planEdit, revision: 2, content_hash: "new-hash" },
      execution_snapshot: null,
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
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planEditBadge 2",
    );
  });

  it("keeps the editor open and sends nothing for invalid JSON", async () => {
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: draftRun,
      plan_edit: planEdit,
      execution_snapshot: null,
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

  it("does not edit after the execution snapshot is frozen", async () => {
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: { ...draftRun, status: "active", phase: "running" },
      plan_edit: planEdit,
      execution_snapshot: {
        run_id: draftRun.id,
        snapshot_id: "snapshot-1",
        schema_version: 1,
        snapshot: {},
        checksum: "snapshot-checksum",
        frozen_by: "owner-1",
        frozen_at: "2026-11-22T12:02:00Z",
      },
    });
    await render({
      run_plan_read: "supported",
      run_plan_edit: "supported",
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planFrozen",
    );
    expect(
      button("panels.teamsPanels.runs.planOpenEditor"),
    ).toBeUndefined();
    expect(mocks.updateRuntimeTeamRunPlan).not.toHaveBeenCalled();
  });
});