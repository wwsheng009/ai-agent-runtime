import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

import { RuntimeTeams } from "../runtime-teams";
import { createTeamTemplateDraft } from "./team-template-editor-state";

const api = vi.hoisted(() => ({
  listRuntimeTeamRuns: vi.fn(),
  getRuntimeTeamRun: vi.fn(),
  createRuntimeTeamRunDraft: vi.fn(),
  getRuntimeTeamTemplate: vi.fn(),
  listRuntimeTeamTemplates: vi.fn(),
}));
vi.mock("@/api/runtime/teams", () => ({
  ...api,
  listRuntimeTeamRolePresets: async () => ({ presets: [] }),
  listRuntimeAgentDefinitionNames: async () => ({ names: [] }),
  listRuntimeTeamMemberBindings: async () => ({ bindings: [] }),
}));
vi.mock("@/lib/runtime-api", () => ({
  ...api,
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string>, key: string,
  ) => capabilities?.[key] === "supported",
}));
vi.mock("react-i18next", () => {
  const t = (key: string) => key;
  return { useTranslation: () => ({ t }) };
});
vi.mock("./runtime-team-run-monitor", () => ({ RuntimeTeamRunMonitor: () => null }));

const template = {
  id: "tdef-review", name: "Review team", status: "published", version: 3,
  published_version: 3, config: createTeamTemplateDraft(),
};
const draft = {
  id: "new-draft", goal: "Review this change", status: "draft", phase: "draft",
  version: 1, event_seq: 0, summary_state: "pending",
};
const sessionRun = { ...draft, id: "from-chat", source_session_id: "chat-1" };
const capabilities = { run_draft_create: "supported" };
let container: HTMLDivElement;
let root: Root;

function Location() {
  return <output>{useLocation().search}</output>;
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  api.listRuntimeTeamTemplates.mockResolvedValue({ templates: [template], count: 1 });
  api.getRuntimeTeamTemplate.mockResolvedValue({ template });
  api.listRuntimeTeamRuns.mockImplementation(async ({ sourceSessionId }) => ({
    runs: sourceSessionId ? [sessionRun] : [draft, sessionRun], capabilities,
  }));
  api.getRuntimeTeamRun.mockResolvedValue({ run: draft });
});
afterEach(() => {
  act(() => root.unmount());
  container.remove();
  vi.resetAllMocks();
  vi.unstubAllGlobals();
});

async function click(text: string) {
  const button = Array.from(document.querySelectorAll("button")).find(
    (candidate) => candidate.textContent?.includes(text),
  );
  expect(button, text).toBeDefined();
  await act(async () => button!.click());
}

async function selectTemplate() {
  await act(async () => root.render(
    <MemoryRouter initialEntries={["/workspace?team_view=templates&keep=1"]}>
      <RuntimeTeams error={null} isLoading={false} sourceSessionId="chat-1" />
      <Location />
    </MemoryRouter>,
  ));
  await click(template.name);
}

it("opens a published draft in workspace scope, retaining its retry key and the chat filter", async () => {
  const create = api.createRuntimeTeamRunDraft;
  create.mockRejectedValueOnce(new Error("response lost")).mockResolvedValueOnce({ run: draft });
  await selectTemplate();
  expect(api.listRuntimeTeamRuns.mock.calls[0][0].sourceSessionId).toBe("chat-1");
  await click("templates.createRunFromPublished");
  const input = document.querySelector<HTMLTextAreaElement>('[role="dialog"] textarea')!;
  await click("studio.create");
  expect(create).not.toHaveBeenCalled();
  expect(input.getAttribute("aria-invalid")).toBe("true");
  expect(document.activeElement).toBe(input);
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    setter.call(input, `  ${draft.goal}  `);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await click("studio.create");
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("response lost");
  expect(create.mock.calls[0][0]).toEqual({
    template_id: template.id, expected_template_version: 3, goal: draft.goal,
  });
  expect(create.mock.calls[0][1].idempotencyKey).toBeTruthy();
  await click("studio.create");
  expect(create.mock.calls[1]).toEqual(create.mock.calls[0]);
  expect(document.querySelector('[role="dialog"]')).toBeNull();
  const query = () => new URLSearchParams(container.querySelector("output")?.textContent ?? "");
  expect(query().get("keep")).toBe("1");
  expect(query().get("team_scope")).toBe("workspace");
  expect(query().get("team_run_id")).toBe(draft.id);
  expect(api.listRuntimeTeamRuns.mock.lastCall?.[0].sourceSessionId).toBeUndefined();
  const current = () => container.querySelector('aside button[aria-current="true"]')?.textContent;
  expect(current()).toContain(draft.id);
  const scope = container.querySelector<HTMLSelectElement>("aside select")!;
  expect(scope.value).toBe("workspace");
  await act(async () => {
    scope.value = "session";
    scope.dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(api.listRuntimeTeamRuns.mock.lastCall?.[0].sourceSessionId).toBe("chat-1");
  expect(query().has("team_scope")).toBe(false);
  expect(query().get("team_run_id")).toBe(sessionRun.id);
  expect(current()).toContain(sessionRun.id);
  expect(container.querySelector("aside")?.textContent).not.toContain(draft.id);
});

it.each([{ status: "draft" }, { status: "archived" }, { published_version: 2 }])(
  "does not offer Run creation for an ineligible revision %o",
  async (override) => {
    api.getRuntimeTeamTemplate.mockResolvedValue({ template: { ...template, ...override } });
    await selectTemplate();
    expect(container.textContent).not.toContain("templates.createRunFromPublished");
  },
);
