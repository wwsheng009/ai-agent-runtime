import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamPlanConfig,
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunPlanProposalResponse,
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
  workflow_key: "goal-driven",
  role_assignments: [{ role: "lead", member_key: "lead", capacity: 1 }],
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
  ],
  limits: {
    max_tasks: 20,
    max_dynamic_tasks: 0,
    max_fix_cycles: 0,
    max_replan_cycles: 1,
  },
};

const goalDrivenDraftRun: RuntimeTeamRun = {
  id: "run-plan-goal-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: planConfig.goal,
  status: "draft",
  phase: "draft",
  snapshot_schema_version: 1,
  config_snapshot: {
    template_config: { planning_mode: "goal_driven" },
  },
  snapshot_checksum: "snapshot-checksum",
  version: 5,
  event_seq: 0,
  summary_state: "not_applicable",
  created_at: "2026-11-22T12:00:00Z",
};

const proposalResponse: RuntimeTeamRunPlanProposalResponse = {
  proposal: {
    schema_version: 1,
    plan_config: planConfig,
    rationale: ["Split build and review"],
    valid: true,
    provenance: {
      request_id: "req-1",
      adapter: "llm-lead-plan-v1",
      provider: "mdkj",
      model: "gpt-6",
      reasoning_effort: "high",
      base_run_version: goalDrivenDraftRun.version,
      base_snapshot_checksum: goalDrivenDraftRun.snapshot_checksum,
    },
    content_hash: "proposal-hash",
  },
  canonical_proposal: {
    schema_version: 1,
    plan_config: planConfig,
    content_hash: "proposal-hash",
  },
  valid: true,
  findings: [],
  provenance: {
    request_id: "req-1",
    adapter: "llm-lead-plan-v1",
    provider: "mdkj",
    model: "gpt-6",
    reasoning_effort: "high",
    base_run_version: goalDrivenDraftRun.version,
    base_snapshot_checksum: goalDrivenDraftRun.snapshot_checksum,
  },
  base_run_version: goalDrivenDraftRun.version,
  base_snapshot_checksum: goalDrivenDraftRun.snapshot_checksum,
  planner: {
    adapter: "llm-lead-plan-v1",
    tools_enabled: false,
    skills_enabled: false,
    persisted: false,
  },
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function button(label: string) {
  return Array.from(document.querySelectorAll("button")).find(
    (item) => item.textContent === label,
  );
}

function setTextAreaValue(textarea: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLTextAreaElement.prototype,
    "value",
  )?.set;
  setter?.call(textarea, value);
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("RuntimeTeamRunPlanPanel AI proposal", () => {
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
    run = goalDrivenDraftRun,
    onRunUpdated = vi.fn(),
  ) {
    mocks.getRuntimeTeamRunPlan.mockResolvedValueOnce({
      run,
    });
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

  const supportedCapabilities = {
    run_plan_read: "supported",
    run_plan_edit: "supported",
    planner_compile: "supported",
  };

  it("shows the proposal entry only for an editable goal_driven draft", async () => {
    await render(supportedCapabilities, {
      ...goalDrivenDraftRun,
      config_snapshot: { template_config: { planning_mode: "workflow" } },
    });
    expect(
      button("panels.teamsPanels.runs.planProposal.open"),
    ).toBeUndefined();

    act(() => root.unmount());
    root = createRoot(container);
    await render(supportedCapabilities);
    expect(
      button("panels.teamsPanels.runs.planProposal.open"),
    ).not.toBeUndefined();
  });

  it("generates a read-only proposal and applies it only after explicit review", async () => {
    const updatedRun = {
      ...goalDrivenDraftRun,
      version: goalDrivenDraftRun.version + 1,
      plan_content_hash: "saved-plan-hash",
      config_snapshot: {
        ...goalDrivenDraftRun.config_snapshot,
        plan_config: planConfig,
        plan_source: "manual",
      },
    };
    mocks.proposeRuntimeTeamRunPlan.mockResolvedValueOnce(proposalResponse);
    mocks.updateRuntimeTeamRunPlan.mockResolvedValueOnce({
      run: updatedRun,
    });
    const onRunUpdated = await render(supportedCapabilities);

    await act(async () => {
      button(
        "panels.teamsPanels.runs.planProposal.open",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const textarea = container.querySelector("textarea");
    expect(textarea).not.toBeNull();
    if (textarea) {
      await act(async () => {
        setTextAreaValue(textarea, "Prioritize security review");
        await Promise.resolve();
      });
    }
    await act(async () => {
      button(
        "panels.teamsPanels.runs.planProposal.generate",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.proposeRuntimeTeamRunPlan).toHaveBeenCalledWith(
      goalDrivenDraftRun.id,
      {
        expected_version: goalDrivenDraftRun.version,
        instruction: "Prioritize security review",
      },
      { signal: expect.any(AbortSignal) },
    );
    expect(mocks.updateRuntimeTeamRunPlan).not.toHaveBeenCalled();
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planProposal.ready",
    );
    expect(container.textContent).toContain("Split build and review");

    await act(async () => {
      button(
        "panels.teamsPanels.runs.planProposal.apply",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.updateRuntimeTeamRunPlan).toHaveBeenCalledWith(
      goalDrivenDraftRun.id,
      {
        expected_version: goalDrivenDraftRun.version,
        plan: planConfig,
        proposal_hash: "proposal-hash",
      },
      { signal: expect.any(AbortSignal) },
    );
    expect(onRunUpdated).toHaveBeenCalledWith(updatedRun);
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planProposal.appliedNotice",
    );
  });

  it("blocks applying an invalid proposal and shows server findings", async () => {
    mocks.proposeRuntimeTeamRunPlan.mockResolvedValueOnce({
      ...proposalResponse,
      valid: false,
      canonical_proposal: null,
      findings: [
        {
          path: "plan_config.tasks[0].assignee",
          code: "unknown_member",
          message: "assignee is not a Template member",
          severity: "error",
        },
      ],
    });
    await render(supportedCapabilities);

    await act(async () => {
      button(
        "panels.teamsPanels.runs.planProposal.open",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    await act(async () => {
      button(
        "panels.teamsPanels.runs.planProposal.generate",
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.planProposal.needsFix",
    );
    expect(container.textContent).toContain(
      "assignee is not a Template member",
    );
    const applyButton = button(
      "panels.teamsPanels.runs.planProposal.apply",
    ) as HTMLButtonElement | undefined;
    expect(applyButton?.disabled).toBe(true);
    expect(mocks.updateRuntimeTeamRunPlan).not.toHaveBeenCalled();
  });
});
