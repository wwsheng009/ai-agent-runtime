import { act } from "react";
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
      values ? key + " " + Object.values(values).join(" ") : key,
  }),
}));

import {
  cleanupTestHarness,
  createTestHarness,
  findLabeledInput,
  renderPanel,
} from "./team-studio-panel.test-utils";

describe("TeamStudioPanel rendering and capability", () => {
  let container: HTMLDivElement;
  let root: ReturnType<typeof createTestHarness>["root"];

  beforeEach(() => {
    const harness = createTestHarness();
    container = harness.container;
    root = harness.root;
    mocks.createRuntimeTeamRunDraft.mockReset();
    mocks.listRuntimeTeamPlanRevisions.mockReset();
    mocks.listRuntimeTeamPlans.mockReset();
    mocks.listRuntimeTeamPlans.mockResolvedValue({ plans: [], count: 0 });
    mocks.listRuntimeTeamPlanRevisions.mockResolvedValue({
      plan_id: "",
      revisions: [],
      count: 0,
    });
  });

  afterEach(() => cleanupTestHarness(root, container));
  it("does not expose draft creation when the Runtime capability is unsupported", () => {
    renderPanel(root, { run_draft_create: "unsupported" });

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
    renderPanel(root);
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


});
