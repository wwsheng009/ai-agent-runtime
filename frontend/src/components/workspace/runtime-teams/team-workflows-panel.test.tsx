import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const workflowApi = vi.hoisted(() => ({
  archiveRuntimeTeamWorkflow: vi.fn(),
  getRuntimeTeamWorkflow: vi.fn(),
  getRuntimeTeamWorkflowVersion: vi.fn(),
  listRuntimeTeamWorkflowVersions: vi.fn(),
  listRuntimeTeamWorkflows: vi.fn(),
}));
const i18n = vi.hoisted(() => ({
  t: (key: string) => key,
}));

vi.mock("@/api/runtime/teams", () => workflowApi);
vi.mock("react-i18next", () => ({
  useTranslation: () => i18n,
}));

import { TeamWorkflowsPanel } from "./team-workflows-panel";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const workflow = {
  id: "workflow-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  workflow_key: "dependency-aware",
  name: "Dependency-aware workflow",
  description: "Build, then review.",
  status: "published",
  latest_version: 2,
  published_version: 1,
  created_at: "2026-11-26T00:00:00Z",
  updated_at: "2026-11-27T00:00:00Z",
};

const versionTwo = {
  id: "workflow-version-2",
  workflow_id: workflow.id,
  version: 2,
  schema_version: 1,
  config: {
    schema_version: 1,
    workflow_key: workflow.workflow_key,
    name: workflow.name,
    description: workflow.description,
    phases: [
      {
        phase_key: "implementation",
        name: "Implementation",
        task_templates: [
          {
            task_key: "build-api",
            role: "backend-engineer",
            goal_template: "Build the API",
            deliverables: ["API endpoints"],
            depends_on: ["design"],
            required: true,
          },
        ],
        gate: {
          gate_key: "tests",
          condition: "tests_pass",
          on_fail: "block",
        },
      },
    ],
    limits: {
      max_fix_cycles: 1,
      max_dynamic_tasks: 2,
    },
  },
  content_hash: "workflow-hash-2",
  created_by: "owner-1",
  created_at: "2026-11-27T00:00:00Z",
  published: false,
};

const versionOne = {
  ...versionTwo,
  id: "workflow-version-1",
  version: 1,
  content_hash: "workflow-hash-1",
  created_at: "2026-11-26T00:00:00Z",
  published: true,
  config: {
    ...versionTwo.config,
    phases: [
      {
        ...versionTwo.config.phases[0],
        task_templates: [
          {
            ...versionTwo.config.phases[0].task_templates[0],
            task_key: "initial-task",
            goal_template: "Initial task definition",
          },
        ],
      },
    ],
  },
};

async function flushEffects() {
  await new Promise((resolve) => setTimeout(resolve, 0));
}

