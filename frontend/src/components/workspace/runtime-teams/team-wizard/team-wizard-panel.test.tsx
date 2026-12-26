import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { RuntimeApiError } from "@/api/runtime/shared";

const mocks = vi.hoisted(() => ({
  createRuntimeTeamRunDraft: vi.fn(),
  createRuntimeSession: vi.fn(),
  deleteRuntimeSession: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  ...mocks,
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values ? key + " " + Object.values(values).join(" ") : key,
  }),
}));

import { TeamWizardPanel } from "./team-wizard-panel";

type ActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

let container: HTMLDivElement;
let root: Root;

function renderWizard(options: {
  onCreated?: (run: unknown) => void;
  onAdvanced?: (seed: unknown) => void;
  capabilities?: Record<string, string>;
} = {}) {
  const onCreated = options.onCreated ?? (() => undefined);
  const onAdvanced = options.onAdvanced ?? (() => undefined);
  act(() => {
    root.render(
      <TeamWizardPanel
        capabilities={(options.capabilities ?? {
          run_draft_create: "supported",
        }) as never}
        onAdvanced={onAdvanced as never}
        onCancel={() => undefined}
        onCreated={onCreated as never}
      />,
    );
  });
}

function buttonByText(text: string): HTMLButtonElement {
  const button = Array.from(container.querySelectorAll("button")).find(
    (candidate) => candidate.textContent?.trim() === text,
  );
  if (!(button instanceof HTMLButtonElement)) {
    throw new Error(`button ${text} not found`);
  }
  return button;
}

function click(button: HTMLButtonElement) {
  act(() => button.click());
}

