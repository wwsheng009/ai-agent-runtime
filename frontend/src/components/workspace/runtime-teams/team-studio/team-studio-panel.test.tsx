import { act } from "react";
import type { Root } from "react-dom/client";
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

import type { RuntimeTeamProductCapabilities } from "@/types/runtime";

import {
  cleanupTestHarness,
  createButton as findCreateButton,
  createTestHarness,
  createdRun,
  findLabeledCheckbox,
  findLabeledInput,
  findLabeledSelect,
  publishedPlan,
  publishedRevisionOne,
  publishedRevisionTwo,
  renderPanel,
  setCheckboxValue,
  setInputValue,
  setSelectValue,
} from "./team-studio-panel.test-utils";

describe("TeamStudioPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    const harness = createTestHarness();
    container = harness.container;
    root = harness.root;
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
    cleanupTestHarness(root, container);
  });

  function render(
    capabilities: RuntimeTeamProductCapabilities = {
      run_draft_create: "supported",
    },
    onCreated = vi.fn(),
  ) {
    return renderPanel(root, capabilities, onCreated);
  }

  function createButton(): HTMLButtonElement {
    return findCreateButton(container);
  }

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
      setInputValue(
        findLabeledInput(
          container,
          "panels.teamsPanels.studio.toolCallBudget",
        ),
        "500",
      );
      setInputValue(
        findLabeledInput(container, "panels.teamsPanels.studio.wallTimeBudget"),
        "3600",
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
      budget: {
        token_budget: 12000,
        tool_call_budget: 500,
        wall_time_seconds: 3600,
      },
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
