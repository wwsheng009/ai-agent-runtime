import { act } from "react";
import { describe, expect, it, afterEach, beforeEach, vi } from "vitest";
import { RuntimeApiError } from "@/api/runtime/shared";
import type { RuntimeTeamRun } from "@/types/runtime";
import { container, draftRun, render, setupRuntimeTeamRunsTest, cleanupRuntimeTeamRunsTest } from "./runtime-team-runs-view.test-support";
const mocks = vi.hoisted(() => ({
  createRuntimeSession: vi.fn(),
  createRuntimeTeamRunDraft: vi.fn(),
  getRuntimeTeamRun: vi.fn(),
  getRuntimeTeamRunBudget: vi.fn(),
  getRuntimeTeamRunPreflight: vi.fn(),
  listRuntimeTeamRunAttempts: vi.fn(),
  listRuntimeTeamRunEvents: vi.fn(),
  listRuntimeTeamRunTasks: vi.fn(),
  listRuntimeTeamRunWorkers: vi.fn(),
  listRuntimeTeamRunGates: vi.fn(),
  previewRuntimeTeamPrompt: vi.fn(),
  startRuntimeTeamRun: vi.fn(),
  streamRuntimeTeamEvents: vi.fn(),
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

beforeEach(() => setupRuntimeTeamRunsTest(mocks));
afterEach(cleanupRuntimeTeamRunsTest);


describe("RuntimeTeamRunsView", () => {
  it("renders Start only when the server advertises run_start", async () => {
    await render("unsupported");

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.startUnsupported",
    );
    expect(
      Array.from(container.querySelectorAll("button")).some(
        (button) => button.textContent === "panels.teamsPanels.runs.start",
      ),
    ).toBe(false);
  });

  it("starts a draft with the current version and an idempotency key", async () => {
    await render("supported");

    expect(mocks.getRuntimeTeamRunPreflight).toHaveBeenCalledWith(
      "run-draft-1",
      { signal: expect.any(AbortSignal) },
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.workerSessionLivenessUnsupported",
    );
    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton).toBeDefined();
    expect(startButton?.disabled).toBe(false);

    await act(async () => {
      startButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(mocks.startRuntimeTeamRun).toHaveBeenCalledWith(
      "run-draft-1",
      { expected_version: 7 },
      {
        idempotencyKey: expect.stringMatching(
          /^web-team-run-start-run-draft-1-/,
        ),
      },
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.runs.startUnsupported",
    );
  });

  it("shows the immutable Template revision binding", async () => {
    const plannedRun: RuntimeTeamRun = {
      ...draftRun,
      plan_content_hash: "plan-content-hash",
      template_id: "template-1",
      template_version: 2,
      template_revision_id: "template-revision-2",
      template_content_hash: "template-content-hash",
    };
    await render(
      "unsupported",
      "supported",
      "/workspace?team_view=runs",
      "unsupported",
      plannedRun,
    );

    const binding = container.querySelector(
      '[aria-labelledby="team-run-plan-binding-title"]',
    );
    expect(binding).not.toBeNull();
    expect(binding?.textContent).toContain("planBindingTitle");
    expect(binding?.textContent).toContain("planBindingBoundary");
    expect(binding?.textContent).toContain("plan-content-hash");
    expect(binding?.textContent).toContain("template-1");
    expect(binding?.textContent).toContain("template-revision-2");
    expect(binding?.textContent).toContain("template-content-hash");
  });

  it("does not imply a binding for a standalone Run snapshot", async () => {
    await render("unsupported");

    expect(
      container.querySelector(
        '[aria-labelledby="team-run-plan-binding-title"]',
      ),
    ).toBeNull();
  });

  it.each([404, 410])("replaces a missing linked Run (%i) with the first listed Run", async (status) => {
    mocks.getRuntimeTeamRun.mockRejectedValueOnce(
      new RuntimeApiError(status, { error: "missing" }, new Headers()),
    );
    await render("unsupported", "unsupported", "/workspace?team_view=runs&team_run_id=gone");

    const params = container.querySelector('[data-testid="team-run-search"]')?.textContent;
    expect(params).toContain(`team_run_id=${draftRun.id}`);
    expect(container.textContent).not.toContain("runs.linkedRunUnavailable");
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
  });

  it("does not select a mismatched link response and retries only on request", async () => {
    const target = { ...draftRun, id: "linked-run", goal: "Retry succeeded" };
    let resolveRetry!: () => void;
    mocks.getRuntimeTeamRun.mockResolvedValueOnce({ run: draftRun })
      .mockImplementationOnce(() => new Promise((resolve) => {
        resolveRetry = () => resolve({ run: target });
      }));
    await render("unsupported", "unsupported", "/workspace?team_view=runs&team_run_id=linked-run");
    const alert = container.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain("runs.linkedRunUnavailable");
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
    await act(async () => alert!.querySelector("button")!.click());
    expect(container.textContent).toContain("runs.loadingLinkedRun");
    expect(container.textContent).not.toContain("runs.linkedRunUnavailable");
    await act(async () => resolveRetry());
    expect(container.textContent).toContain(target.goal);
    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
  });

  it("selects the newly created Run after the wizard completes", async () => {
    const created = { ...draftRun, id: "created-from-wizard" };
    mocks.createRuntimeSession
      .mockResolvedValueOnce({ session: { id: "session-1" } })
      .mockResolvedValueOnce({ session: { id: "session-2" } });
    mocks.createRuntimeTeamRunDraft.mockResolvedValueOnce({ run: created });
    await render(
      "unsupported",
      "unsupported",
      `/workspace?team_view=runs&team_run_id=${draftRun.id}`,
      "unsupported",
      draftRun,
      { run_draft_create: "supported" },
    );
    const openWizard = Array.from(container.querySelectorAll("button")).find(
      (item) => item.textContent === "panels.teamsPanels.studio.wizard.open",
    );
    await act(async () => openWizard!.click());
    const goal = container.querySelector("textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!
        .set!.call(goal, "Verify this plan");
      goal.dispatchEvent(new Event("input", { bubbles: true }));
    });
    for (const step of ["next", "next", "create"]) {
      const button = Array.from(container.querySelectorAll("button")).find(
        (item) => item.textContent === `panels.teamsPanels.studio.wizard.${step}`,
      );
      await act(async () => button!.click());
    }
    expect(mocks.createRuntimeTeamRunDraft).toHaveBeenCalledTimes(1);
    const params = container.querySelector('[data-testid="team-run-search"]')?.textContent;
    expect(params).toContain(`team_run_id=${created.id}`);
    expect(params).toContain("team_scope=workspace");
    expect(container.textContent).not.toContain("studio.wizard.title");
  });
});