function setGoal(value: string) {
  const textarea = container.querySelector("textarea");
  if (!(textarea instanceof HTMLTextAreaElement)) {
    throw new Error("goal textarea not found");
  }
  const setter = Object.getOwnPropertyDescriptor(
    HTMLTextAreaElement.prototype,
    "value",
  )?.set;
  act(() => {
    setter?.call(textarea, value);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const NEXT = "panels.teamsPanels.studio.wizard.next";
const BACK = "panels.teamsPanels.studio.wizard.back";
const CREATE = "panels.teamsPanels.studio.wizard.create";

describe("TeamWizardPanel", () => {
  beforeEach(() => {
    (globalThis as ActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.createRuntimeTeamRunDraft.mockReset();
    mocks.deleteRuntimeSession.mockReset().mockResolvedValue({
      deleted: true,
      id: "deleted-session",
    });
    // 向导会给每个未绑定会话的队友新建运行时会话，这里返回递增的会话 id。
    mocks.createRuntimeSession.mockReset();
    mocks.createRuntimeSession.mockImplementation(
      async (body: { user_id?: string }) => ({
        session: { id: `session-wizard-${mocks.createRuntimeSession.mock.calls.length}`, ...body },
      }),
    );
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  it("blocks the first step until a goal is provided", () => {
    renderWizard();
    click(buttonByText(NEXT));
    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.wizard.validation.goal",
    );
  });

  it("creates a run draft from the selected template after three steps", async () => {
    mocks.createRuntimeTeamRunDraft.mockResolvedValue({
      run: { id: "run-wizard-1" },
    });
    const onCreated = vi.fn();
    renderWizard({ onCreated });

    setGoal("Deliver the wizard flow");
    click(buttonByText(NEXT));
    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.wizard.steps.members.title",
    );
    click(buttonByText(NEXT));
    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.wizard.steps.tasks.title",
    );
    await act(async () => {
      buttonByText(CREATE).click();
    });

    expect(mocks.createRuntimeTeamRunDraft).toHaveBeenCalledTimes(1);
    const [request, callOptions] = mocks.createRuntimeTeamRunDraft.mock
      .calls[0] as [Record<string, unknown>, { idempotencyKey: string }];
    expect(request.goal).toBe("Deliver the wizard flow");
    const config = request.config as {
      members: { id: string; name: string; session_id: string }[];
      tasks: { id: string; assignee: string }[];
      dependencies: { task_id: string; depends_on: string }[];
    };
    expect(config.members).toHaveLength(2);
    // 每个队友都必须带上新建的运行时会话，否则服务端预检会阻塞启动。
    expect(mocks.createRuntimeSession).toHaveBeenCalledTimes(2);
    expect(config.members.every((member) => member.session_id.trim() !== "")).toBe(
      true,
    );
    expect(config.tasks).toHaveLength(2);
    expect(config.dependencies).toEqual([
      { task_id: "task-2", depends_on: "task-1" },
    ]);
    expect(callOptions.idempotencyKey).toContain("web-team-run-draft-");
    expect(onCreated).toHaveBeenCalledWith({ id: "run-wizard-1" });
  });

  it("hands the drafted seed to advanced mode instead of creating", () => {
    const onAdvanced = vi.fn();
    renderWizard({ onAdvanced });
    setGoal("Review the migration");
    click(
      buttonByText("panels.teamsPanels.studio.wizard.advanced"),
    );
    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();
    const seed = onAdvanced.mock.calls[0][0] as {
      goal: string;
      members: unknown[];
      tasks: unknown[];
    };
    expect(seed.goal).toBe("Review the migration");
    expect(seed.members).toHaveLength(2);
    expect(seed.tasks).toHaveLength(2);
  });

  it("cleans up already-created sessions when a later session provision fails", async () => {
    mocks.createRuntimeSession
      .mockResolvedValueOnce({ session: { id: "session-created-1" } })
      .mockRejectedValueOnce(new Error("session create failed"));
    renderWizard();
    setGoal("Fail the second member");
    click(buttonByText(NEXT));
    click(buttonByText(NEXT));
    await act(async () => {
      buttonByText(CREATE).click();
      await Promise.resolve();
    });

    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();
    expect(mocks.deleteRuntimeSession).toHaveBeenCalledWith("session-created-1");
    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.wizard.sessionProvisionFailed",
    );
  });

  it("reuses sessions and the draft key after a lost response", async () => {
    mocks.createRuntimeTeamRunDraft
      .mockRejectedValueOnce(new Error("response lost"))
      .mockResolvedValueOnce({ run: { id: "replayed" } });
    const onCreated = vi.fn();
    renderWizard({ onCreated });
    setGoal("Retry the draft");
    click(buttonByText(NEXT));
    click(buttonByText(NEXT));
    await act(async () => buttonByText(CREATE).click());
    expect(container.textContent).toContain("response lost");
    await act(async () => buttonByText(CREATE).click());
    expect(mocks.deleteRuntimeSession).not.toHaveBeenCalled();
    expect(mocks.createRuntimeSession).toHaveBeenCalledTimes(2);
    const calls = mocks.createRuntimeTeamRunDraft.mock.calls;
    expect(calls[1]).toEqual(calls[0]);
    expect(onCreated).toHaveBeenCalledWith({ id: "replayed" });
  });

  it("replaces rejected bindings after draft validation fails", async () => {
    mocks.createRuntimeTeamRunDraft
      .mockRejectedValueOnce(new RuntimeApiError(400, null))
      .mockResolvedValueOnce({ run: { id: "corrected" } });
    renderWizard();
    setGoal("Fail the draft");
    click(buttonByText(NEXT));
    click(buttonByText(NEXT));
    await act(async () => {
      buttonByText(CREATE).click();
      await Promise.resolve();
    });

    expect(mocks.deleteRuntimeSession.mock.calls).toEqual([
      ["session-wizard-1"],
      ["session-wizard-2"],
    ]);
    await act(async () => buttonByText(CREATE).click());
    expect(mocks.createRuntimeSession).toHaveBeenCalledTimes(4);
    const calls = mocks.createRuntimeTeamRunDraft.mock.calls;
    expect(calls[1][1].idempotencyKey).not.toBe(calls[0][1].idempotencyKey);
    expect(calls[1][0].config.members).toMatchObject([
      { session_id: "session-wizard-3" },
      { session_id: "session-wizard-4" },
    ]);
  });

  it("keeps temporary bindings out of advanced mode while rollback completes", async () => {
    let finishCleanup!: () => void;
    mocks.deleteRuntimeSession.mockReturnValueOnce(
      new Promise<void>((resolve) => {
        finishCleanup = resolve;
      }),
    );
    mocks.createRuntimeTeamRunDraft.mockRejectedValueOnce(
      new RuntimeApiError(422, null),
    );
    const onAdvanced = vi.fn();
    renderWizard({ onAdvanced });
    setGoal("Roll back before switching modes");
    click(buttonByText(NEXT));
    click(buttonByText(NEXT));
    await act(async () => buttonByText(CREATE).click());
    expect(mocks.deleteRuntimeSession).toHaveBeenCalledTimes(2);

    expect(buttonByText(BACK).disabled).toBe(true);
    expect(buttonByText("panels.teamsPanels.studio.wizard.advanced").disabled).toBe(true);
    await act(async () => finishCleanup());
    click(buttonByText("panels.teamsPanels.studio.wizard.advanced"));
    expect(onAdvanced.mock.calls[0][0].members).toMatchObject([
      { session_id: "" },
      { session_id: "" },
    ]);
  });

  it("isolates an edited draft from a submission whose outcome is unknown", async () => {
    mocks.createRuntimeTeamRunDraft
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockResolvedValueOnce({ run: { id: "changed" } });
    renderWizard();
    setGoal("Change the plan");
    click(buttonByText(NEXT));
    click(buttonByText(NEXT));
    await act(async () => buttonByText(CREATE).click());
    click(buttonByText("panels.teamsPanels.studio.wizard.addTask"));
    await act(async () => buttonByText(CREATE).click());

    const [first, changed] = mocks.createRuntimeTeamRunDraft.mock.calls;
    expect(changed[1].idempotencyKey).not.toBe(first[1].idempotencyKey);
    expect(mocks.createRuntimeSession).toHaveBeenCalledTimes(4);
    expect(mocks.deleteRuntimeSession).not.toHaveBeenCalled();
  });

  it("adds and removes task cards, chaining dependencies by order", async () => {
    mocks.createRuntimeTeamRunDraft.mockResolvedValue({
      run: { id: "run-wizard-2" },
    });
    renderWizard();
    setGoal("Reorder the plan");
    click(buttonByText(NEXT));
    click(buttonByText(NEXT));

    click(buttonByText("panels.teamsPanels.studio.wizard.addTask"));
    const removeTaskButtons = Array.from(
      container.querySelectorAll('button[aria-label^="panels.teamsPanels.studio.wizard.removeTask"]'),
    );
    expect(removeTaskButtons).toHaveLength(3);
    act(() => (removeTaskButtons[0] as HTMLButtonElement).click());

    await act(async () => {
      buttonByText(CREATE).click();
    });
    const [request] = mocks.createRuntimeTeamRunDraft.mock.calls[0] as [
      {
        config: {
          tasks: { id: string }[];
          dependencies: { task_id: string; depends_on: string }[];
        };
      },
    ];
    expect(request.config.tasks.map((task) => task.id)).toEqual([
      "task-2",
      "task-3",
    ]);
    expect(request.config.dependencies).toEqual([
      { task_id: "task-3", depends_on: "task-2" },
    ]);
  });

  it("lets the second step go back without losing the goal", () => {
    renderWizard();
    setGoal("Keep the goal");
    click(buttonByText(NEXT));
    click(buttonByText(BACK));
    const textarea = container.querySelector("textarea");
    expect((textarea as HTMLTextAreaElement).value).toBe("Keep the goal");
  });
});