describe("TeamWorkflowsPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    vi.clearAllMocks();

    workflowApi.listRuntimeTeamWorkflows.mockResolvedValue({
      workflows: [workflow],
      count: 1,
      capabilities: {
        workflow_create: "supported",
        workflow_archive: "supported",
      },
    });
    workflowApi.getRuntimeTeamWorkflow.mockResolvedValue({
      workflow,
      version: versionTwo,
      capabilities: {
        gate_runtime: "unsupported",
        workflow_update: "supported",
        workflow_publish: "supported",
        workflow_archive: "supported",
        workflow_clone: "supported",
      },
    });
    workflowApi.listRuntimeTeamWorkflowVersions.mockResolvedValue({
      workflow_id: workflow.id,
      versions: [versionOne, versionTwo],
      count: 2,
    });
    workflowApi.getRuntimeTeamWorkflowVersion.mockImplementation(
      (_workflowId: string, version: number) =>
        Promise.resolve({ version: version === 1 ? versionOne : versionTwo }),
    );
    workflowApi.archiveRuntimeTeamWorkflow.mockResolvedValue({
      workflow_id: workflow.id,
      archived: true,
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function renderPanel() {
    act(() => {
      root.render(createElement(TeamWorkflowsPanel));
    });
    await act(async () => {
      await flushEffects();
    });
  }

  async function selectWorkflow() {
    const workflowButton = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent?.includes(workflow.name));
    expect(workflowButton).toBeDefined();
    await act(async () => {
      workflowButton?.click();
      await flushEffects();
    });
  }

  it("shows loading and empty catalog states", async () => {
    let resolveList:
      ((response: { workflows: never[]; count: number }) => void) | undefined;
    workflowApi.listRuntimeTeamWorkflows.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveList = resolve;
        }),
    );

    act(() => {
      root.render(createElement(TeamWorkflowsPanel));
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.loading",
    );

    await act(async () => {
      resolveList?.({ workflows: [], count: 0 });
      await flushEffects();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.empty",
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.workflows.editor.createAction",
    );
  });

  it("shows create only when the catalog capability is explicitly supported", async () => {
    await renderPanel();
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.editor.createAction",
    );
  });

  it("loads the selected Workflow, latest version, phases and declared gates", async () => {
    await renderPanel();
    expect(workflowApi.listRuntimeTeamWorkflows).toHaveBeenCalledWith({
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain(workflow.name);
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.latestVersion",
    );

    await selectWorkflow();

    expect(workflowApi.getRuntimeTeamWorkflow).toHaveBeenCalledWith(
      workflow.id,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(workflowApi.listRuntimeTeamWorkflowVersions).toHaveBeenCalledWith(
      workflow.id,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(container.textContent).toContain("build-api");
    expect(container.textContent).toContain("API endpoints");
    expect(container.textContent).toContain("design");
    expect(container.textContent).toContain("tests_pass");
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.readOnlyHint",
    );
  });

  it("loads an immutable historical Workflow version", async () => {
    await renderPanel();
    await selectWorkflow();

    const versionButtons = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button"),
    ).filter((button) =>
      button
        .getAttribute("aria-label")
        ?.includes("panels.teamsPanels.workflows.inspectVersion"),
    );
    expect(versionButtons).toHaveLength(2);

    await act(async () => {
      versionButtons[1].click();
      await flushEffects();
    });

    expect(workflowApi.getRuntimeTeamWorkflowVersion).toHaveBeenCalledWith(
      workflow.id,
      1,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(container.textContent).toContain("Initial task definition");
    expect(container.textContent).toContain("workflow-hash-1");
  });

  it("archives through the archive endpoint after confirmation", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(true);
    await renderPanel();
    await selectWorkflow();
    workflowApi.listRuntimeTeamWorkflows.mockResolvedValue({
      workflows: [],
      count: 0,
      capabilities: {
        workflow_create: "supported",
        workflow_archive: "supported",
      },
    });

    const archiveButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes(
          "panels.teamsPanels.workflows.editor.archiveAction",
        ),
    );
    expect(archiveButton).toBeDefined();
    await act(async () => {
      archiveButton?.click();
      await flushEffects();
    });

    expect(window.confirm).toHaveBeenCalledWith(
      "panels.teamsPanels.workflows.editor.archiveConfirm",
    );
    expect(workflowApi.archiveRuntimeTeamWorkflow).toHaveBeenCalledWith(
      workflow.id,
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.noSelection",
    );
  });

  it("reports a version response whose identity does not match", async () => {
    workflowApi.getRuntimeTeamWorkflowVersion.mockResolvedValue({
      version: {
        ...versionOne,
        workflow_id: "other-workflow",
      },
    });

    await renderPanel();
    await selectWorkflow();
    const versionButton = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button"),
    ).find((button) =>
      button
        .getAttribute("aria-label")
        ?.includes("panels.teamsPanels.workflows.inspectVersion"),
    );
    const versionButtons = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button"),
    ).filter((button) =>
      button
        .getAttribute("aria-label")
        ?.includes("panels.teamsPanels.workflows.inspectVersion"),
    );
    expect(versionButton).toBeDefined();
    expect(versionButtons).toHaveLength(2);
    await act(async () => {
      versionButtons[1].click();
      await flushEffects();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.invalidVersionResponse",
    );
  });

  it("reports catalog and selected Workflow detail errors", async () => {
    workflowApi.listRuntimeTeamWorkflows.mockRejectedValue(
      new Error("workflow catalog unavailable"),
    );
    await renderPanel();
    expect(container.textContent).toContain("workflow catalog unavailable");
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.workflows.empty",
    );

    workflowApi.listRuntimeTeamWorkflows.mockResolvedValue({
      workflows: [workflow],
      count: 1,
    });
    workflowApi.getRuntimeTeamWorkflow.mockRejectedValue(
      new Error("workflow details unavailable"),
    );
    act(() => root.unmount());
    root = createRoot(container);
    await act(async () => {
      root.render(createElement(TeamWorkflowsPanel));
      await flushEffects();
    });
    await selectWorkflow();
    expect(container.textContent).toContain("workflow details unavailable");
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.workflows.noSelection",
    );
  });

  it("clears the selected Workflow and aborts catalog work on unmount", async () => {
    await renderPanel();
    await selectWorkflow();

    const clearButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes(
          "panels.teamsPanels.workflows.clearSelection",
        ),
    );
    await act(async () => {
      clearButton?.click();
      await flushEffects();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.noSelection",
    );

    const catalogSignal =
      workflowApi.listRuntimeTeamWorkflows.mock.calls[0][0].signal;
    act(() => root.unmount());
    expect(catalogSignal.aborted).toBe(true);
  });
});
