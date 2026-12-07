import { act } from "react";
import { describe, expect, it, afterEach, beforeEach, vi } from "vitest";
import type { RuntimeTeamRun } from "@/types/runtime";
import { container, draftRun, render, setupRuntimeTeamRunsTest, cleanupRuntimeTeamRunsTest } from "./runtime-team-runs-view.test-support";
const mocks = vi.hoisted(() => ({
  getRuntimeTeamRun: vi.fn(),
  getRuntimeTeamRunBudget: vi.fn(),
  getRuntimeTeamRunPreflight: vi.fn(),
  listRuntimeTeamRunAttempts: vi.fn(),
  listRuntimeTeamRunEvents: vi.fn(),
  listRuntimeTeamRunTasks: vi.fn(),
  listRuntimeTeamRunTeammates: vi.fn(),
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

  it("shows the immutable Plan and Blueprint revision binding", async () => {
    const plannedRun: RuntimeTeamRun = {
      ...draftRun,
      plan_id: "plan-1",
      plan_revision: 3,
      plan_revision_id: "plan-revision-3",
      plan_content_hash: "plan-content-hash",
      blueprint_definition_id: "blueprint-1",
      blueprint_version: 2,
      blueprint_revision_id: "blueprint-revision-2",
      blueprint_content_hash: "blueprint-content-hash",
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
    expect(binding?.textContent).toContain("plan-1");
    expect(binding?.textContent).toContain("3");
    expect(binding?.textContent).toContain("plan-revision-3");
    expect(binding?.textContent).toContain("plan-content-hash");
    expect(binding?.textContent).toContain("blueprint-1");
    expect(binding?.textContent).toContain("blueprint-revision-2");
    expect(binding?.textContent).toContain("blueprint-content-hash");
  });

  it("does not imply a Plan binding for a standalone Run snapshot", async () => {
    await render("unsupported");

    expect(
      container.querySelector(
        '[aria-labelledby="team-run-plan-binding-title"]',
      ),
    ).toBeNull();
  });

  it("auto-opens the wizard from a Plan link and clears the link on cancel", async () => {
    await render(
      "unsupported",
      "supported",
      "/workspace?team_view=runs&team_plan_id=plan-1&team_plan_revision=2",
      "unsupported",
      draftRun,
      { run_draft_create: "supported" },
    );

    expect(container.textContent).toContain(
      "panels.teamsPanels.studio.wizard.title",
    );
    expect(
      container.querySelector(
        'ol[aria-label="panels.teamsPanels.studio.wizard.stepperLabel"]',
      ),
    ).not.toBeNull();
    expect(container.textContent).toContain("team_plan_id=plan-1");

    const closeButton = container.querySelector(
      'button[aria-label="panels.teamsPanels.formDialog.close"]',
    );
    expect(closeButton).not.toBeNull();
    await act(async () => {
      closeButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(container.textContent).not.toContain("team_plan_id=plan-1");
    expect(container.textContent).not.toContain("team_plan_revision=2");
  });
});
