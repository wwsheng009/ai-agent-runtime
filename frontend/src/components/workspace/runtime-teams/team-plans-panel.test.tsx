import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const planApi = vi.hoisted(() => ({
  getRuntimeTeamPlan: vi.fn(),
  getRuntimeTeamPlanRevision: vi.fn(),
  listRuntimeTeamPlanRevisions: vi.fn(),
  listRuntimeTeamPlans: vi.fn(),
}));
const i18n = vi.hoisted(() => ({
  t: (key: string, options?: Record<string, unknown>) =>
    options
      ? `${key} ${Object.values(options).map((value) => String(value)).join(" ")}`
      : key,
}));

vi.mock("@/api/runtime/teams", () => planApi);
vi.mock("react-i18next", () => ({
  useTranslation: () => i18n,
}));

import { TeamPlansPanel } from "./team-plans-panel";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const plan = {
  id: "plan-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  blueprint_definition_id: "blueprint-1",
  blueprint_version: 3,
  goal: "Ship the Team Plan browser",
  status: "compiled",
  latest_revision: 2,
  created_at: "2026-11-27T00:00:00Z",
  updated_at: "2026-11-27T01:00:00Z",
};

const task = {
  id: "task-build",
  task_key: "build-api",
  phase_key: "implementation",
  phase_name: "Implementation",
  role: "backend-engineer",
  assignee: "teammate-backend",
  goal: "Build the API",
  depends_on: ["task-design"],
  deliverables: ["API endpoints"],
  acceptance_condition: "API tests pass",
  required: true,
  priority: 10,
  read_paths: ["backend/internal"],
  write_paths: ["backend/internal/api"],
};

const revisionOne = {
  id: "revision-1",
  plan_id: plan.id,
  revision: 1,
  schema_version: 1,
  blueprint_definition_id: plan.blueprint_definition_id,
  blueprint_version: plan.blueprint_version,
  blueprint_revision_id: "blueprint-revision-1",
  blueprint_content_hash: "blueprint-hash-1",
  resolved_profiles: [],
  resolved_workflow: null,
  config: {
    schema_version: 1,
    goal: plan.goal,
    blueprint_key: "team-browser",
    workflow_key: "dependency-aware",
    role_assignments: [
      {
        role: "backend-engineer",
        member_key: "teammate-backend",
        capacity: 1,
      },
    ],
    tasks: [task],
    gates: [
      {
        phase_key: "implementation",
        gate_key: "tests",
        condition: "API tests pass",
        on_fail: "block",
        task_ids: [task.id],
      },
    ],
    limits: {
      max_tasks: 10,
      max_dynamic_tasks: 2,
      max_fix_cycles: 1,
      max_replan_cycles: 1,
    },
  },
  content_hash: "plan-hash-1",
  created_by: "owner-1",
  created_at: "2026-11-27T00:00:00Z",
  compiled: true,
};

const revisionTwo = {
  ...revisionOne,
  id: "revision-2",
  revision: 2,
  blueprint_revision_id: "blueprint-revision-2",
  content_hash: "plan-hash-2",
  created_at: "2026-11-27T01:00:00Z",
  config: {
    ...revisionOne.config,
    tasks: [
      task,
      {
        ...task,
        id: "task-review",
        task_key: "review",
        phase_key: "review",
        phase_name: "Review",
        role: "reviewer",
        assignee: "teammate-reviewer",
        goal: "Review the API",
        depends_on: [task.id],
        deliverables: ["Review report"],
        acceptance_condition: "Review is recorded",
        priority: 5,
      },
    ],
  },
};

async function flushEffects() {
  await new Promise((resolve) => setTimeout(resolve, 0));
}

