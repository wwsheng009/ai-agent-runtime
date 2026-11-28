import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  createRuntimeTeamRunDraft: vi.fn(),
  listRuntimeTeamPlanRevisions: vi.fn(),
  listRuntimeTeamPlans: vi.fn(),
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
      values ? `${key} ${Object.values(values).join(" ")}` : key,
  }),
}));

import type {
  RuntimeTeamPlan,
  RuntimeTeamPlanRevision,
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
} from "@/types/runtime";

import { TeamStudioPanel } from "./team-studio-panel";

const createdRun = {
  id: "run-created-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Review the change",
  status: "draft",
  phase: "draft",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "checksum",
  version: 1,
  event_seq: 0,
  summary_state: "not_applicable",
  created_at: "2026-11-22T12:00:00Z",
} satisfies RuntimeTeamRun;

const publishedPlan = {
  id: "plan-published-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  blueprint_definition_id: "blueprint-1",
  blueprint_version: 2,
  goal: "Ship the published workflow",
  status: "compiled",
  latest_revision: 2,
  created_at: "2026-11-22T12:00:00Z",
  updated_at: "2026-11-22T12:00:00Z",
} satisfies RuntimeTeamPlan;

const publishedRevisionOne = {
  id: "plan-revision-1",
  plan_id: publishedPlan.id,
  revision: 1,
  content_hash: "hash-revision-one",
} as RuntimeTeamPlanRevision;

const publishedRevisionTwo = {
  id: "plan-revision-2",
  plan_id: publishedPlan.id,
  revision: 2,
  content_hash: "hash-revision-two",
} as RuntimeTeamPlanRevision;

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function setInputValue(input: HTMLInputElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLInputElement.prototype,
    "value",
  )?.set;
  setter?.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

function findLabeledInput(
  container: HTMLElement,
  labelPart: string,
  occurrence = 0,
): HTMLInputElement {
  const inputs = Array.from(container.querySelectorAll("label"))
    .filter((label) => label.textContent?.includes(labelPart))
    .map((label) => label.querySelector("input"))
    .filter((input): input is HTMLInputElement => input !== null);
  const input = inputs[occurrence];
  if (!input) {
    throw new Error(`input with label ${labelPart} not found`);
  }
  return input;
}

function findLabeledSelect(
  container: HTMLElement,
  labelPart: string,
  occurrence = 0,
): HTMLSelectElement {
  const selects = Array.from(container.querySelectorAll("label"))
    .filter((label) => label.textContent?.includes(labelPart))
    .map((label) => label.querySelector("select"))
    .filter((select): select is HTMLSelectElement => select !== null);
  const select = selects[occurrence];
  if (!select) {
    throw new Error(`select with label ${labelPart} not found`);
  }
  return select;
}

function setSelectValue(select: HTMLSelectElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLSelectElement.prototype,
    "value",
  )?.set;
  setter?.call(select, value);
  select.dispatchEvent(new Event("change", { bubbles: true }));
}

function findLabeledCheckbox(
  container: HTMLElement,
  labelPart: string,
): HTMLInputElement {
  const label = Array.from(container.querySelectorAll("label")).find(
    (candidate) => candidate.textContent?.includes(labelPart),
  );
  const checkbox = label?.querySelector('input[type="checkbox"]');
  if (!(checkbox instanceof HTMLInputElement)) {
    throw new Error(`checkbox with label ${labelPart} not found`);
  }
  return checkbox;
}

function setCheckboxValue(checkbox: HTMLInputElement, checked: boolean): void {
  if (checkbox.checked !== checked) {
    checkbox.click();
  }
}

