import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const workflowApi = vi.hoisted(() => ({
  archiveRuntimeTeamWorkflow: vi.fn(),
  cloneRuntimeTeamWorkflow: vi.fn(),
  createRuntimeTeamWorkflow: vi.fn(),
  publishRuntimeTeamWorkflow: vi.fn(),
  updateRuntimeTeamWorkflow: vi.fn(),
}));
const i18n = vi.hoisted(() => ({
  t: (key: string) => key,
}));

vi.mock("@/api/runtime/teams", () => workflowApi);
vi.mock("react-i18next", () => ({
  useTranslation: () => i18n,
}));

import { RuntimeApiError } from "@/api/runtime/shared";
import type {
  RuntimeTeamWorkflow,
  RuntimeTeamWorkflowConfig,
  RuntimeTeamWorkflowVersion,
} from "@/types/runtime";

import { TeamWorkflowEditorPanel } from "./team-workflow-editor-panel";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const config: RuntimeTeamWorkflowConfig = {
  schema_version: 1,
  workflow_key: "base-workflow",
  name: "Base Workflow",
  description: "A valid draft.",
  phases: [
    {
      phase_key: "build",
      name: "Build",
      task_templates: [
        {
          task_key: "implement",
          role: "lead",
          goal_template: "Implement the change.",
          deliverables: ["source"],
          depends_on: [],
          required: true,
        },
      ],
    },
  ],
  limits: { max_fix_cycles: 0, max_dynamic_tasks: 0 },
};

const workflow: RuntimeTeamWorkflow = {
  id: "workflow-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  workflow_key: config.workflow_key,
  name: config.name,
  description: config.description,
  status: "draft",
  latest_version: 4,
  created_at: "2026-11-26T00:00:00Z",
  updated_at: "2026-11-27T00:00:00Z",
};

const version: RuntimeTeamWorkflowVersion = {
  id: "workflow-version-4",
  workflow_id: workflow.id,
  version: 4,
  schema_version: 1,
  config,
  content_hash: "workflow-hash-4",
  created_by: "owner-1",
  created_at: "2026-11-27T00:00:00Z",
  published: false,
};

function button(container: HTMLElement, label: string): HTMLButtonElement {
  const match = Array.from(container.querySelectorAll("button")).find(
    (candidate) => candidate.textContent === label,
  );
  if (!match) {
    throw new Error(`button not found: ${label}`);
  }
  return match;
}

