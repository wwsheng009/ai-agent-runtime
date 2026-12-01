import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

import type {
  RuntimeTeamPlan,
  RuntimeTeamPlanRevision,
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
} from "@/types/runtime";

import { TeamStudioPanel } from "./team-studio-panel";

export const createdRun = {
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

export const publishedPlan = {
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

export const publishedRevisionOne = {
  id: "plan-revision-1",
  plan_id: publishedPlan.id,
  revision: 1,
  content_hash: "hash-revision-one",
} as RuntimeTeamPlanRevision;

export const publishedRevisionTwo = {
  id: "plan-revision-2",
  plan_id: publishedPlan.id,
  revision: 2,
  content_hash: "hash-revision-two",
} as RuntimeTeamPlanRevision;

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

export function createTestHarness(): {
  container: HTMLDivElement;
  root: Root;
} {
  (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div");
  document.body.appendChild(container);
  return { container, root: createRoot(container) };
}

export function cleanupTestHarness(root: Root, container: HTMLDivElement): void {
  act(() => root.unmount());
  container.remove();
  document.body.innerHTML = "";
  delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
}

export function renderPanel(
  root: Root,
  capabilities: RuntimeTeamProductCapabilities = {
    run_draft_create: "supported",
  },
  onCreated: (run: RuntimeTeamRun) => void = () => undefined,
): (run: RuntimeTeamRun) => void {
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

export function createButton(container: HTMLElement): HTMLButtonElement {
  const button = Array.from(container.querySelectorAll("button")).find(
    (candidate) =>
      candidate.textContent === "panels.teamsPanels.studio.create",
  );
  if (!(button instanceof HTMLButtonElement)) {
    throw new Error("Team Studio create button not found");
  }
  return button;
}

export function setInputValue(input: HTMLInputElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLInputElement.prototype,
    "value",
  )?.set;
  setter?.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

export function findLabeledInput(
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

export function findLabeledSelect(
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

export function setSelectValue(select: HTMLSelectElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLSelectElement.prototype,
    "value",
  )?.set;
  setter?.call(select, value);
  select.dispatchEvent(new Event("change", { bubbles: true }));
}

export function findLabeledCheckbox(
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

export function setCheckboxValue(
  checkbox: HTMLInputElement,
  checked: boolean,
): void {
  if (checkbox.checked !== checked) {
    checkbox.click();
  }
}