describe("TeamStudioPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.createRuntimeTeamRunDraft.mockReset();
    mocks.listRuntimeTeamPlanRevisions.mockReset();
    mocks.listRuntimeTeamPlans.mockReset();
    mocks.listRuntimeTeamPlans.mockResolvedValue({
      plans: [],
      count: 0,
    });
    mocks.listRuntimeTeamPlanRevisions.mockResolvedValue({
      plan_id: "",
      revisions: [],
      count: 0,
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  function render(
    capabilities: RuntimeTeamProductCapabilities = {
      run_draft_create: "supported",
    },
    onCreated = vi.fn(),
  ) {
    act(() => {
      root.render(
        <TeamStudioPanel
          capabilities={capabilities}
          onCancel={() => undefined}
          onCreated={onCreated}
        />,
      );
    });
    return onCreated;
  }

  function createButton(): HTMLButtonElement {
    const button = Array.from(container.querySelectorAll("button")).find(
      (candidate) =>
        candidate.textContent === "panels.teamsPanels.studio.create",
    );
    if (!(button instanceof HTMLButtonElement)) {
      throw new Error("Team Studio create button not found");
    }
    return button;
  }

  it("does not expose draft creation when the Runtime capability is unsupported", () => {
    render({ run_draft_create: "unsupported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.unsupported",
    );
    expect(
      Array.from(container.querySelectorAll("button")).some(
        (button) => button.textContent === "panels.teamsPanels.studio.create",
      ),
    ).toBe(false);
    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();
  });

  it("keeps each member role and profile in the same two-column row", async () => {
    render();
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });

    const roleInput = findLabeledInput(
      container,
      "panels.teamsPanels.studio.role",
    );
    const profileInput = findLabeledInput(
      container,
      "panels.teamsPanels.studio.profile",
    );
    const roleProfileRow = roleInput.closest(
      '[data-testid^="team-studio-member-role-profile-"]',
    );

    expect(roleProfileRow).toBeInstanceOf(HTMLDivElement);
    expect(
      profileInput.closest('[data-testid^="team-studio-member-role-profile-"]'),
    ).toBe(roleProfileRow);
    expect(roleProfileRow?.className).toContain("grid-cols-2");
    expect(roleProfileRow?.className).not.toContain("sm:grid-cols-2");
  });

  it("validates the goal and graph references before sending a request", async () => {
    render();
    const goalInput = container.querySelector("input");
    expect(goalInput).toBeInstanceOf(HTMLInputElement);

    await act(async () => {
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.validation.goal",
    );
    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Review the change");
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.priority"),
        "1.5",
      );
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.validation.taskPriority task-1",
    );
    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();

    await act(async () => {
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.priority"),
        "0",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.assignee"),
        "missing-member",
      );
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.validation.unknownAssignee task-1 missing-member",
    );
    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();
  });

  it("rejects dependency cycles before sending a request", async () => {
    render();
    const goalInput = container.querySelector("input");
    expect(goalInput).toBeInstanceOf(HTMLInputElement);

    const addDependencyButton = Array.from(
      container.querySelectorAll("button"),
    ).find(
      (button) =>
        button.textContent === "panels.teamsPanels.studio.addDependency",
    );
    expect(addDependencyButton).toBeInstanceOf(HTMLButtonElement);

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Reject cyclic graph");
      (addDependencyButton as HTMLButtonElement).dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
      await Promise.resolve();
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.taskIdField", 1),
        "task-1",
      );
      setInputValue(
        findLabeledInput(
          container,
          "panels.teamsPanels.studio.dependsOnField",
          1,
        ),
        "task-2",
      );
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.validation.dependencyCycle",
    );
    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();
  });

  it("persists a two-member graph snapshot with an idempotency key", async () => {
    mocks.createRuntimeTeamRunDraft.mockResolvedValueOnce({ run: createdRun });
    const onCreated = render();
    const goalInput = container.querySelector("input");
    expect(goalInput).toBeInstanceOf(HTMLInputElement);

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Review the change");
      setSelectValue(
        findLabeledSelect(container, "panels.teamsPanels.studio.difficulty"),
        "hard",
      );
      setSelectValue(
        findLabeledSelect(container, "panels.teamsPanels.studio.taskType"),
        "security",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.capabilities"),
        "review, documentation",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.priority"),
        "7",
      );
      setInputValue(
        findLabeledInput(
          container,
          "panels.teamsPanels.studio.difficultyRationale",
        ),
        "Requires cross-team security review.",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.inputs"),
        "spec.md, security notes",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.readPaths"),
        "docs, src",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.writePaths"),
        "docs/review.md",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.deliverables"),
        "review report, risk list",
      );
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(mocks.createRuntimeTeamRunDraft).toHaveBeenCalledTimes(1);
    const [request, options] = mocks.createRuntimeTeamRunDraft.mock.calls[0];
    expect(request).toEqual({
      goal: "Review the change",
      config: {
        strategy: "manual",
        members: [
          {
            id: "member-1",
            name: "Reviewer",
            role: "reviewer",
            profile: "reviewer",
            capabilities: ["review", "documentation"],
            session_id: "",
            state: "idle",
          },
          {
            id: "member-2",
            name: "Implementer",
            role: "implementer",
            profile: "implementer",
            capabilities: [],
            session_id: "",
            state: "idle",
          },
        ],
        tasks: [
          {
            id: "task-1",
            title: "Review the scope",
            goal: "Review the requested change and report constraints.",
            assignee: "member-1",
            priority: 7,
            difficulty: "hard",
            difficulty_rationale: "Requires cross-team security review.",
            task_type: "security",
            task_subject: "scope review",
            inputs: ["spec.md", "security notes"],
            read_paths: ["docs", "src"],
            write_paths: ["docs/review.md"],
            deliverables: ["review report", "risk list"],
          },
          {
            id: "task-2",
            title: "Implement the change",
            goal: "Implement the change after the review is complete.",
            assignee: "member-2",
            priority: 0,
            difficulty: "normal",
            difficulty_rationale: "",
            task_type: "implement",
            task_subject: "requested change",
            inputs: [],
            read_paths: [],
            write_paths: [],
            deliverables: [],
          },
        ],
        dependencies: [{ task_id: "task-2", depends_on: "task-1" }],
        policy: {
          collaboration: { mailbox_broadcast_allowed: true },
          quality: {
            require_evidence_for_completion: true,
            review_required_for_code_changes: true,
            test_required_when_applicable: true,
          },
          failure_handling: { max_retries: 1 },
        },
        preferences: {
          execution: {
            mode: "dependency_aware_parallel",
            max_concurrency: 4,
            max_writers: 2,
          },
          planning: { planning_depth: "standard" },
          model: { reasoning_effort: "medium" },
          output: { detail_level: "normal" },
        },
      },
    });
    expect(options).toEqual({
      idempotencyKey: expect.stringMatching(/^web-team-run-draft-/),
      signal: expect.any(AbortSignal),
    });
    expect(onCreated).toHaveBeenCalledWith(createdRun);
  });

  it("adds only the selected immutable Plan binding to a draft request", async () => {
    mocks.listRuntimeTeamPlans.mockResolvedValueOnce({
      plans: [publishedPlan],
      count: 1,
    });
    mocks.listRuntimeTeamPlanRevisions.mockResolvedValueOnce({
      plan_id: publishedPlan.id,
      revisions: [publishedRevisionTwo, publishedRevisionOne],
      count: 2,
    });
    mocks.createRuntimeTeamRunDraft.mockResolvedValueOnce({ run: createdRun });
    render();

    const goalInput = container.querySelector("input");
    expect(goalInput).toBeInstanceOf(HTMLInputElement);
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Use a published Plan");
      setSelectValue(
        findLabeledSelect(
          container,
          "panels.teamsPanels.studio.planBindingPlan",
        ),
        publishedPlan.id,
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    const revisionSelect = findLabeledSelect(
      container,
      "panels.teamsPanels.studio.planBindingRevision",
    );
    expect(revisionSelect.value).toBe("2");

    await act(async () => {
      setSelectValue(revisionSelect, "1");
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(mocks.createRuntimeTeamRunDraft).toHaveBeenCalledTimes(1);
    const [request] = mocks.createRuntimeTeamRunDraft.mock.calls[0];
    expect(request).toMatchObject({
      plan_id: publishedPlan.id,
      plan_revision: 1,
      goal: "Use a published Plan",
    });
    expect(request).not.toHaveProperty("definition_id");
    expect(request).not.toHaveProperty("expected_definition_version");
  });

  it("keeps policy constraints distinct from editable Run preferences", async () => {
    mocks.createRuntimeTeamRunDraft.mockResolvedValueOnce({ run: createdRun });
    render();
    const goalInput = container.querySelector("input");
    expect(goalInput).toBeInstanceOf(HTMLInputElement);

    await act(async () => {
      setInputValue(
        goalInput as HTMLInputElement,
        "Configure policy and defaults",
      );
      setCheckboxValue(
        findLabeledCheckbox(
          container,
          "panels.teamsPanels.studio.policyReview",
        ),
        false,
      );
      setSelectValue(
        findLabeledSelect(container, "panels.teamsPanels.studio.executionMode"),
        "sequential",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.maxConcurrency"),
        "6",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.maxWriters"),
        "3",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.tokenBudget"),
        "12000",
      );
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    const [request] = mocks.createRuntimeTeamRunDraft.mock.calls[0];
    expect(request.config.policy.quality.review_required_for_code_changes).toBe(
      false,
    );
    expect(request.config.preferences).toEqual({
      execution: {
        mode: "sequential",
        max_concurrency: 6,
        max_writers: 3,
      },
      planning: { planning_depth: "standard" },
      model: { reasoning_effort: "medium" },
      budget: { token_budget: 12000 },
      output: { detail_level: "normal" },
    });
  });

  it("rejects inconsistent writer and concurrency preferences before creating", async () => {
    render();
    const goalInput = container.querySelector("input");
    expect(goalInput).toBeInstanceOf(HTMLInputElement);

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Invalid settings");
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.maxConcurrency"),
        "2",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.maxWriters"),
        "3",
      );
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.validation.maxWriters",
    );
    expect(mocks.createRuntimeTeamRunDraft).not.toHaveBeenCalled();
  });

  it("reuses the key for a retry and starts a fresh key after success", async () => {
    mocks.createRuntimeTeamRunDraft
      .mockRejectedValueOnce(new Error("temporary network failure"))
      .mockResolvedValueOnce({ run: createdRun })
      .mockResolvedValueOnce({ run: { ...createdRun, id: "run-created-2" } })
      .mockResolvedValueOnce({ run: { ...createdRun, id: "run-created-3" } });
    render();
    const goalInput = container.querySelector("input");
    expect(goalInput).toBeInstanceOf(HTMLInputElement);

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Retry this draft");
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const firstKey =
      mocks.createRuntimeTeamRunDraft.mock.calls[0]?.[1].idempotencyKey;

    await act(async () => {
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const retryKey =
      mocks.createRuntimeTeamRunDraft.mock.calls[1]?.[1].idempotencyKey;

    expect(retryKey).toBe(firstKey);

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Create another draft");
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const nextKey =
      mocks.createRuntimeTeamRunDraft.mock.calls[2]?.[1].idempotencyKey;

    expect(nextKey).not.toBe(firstKey);

    await act(async () => {
      setInputValue(goalInput as HTMLInputElement, "Retry this draft");
      createButton().dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const afterSuccessKey =
      mocks.createRuntimeTeamRunDraft.mock.calls[3]?.[1].idempotencyKey;

    expect(afterSuccessKey).not.toBe(firstKey);
  });
});