describe("TeamPlansPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    vi.clearAllMocks();

    planApi.listRuntimeTeamPlans.mockResolvedValue({
      plans: [plan],
      count: 1,
    });
    planApi.getRuntimeTeamPlan.mockResolvedValue({
      plan,
      revision: revisionTwo,
      capabilities: { gate_runtime: "unsupported" },
    });
    planApi.listRuntimeTeamPlanRevisions.mockResolvedValue({
      plan_id: plan.id,
      revisions: [revisionTwo, revisionOne],
      count: 2,
      capabilities: { gate_runtime: "unsupported" },
    });
    planApi.getRuntimeTeamPlanRevision.mockImplementation(
      (_planId: string, revision: number) =>
        Promise.resolve({
          revision: revision === 1 ? revisionOne : revisionTwo,
        }),
    );
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function renderPanel() {
    act(() => {
      root.render(createElement(TeamPlansPanel));
    });
    await act(async () => {
      await flushEffects();
    });
  }

  function findPlanButton() {
    return Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes(plan.goal),
    );
  }

  async function selectPlan() {
    const planButton = findPlanButton();
    expect(planButton).toBeDefined();
    await act(async () => {
      planButton?.click();
      await flushEffects();
    });
  }

  it("shows loading and empty catalog states", async () => {
    let resolveList:
      | ((response: { plans: never[]; count: number }) => void)
      | undefined;
    planApi.listRuntimeTeamPlans.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveList = resolve;
        }),
    );

    act(() => {
      root.render(createElement(TeamPlansPanel));
    });
    expect(container.textContent).toContain("panels.teamsPanels.plans.loading");

    await act(async () => {
      resolveList?.({ plans: [], count: 0 });
      await flushEffects();
    });
    expect(container.textContent).toContain("panels.teamsPanels.plans.empty");
  });

  it("lists Plans and loads the latest revision with task graph details", async () => {
    await renderPanel();

    expect(planApi.listRuntimeTeamPlans).toHaveBeenCalledTimes(1);
    expect(container.textContent).toContain(plan.goal);
    expect(container.textContent).toContain(
      "panels.teamsPanels.plans.latestRevision 2",
    );

    await selectPlan();

    expect(planApi.listRuntimeTeamPlans).toHaveBeenCalledTimes(1);
    expect(planApi.getRuntimeTeamPlan).toHaveBeenCalledWith(
      plan.id,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(planApi.listRuntimeTeamPlanRevisions).toHaveBeenCalledWith(
      plan.id,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(container.textContent).toContain(task.id);
    expect(container.textContent).toContain("task-design");
    expect(container.textContent).toContain("API endpoints");
    expect(container.textContent).toContain("backend/internal/api");
    expect(container.textContent).toContain(
      "panels.teamsPanels.plans.gateRuntimeUnsupported",
    );
    expect(container.textContent).toContain("plan-hash-2");
  });

  it("loads a selected immutable revision", async () => {
    await renderPanel();
    await selectPlan();

    const revisionButton = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button"),
    ).find((button) =>
      button
        .getAttribute("aria-label")
        ?.includes("panels.teamsPanels.plans.inspectRevision 1"),
    );
    expect(revisionButton).toBeDefined();

    await act(async () => {
      revisionButton?.click();
      await flushEffects();
    });

    expect(planApi.getRuntimeTeamPlanRevision).toHaveBeenCalledWith(
      plan.id,
      1,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(container.textContent).toContain("plan-hash-1");
    expect(container.textContent).toContain("blueprint-revision-1");
  });

  it("shows an error when the revision response identity does not match", async () => {
    planApi.getRuntimeTeamPlanRevision.mockResolvedValue({
      revision: {
        ...revisionOne,
        plan_id: "other-plan",
      },
    });

    await renderPanel();
    await selectPlan();

    const revisionButton = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button"),
    ).find((button) =>
      button
        .getAttribute("aria-label")
        ?.includes("panels.teamsPanels.plans.inspectRevision 1"),
    );
    await act(async () => {
      revisionButton?.click();
      await flushEffects();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.plans.invalidRevisionResponse",
    );
  });

  it("reports catalog errors instead of showing a misleading empty state", async () => {
    planApi.listRuntimeTeamPlans.mockRejectedValue(
      new Error("catalog unavailable"),
    );

    await renderPanel();

    expect(container.textContent).toContain("catalog unavailable");
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.plans.empty",
    );
  });

  it("reports selected Plan detail errors instead of showing no selection", async () => {
    planApi.getRuntimeTeamPlan.mockRejectedValue(
      new Error("details unavailable"),
    );

    await renderPanel();
    await selectPlan();

    expect(container.textContent).toContain("details unavailable");
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.plans.noSelection",
    );
  });

  it("clears the selected Plan and returns to the empty selection state", async () => {
    await renderPanel();
    await selectPlan();

    const clearButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes(
          "panels.teamsPanels.plans.clearSelection",
        ),
    );
    expect(clearButton).toBeDefined();

    await act(async () => {
      clearButton?.click();
      await flushEffects();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.plans.noSelection",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.plans.noSelectionHint",
    );
  });
});
