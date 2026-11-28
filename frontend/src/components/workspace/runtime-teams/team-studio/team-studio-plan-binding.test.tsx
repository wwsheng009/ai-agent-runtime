import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import {
  afterEach,
  beforeEach,
  describe,
  expect,
  it,
  vi,
  type Mock,
} from "vitest";

const mocks = vi.hoisted(() => ({
  listRuntimeTeamPlanRevisions: vi.fn(),
  listRuntimeTeamPlans: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  ...mocks,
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
} from "@/types/runtime";

import {
  TeamStudioPlanBinding,
  type TeamStudioPlanBindingSelection,
  type TeamStudioPlanBindingStatus,
} from "./team-studio-plan-binding";

const planOne = {
  id: "plan-one",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  blueprint_definition_id: "blueprint-one",
  blueprint_version: 1,
  goal: "Plan one",
  status: "compiled",
  latest_revision: 1,
  created_at: "2026-11-22T12:00:00Z",
  updated_at: "2026-11-22T12:00:00Z",
} satisfies RuntimeTeamPlan;

const planTwo = {
  ...planOne,
  id: "plan-two",
  goal: "Plan two",
  latest_revision: 2,
} satisfies RuntimeTeamPlan;

function revision(
  planId: string,
  number: number,
): RuntimeTeamPlanRevision {
  return {
    id: `${planId}-revision-${number}`,
    plan_id: planId,
    revision: number,
    content_hash: `${planId}-hash-${number}`,
  } as RuntimeTeamPlanRevision;
}

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function setSelectValue(select: HTMLSelectElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLSelectElement.prototype,
    "value",
  )?.set;
  setter?.call(select, value);
  select.dispatchEvent(new Event("change", { bubbles: true }));
}

function findSelect(container: HTMLElement, labelPart: string): HTMLSelectElement {
  const select = Array.from(container.querySelectorAll("label"))
    .filter((label) => label.textContent?.includes(labelPart))
    .map((label) => label.querySelector("select"))
    .find((candidate): candidate is HTMLSelectElement => candidate !== null);
  if (!select) {
    throw new Error(`select with label ${labelPart} not found`);
  }
  return select;
}

async function flushEffects(): Promise<void> {
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
}

describe("TeamStudioPlanBinding", () => {
  let container: HTMLDivElement;
  let root: Root;
  let onSelectionChange: Mock<
    (selection: TeamStudioPlanBindingSelection) => void
  >;
  let onStatusChange: Mock<(status: TeamStudioPlanBindingStatus) => void>;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    onSelectionChange = vi.fn<(selection: TeamStudioPlanBindingSelection) => void>();
    onStatusChange = vi.fn<(status: TeamStudioPlanBindingStatus) => void>();
    mocks.listRuntimeTeamPlans.mockReset();
    mocks.listRuntimeTeamPlanRevisions.mockReset();
    mocks.listRuntimeTeamPlans.mockResolvedValue({
      plans: [planOne],
      count: 1,
    });
    mocks.listRuntimeTeamPlanRevisions.mockResolvedValue({
      plan_id: planOne.id,
      revisions: [revision(planOne.id, 1)],
      count: 1,
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  function renderBinding() {
    act(() => {
      root.render(
        <TeamStudioPlanBinding
          onSelectionChange={onSelectionChange}
          onStatusChange={onStatusChange}
        />,
      );
    });
  }

  it("loads only compiled Plans and reports the selected immutable revision", async () => {
    renderBinding();
    await act(async () => {
      await flushEffects();
    });

    expect(mocks.listRuntimeTeamPlans).toHaveBeenCalledWith({
      status: "compiled",
      signal: expect.any(AbortSignal),
    });

    await act(async () => {
      setSelectValue(
        findSelect(
          container,
          "panels.teamsPanels.studio.planBindingPlan",
        ),
        planOne.id,
      );
      await flushEffects();
    });

    expect(
      findSelect(
        container,
        "panels.teamsPanels.studio.planBindingRevision",
      ).value,
    ).toBe("1");
    expect(onSelectionChange).toHaveBeenLastCalledWith({
      planId: planOne.id,
      planRevision: 1,
    });
    expect(onStatusChange).toHaveBeenLastCalledWith({
      loading: false,
      error: null,
    });
  });

  it("keeps the standalone option usable when the Plan catalog fails", async () => {
    mocks.listRuntimeTeamPlans.mockRejectedValueOnce(
      new Error("catalog service unavailable"),
    );
    renderBinding();

    await act(async () => {
      await flushEffects();
    });

    expect(container.textContent).toContain("catalog service unavailable");
    const planSelect = findSelect(
      container,
      "panels.teamsPanels.studio.planBindingPlan",
    );
    expect(planSelect.disabled).toBe(false);
    expect(planSelect.value).toBe("");
    expect(
      findSelect(
        container,
        "panels.teamsPanels.studio.planBindingRevision",
      ).disabled,
    ).toBe(true);
    expect(mocks.listRuntimeTeamPlanRevisions).not.toHaveBeenCalled();
    expect(onSelectionChange).not.toHaveBeenCalled();
  });

  it("ignores a stale revision response after switching Plans", async () => {
    let resolveOne:
      | ((value: {
          plan_id: string;
          revisions: RuntimeTeamPlanRevision[];
          count: number;
        }) => void)
      | undefined;
    let resolveTwo:
      | ((value: {
          plan_id: string;
          revisions: RuntimeTeamPlanRevision[];
          count: number;
        }) => void)
      | undefined;
    mocks.listRuntimeTeamPlans.mockResolvedValueOnce({
      plans: [planOne, planTwo],
      count: 2,
    });
    mocks.listRuntimeTeamPlanRevisions.mockImplementation((planId: string) => {
      if (planId === planOne.id) {
        return new Promise((resolve) => {
          resolveOne = resolve;
        });
      }
      return new Promise((resolve) => {
        resolveTwo = resolve;
      });
    });

    renderBinding();
    await act(async () => {
      await flushEffects();
    });

    const planSelect = findSelect(
      container,
      "panels.teamsPanels.studio.planBindingPlan",
    );
    await act(async () => {
      setSelectValue(planSelect, planOne.id);
      setSelectValue(planSelect, planTwo.id);
      resolveTwo?.({
        plan_id: planTwo.id,
        revisions: [revision(planTwo.id, 2), revision(planTwo.id, 1)],
        count: 2,
      });
      await flushEffects();
    });

    expect(
      findSelect(
        container,
        "panels.teamsPanels.studio.planBindingRevision",
      ).value,
    ).toBe("2");
    expect(onSelectionChange).toHaveBeenLastCalledWith({
      planId: planTwo.id,
      planRevision: 2,
    });

    await act(async () => {
      resolveOne?.({
        plan_id: planOne.id,
        revisions: [revision(planOne.id, 1)],
        count: 1,
      });
      await flushEffects();
    });

    expect(
      findSelect(
        container,
        "panels.teamsPanels.studio.planBindingRevision",
      ).value,
    ).toBe("2");
    expect(onSelectionChange).toHaveBeenLastCalledWith({
      planId: planTwo.id,
      planRevision: 2,
    });
  });

  it("reports revision failures without preventing the standalone option", async () => {
    mocks.listRuntimeTeamPlanRevisions.mockRejectedValueOnce(
      new Error("revision service unavailable"),
    );
    renderBinding();
    await act(async () => {
      await flushEffects();
    });
    await act(async () => {
      setSelectValue(
        findSelect(
          container,
          "panels.teamsPanels.studio.planBindingPlan",
        ),
        planOne.id,
      );
      await flushEffects();
    });

    expect(mocks.listRuntimeTeamPlanRevisions).toHaveBeenCalledWith(
      planOne.id,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(container.textContent).toContain("revision service unavailable");
    expect(onStatusChange).toHaveBeenLastCalledWith({
      loading: false,
      error: "revision service unavailable",
    });

    await act(async () => {
      setSelectValue(
        findSelect(
          container,
          "panels.teamsPanels.studio.planBindingPlan",
        ),
        "",
      );
      await flushEffects();
    });

    expect(onSelectionChange).toHaveBeenLastCalledWith({
      planId: "",
      planRevision: null,
    });
    expect(onStatusChange).toHaveBeenLastCalledWith({
      loading: false,
      error: null,
    });
  });

  it("aborts the selected revision request when unmounted", async () => {
    let resolveRevisions:
      | ((value: {
          plan_id: string;
          revisions: RuntimeTeamPlanRevision[];
          count: number;
        }) => void)
      | undefined;
    let revisionSignal: AbortSignal | undefined;
    mocks.listRuntimeTeamPlanRevisions.mockImplementation(
      (_planId: string, options: { signal?: AbortSignal }) => {
        revisionSignal = options.signal;
        return new Promise((resolve) => {
          resolveRevisions = resolve;
        });
      },
    );

    renderBinding();
    await act(async () => {
      await flushEffects();
    });

    await act(async () => {
      setSelectValue(
        findSelect(container, "panels.teamsPanels.studio.planBindingPlan"),
        planOne.id,
      );
      await flushEffects();
    });

    expect(revisionSignal?.aborted).toBe(false);
    const selectionCount = onSelectionChange.mock.calls.length;
    const statusCount = onStatusChange.mock.calls.length;
    await act(async () => root.unmount());

    expect(revisionSignal?.aborted).toBe(true);
    await act(async () => {
      resolveRevisions?.({
        plan_id: planOne.id,
        revisions: [revision(planOne.id, 1)],
        count: 1,
      });
      await flushEffects();
    });

    expect(onSelectionChange).toHaveBeenCalledTimes(selectionCount);
    expect(onStatusChange).toHaveBeenCalledTimes(statusCount);
  });
});