function setInputValue(container: HTMLElement, id: string, value: string) {
  const input = container.querySelector<HTMLInputElement>(`#${id}`);
  if (!input) {
    throw new Error(`input not found: ${id}`);
  }
  const setter = Object.getOwnPropertyDescriptor(
    HTMLInputElement.prototype,
    "value",
  )?.set;
  setter?.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

function setTextAreaValue(container: HTMLElement, id: string, value: string) {
  const textarea = container.querySelector<HTMLTextAreaElement>(`#${id}`);
  if (!textarea) {
    throw new Error(`textarea not found: ${id}`);
  }
  const setter = Object.getOwnPropertyDescriptor(
    HTMLTextAreaElement.prototype,
    "value",
  )?.set;
  setter?.call(textarea, value);
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("TeamWorkflowEditorPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    vi.clearAllMocks();
    workflowApi.archiveRuntimeTeamWorkflow.mockResolvedValue({
      workflow_id: workflow.id,
      archived: true,
    });
    workflowApi.cloneRuntimeTeamWorkflow.mockResolvedValue({
      workflow: { ...workflow, id: "workflow-copy" },
      version,
    });
    workflowApi.createRuntimeTeamWorkflow.mockResolvedValue({
      workflow: { ...workflow, id: "workflow-new" },
      version,
    });
    workflowApi.publishRuntimeTeamWorkflow.mockResolvedValue({
      workflow,
      version: { ...version, published: true },
    });
    workflowApi.updateRuntimeTeamWorkflow.mockResolvedValue({
      workflow,
      version,
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    vi.restoreAllMocks();
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function render(
    mode: "create" | "edit" | "clone",
    capabilities?: Record<string, string>,
    onChanged = vi.fn(),
    selectedVersion: RuntimeTeamWorkflowVersion | null = version,
  ) {
    await act(async () => {
      root.render(
        createElement(TeamWorkflowEditorPanel, {
          capabilities,
          mode,
          onCancel: vi.fn(),
          onChanged,
          version: mode === "create" ? null : selectedVersion,
          workflow: mode === "create" ? null : workflow,
        }),
      );
      await Promise.resolve();
    });
    return onChanged;
  }

  it("fails closed when create capability is absent and surfaces field issues", async () => {
    await render("create");
    const createButton = button(
      container,
      "panels.teamsPanels.workflows.editor.createAction",
    );
    expect(createButton.disabled).toBe(true);
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.editor.createUnsupported",
    );
    expect(workflowApi.createRuntimeTeamWorkflow).not.toHaveBeenCalled();

    await render("create", { workflow_create: "supported" });
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.createAction",
      ).click();
      await Promise.resolve();
    });
    expect(
      container
        .querySelector("#team-workflow-key")
        ?.getAttribute("aria-invalid"),
    ).toBe("true");
    expect(
      container
        .querySelector("#team-workflow-phase-0-task-0-goal-template")
        ?.getAttribute("aria-invalid"),
    ).toBe("true");
    expect(workflowApi.createRuntimeTeamWorkflow).not.toHaveBeenCalled();
  });

  it("creates a normalized draft after the required fields are filled", async () => {
    const onChanged = await render("create", {
      workflow_create: "supported",
    });
    await act(async () => {
      setInputValue(container, "team-workflow-key", "new-workflow");
      setInputValue(container, "team-workflow-name", "New Workflow");
      setTextAreaValue(
        container,
        "team-workflow-phase-0-task-0-goal-template",
        "Implement the requested work.",
      );
    });
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.createAction",
      ).click();
      await Promise.resolve();
    });

    expect(workflowApi.createRuntimeTeamWorkflow).toHaveBeenCalledWith({
      config: expect.objectContaining({
        workflow_key: "new-workflow",
        name: "New Workflow",
        phases: [
          expect.objectContaining({
            task_templates: [
              expect.objectContaining({
                goal_template: "Implement the requested work.",
              }),
            ],
          }),
        ],
      }),
    });
    expect(onChanged).toHaveBeenCalledWith("workflow-new");
  });

  it("updates against the latest version and fails closed for unknown actions", async () => {
    await render("edit", {
      workflow_update: "supported",
      workflow_publish: "unsupported",
      workflow_archive: "unknown",
    });
    expect(
      button(container, "panels.teamsPanels.workflows.editor.publishAction")
        .disabled,
    ).toBe(true);
    expect(
      button(container, "panels.teamsPanels.workflows.editor.archiveAction")
        .disabled,
    ).toBe(true);
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.saveAction",
      ).click();
      await Promise.resolve();
    });
    expect(workflowApi.updateRuntimeTeamWorkflow).toHaveBeenCalledWith(
      workflow.id,
      {
        expected_version: workflow.latest_version,
        config,
      },
    );

    expect(workflowApi.publishRuntimeTeamWorkflow).not.toHaveBeenCalled();
  });

  it("publishes the latest workflow version when supported", async () => {
    await render("edit", {
      workflow_publish: "supported",
      workflow_update: "unsupported",
    });
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.publishAction",
      ).click();
      await Promise.resolve();
    });
    expect(workflowApi.publishRuntimeTeamWorkflow).toHaveBeenCalledWith(
      workflow.id,
      {
        expected_version: workflow.latest_version,
        version: workflow.latest_version,
      },
    );
  });

  it("clones the selected immutable version and uses CAS conflict codes", async () => {
    const oldVersion = { ...version, id: "workflow-version-2", version: 2 };
    await render(
      "clone",
      {
        workflow_clone: "supported",
        workflow_update: "unsupported",
      },
      vi.fn(),
      oldVersion,
    );
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.cloneAction",
      ).click();
      await Promise.resolve();
    });
    expect(workflowApi.cloneRuntimeTeamWorkflow).toHaveBeenCalledWith(
      workflow.id,
      {
        workflow_key: "base-workflow-copy",
        name: "Base Workflow copy",
        description: "A valid draft.",
        source_version: 2,
      },
    );

    workflowApi.updateRuntimeTeamWorkflow.mockRejectedValue(
      new RuntimeApiError(409, {
        code: "TEAM_WORKFLOW_VERSION_CONFLICT",
        error: "Team Workflow version conflict",
      }),
    );
    await render("edit", {
      workflow_update: "supported",
      workflow_archive: "supported",
    });
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.saveAction",
      ).click();
      await Promise.resolve();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.workflows.editor.reloadLatest",
    );
  });

  it("confirms and archives drafts", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const onChanged = await render("edit", {
      workflow_archive: "supported",
      workflow_update: "unsupported",
    });
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.archiveAction",
      ).click();
      await Promise.resolve();
    });
    expect(window.confirm).toHaveBeenCalledWith(
      "panels.teamsPanels.workflows.editor.archiveConfirm",
    );
    expect(workflowApi.archiveRuntimeTeamWorkflow).toHaveBeenCalledWith(
      workflow.id,
    );
    expect(onChanged).toHaveBeenCalledWith(workflow.id);
  });

  it("keeps at least one phase and task while supporting add/remove", async () => {
    await render("create", { workflow_create: "supported" });
    const removePhaseButtons = Array.from(
      container.querySelectorAll("button"),
    ).filter((candidate) =>
      candidate.textContent?.includes(
        "panels.teamsPanels.workflows.editor.removePhase",
      ),
    );
    expect(removePhaseButtons).toHaveLength(1);
    expect(removePhaseButtons[0].disabled).toBe(true);

    await act(async () => {
      button(container, "panels.teamsPanels.workflows.editor.addPhase").click();
    });
    expect(
      container.querySelector("#team-workflow-phase-1-key"),
    ).not.toBeNull();
    const removablePhases = Array.from(
      container.querySelectorAll("button"),
    ).filter((candidate) =>
      candidate.textContent?.includes(
        "panels.teamsPanels.workflows.editor.removePhase",
      ),
    );
    expect(removablePhases.every((candidate) => !candidate.disabled)).toBe(
      true,
    );
    await act(async () => removablePhases[1].click());
    expect(container.querySelector("#team-workflow-phase-1-key")).toBeNull();

    const removeTask = Array.from(container.querySelectorAll("button")).find(
      (candidate) =>
        candidate.textContent?.includes(
          "panels.teamsPanels.workflows.editor.removeTask",
        ),
    );
    expect(removeTask?.disabled).toBe(true);
    await act(async () => {
      button(container, "panels.teamsPanels.workflows.editor.addTask").click();
    });
    const taskRemovers = Array.from(
      container.querySelectorAll("button"),
    ).filter((candidate) =>
      candidate.textContent?.includes(
        "panels.teamsPanels.workflows.editor.removeTask",
      ),
    );
    expect(taskRemovers).toHaveLength(2);
    expect(taskRemovers.every((candidate) => !candidate.disabled)).toBe(true);
    await act(async () => taskRemovers[1].click());
    expect(
      container.querySelector("#team-workflow-phase-0-task-1-task-key"),
    ).toBeNull();
  });

  it("does not archive if confirmation is declined", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(false);
    await render("edit", {
      workflow_archive: "supported",
    });
    await act(async () => {
      button(
        container,
        "panels.teamsPanels.workflows.editor.archiveAction",
      ).click();
    });
    expect(workflowApi.archiveRuntimeTeamWorkflow).not.toHaveBeenCalled();
  });
});
