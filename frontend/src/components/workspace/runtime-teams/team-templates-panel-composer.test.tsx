import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamTemplate,
  RuntimeTeamTemplateCapabilities,
  RuntimeTeamTemplateComposeResponse,
  RuntimeTeamProductConfig,
} from "@/types/runtime";

const teamApiMocks = vi.hoisted(() => ({
  archiveRuntimeTeamTemplate: vi.fn(),
  composeNewRuntimeTeamTemplate: vi.fn(),
  composeRuntimeTeamTemplate: vi.fn(),
  createRuntimeTeamTemplate: vi.fn(),
  createRuntimeTeamMemberBinding: vi.fn(),
  getRuntimeAgentDefinition: vi.fn(),
  getRuntimeTeamTemplate: vi.fn(),
  getRuntimeTeamTemplateVersion: vi.fn(),
  listRuntimeAgentDefinitionNames: vi.fn(),
  listRuntimeTeamTemplates: vi.fn(),
  listRuntimeTeamMemberBindings: vi.fn(),
  listRuntimeTeamRolePresets: vi.fn(),
  publishRuntimeTeamTemplate: vi.fn(),
  updateRuntimeTeamTemplate: vi.fn(),
  validateRuntimeTeamTemplate: vi.fn(),
}));

const runtimeApiMocks = vi.hoisted(() => ({
  listRuntimeModels: vi.fn(),
}));

const i18nMocks = vi.hoisted(() => ({
  t: (key: string) => key,
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: i18nMocks.t,
  }),
}));

vi.mock("@/api/runtime/teams", () => teamApiMocks);

vi.mock("@/lib/runtime-api", () => runtimeApiMocks);

import { TeamTemplatesPanel } from "./team-templates-panel";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const capabilities: RuntimeTeamTemplateCapabilities = {
  template_read: "supported",
  template_version_read: "supported",
  template_create: "supported",
  template_update: "supported",
  template_validate: "supported",
  template_publish: "supported",
  template_archive: "supported",
  template_compose: "supported",
};

const proposedTemplate: RuntimeTeamProductConfig = {
  schema_version: 1,
  template_key: "backend-review",
  name: "Backend Review",
  description: "Reviews backend changes",
  goal_template: "Review {{user_goal}}",
  planning_mode: "goal_driven",
  lead: {
    schema_version: 1,
    name: "Team Lead",
    role_prompt: "Coordinate the review.",
  },
  members: [
    {
      member_key: "security",
      display_name: "Security Reviewer",
      role: {
        schema_version: 1,
        name: "Security Reviewer",
        role_prompt: "Review security.",
      },
      capacity: 1,
      task_assignment_mode: "pinned-or-role-match",
      enabled: true,
    },
  ],
  limits: { max_teammates: 4, max_tasks: 30, max_replan_cycles: 2 },
};

const originalDraft: RuntimeTeamTemplate = {
  id: "tdef_original",
  owner_id: "alice",
  workspace_id: "workspace-a",
  name: "Original Draft",
  description: "Original draft description",
  status: "draft",
  version: 3,
  config: {
    ...proposedTemplate,
    template_key: "original-draft",
    name: "Original Draft",
  },
  created_at: "2026-12-19T00:00:00Z",
  updated_at: "2026-12-19T00:00:00Z",
};

function composeResponse(
  template: RuntimeTeamProductConfig,
): RuntimeTeamTemplateComposeResponse {
  const provenance = {
    request_id: "req-1",
    adapter: "llm",
    lead_session_id: "session-1",
    provider: "mdkj",
    model: "gpt-6.3-astra",
    reasoning_effort: "medium",
  };
  return {
    proposal: {
      schema_version: 1,
      template,
      role_suggestions: [],
      risks: [],
      gaps: [],
      provenance,
      content_hash: "hash-1",
    },
    valid: true,
    findings: [],
    provenance,
  };
}

function nativeSetValue(
  element: HTMLInputElement | HTMLTextAreaElement,
  value: string,
) {
  const prototype =
    element instanceof HTMLTextAreaElement
      ? HTMLTextAreaElement.prototype
      : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(prototype, "value")?.set;
  setter?.call(element, value);
  element.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("TeamTemplatesPanel AI Composer integration", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    for (const mock of Object.values(teamApiMocks)) {
      mock.mockReset();
    }
    runtimeApiMocks.listRuntimeModels.mockReset();
    runtimeApiMocks.listRuntimeModels.mockResolvedValue({
      providers: [],
      count: 0,
    });
    teamApiMocks.listRuntimeTeamTemplates.mockResolvedValue({
      templates: [],
      count: 0,
      capabilities,
    });
    teamApiMocks.listRuntimeTeamRolePresets.mockResolvedValue({
      presets: [],
      count: 0,
    });
    teamApiMocks.listRuntimeAgentDefinitionNames.mockResolvedValue({
      names: [],
      count: 0,
    });
    teamApiMocks.listRuntimeTeamMemberBindings.mockResolvedValue({
      bindings: [],
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function settle() {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
      await Promise.resolve();
    });
  }

  async function renderPanel() {
    await act(async () => {
      root.render(createElement(TeamTemplatesPanel));
      await Promise.resolve();
    });
    await settle();
  }

  function findButton(
    text: string,
    scope: ParentNode = container,
    exact = false,
  ) {
    return (
      Array.from(scope.querySelectorAll("button")).find((button) => {
        const content = (button.textContent ?? "").trim();
        return exact ? content === text : content.includes(text);
      }) ?? null
    );
  }

  function findDialog(): HTMLElement {
    const dialog = container.querySelector<HTMLElement>('[role="dialog"]');
    if (!dialog) {
      throw new Error("dialog not found");
    }
    return dialog;
  }

  async function click(element: HTMLElement | null) {
    if (!element) {
      throw new Error("clickable element not found");
    }
    await act(async () => {
      element.click();
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  async function setInputValue(
    element: HTMLInputElement | HTMLTextAreaElement,
    value: string,
  ) {
    await act(async () => {
      nativeSetValue(element, value);
    });
  }

  it("composes a new draft, applies it into the create editor, and only saves after explicit confirmation", async () => {
    const createdDefinition: RuntimeTeamTemplate = {
      id: "tdef_created",
      owner_id: "alice",
      workspace_id: "workspace-a",
      name: "Backend Review",
      description: "Reviews backend changes",
      status: "draft",
      version: 1,
      config: proposedTemplate,
      created_at: "2026-12-19T00:00:00Z",
      updated_at: "2026-12-19T00:00:00Z",
    };
    teamApiMocks.listRuntimeTeamTemplates
      .mockResolvedValueOnce({
        templates: [],
        count: 0,
        capabilities,
      })
      .mockResolvedValue({
        templates: [createdDefinition],
        count: 1,
        capabilities,
      });
    teamApiMocks.getRuntimeTeamTemplate.mockResolvedValue({
      template: createdDefinition,
      capabilities,
    });
    teamApiMocks.composeNewRuntimeTeamTemplate.mockResolvedValue(
      composeResponse(proposedTemplate),
    );
    teamApiMocks.createRuntimeTeamTemplate.mockImplementation(
      async (request: { name: string; description: string }) => ({
        template: {
          ...createdDefinition,
          name: request.name,
          description: request.description,
        },
        capabilities,
      }),
    );

    await renderPanel();

    const composeNewButton = findButton(
      "panels.teamsPanels.templates.actions.composeNew",
    );
    expect(composeNewButton).not.toBeNull();
    await click(composeNewButton);

    let dialog = findDialog();
    expect(dialog.textContent).toContain(
      "panels.teamsPanels.templates.composer.newTitle",
    );
    const textarea = dialog.querySelector("textarea");
    expect(textarea).not.toBeNull();
    await setInputValue(
      textarea as HTMLTextAreaElement,
      "Design a focused backend review team.",
    );
    await click(
      findButton(
        "panels.teamsPanels.templates.composer.actions.generate",
        dialog,
      ),
    );
    await settle();

    expect(teamApiMocks.composeNewRuntimeTeamTemplate).toHaveBeenCalledTimes(1);
    expect(teamApiMocks.createRuntimeTeamTemplate).not.toHaveBeenCalled();
    await click(
      findButton(
        "panels.teamsPanels.templates.composer.actions.apply",
        dialog,
      ),
    );
    await settle();

    expect(teamApiMocks.createRuntimeTeamTemplate).not.toHaveBeenCalled();
    dialog = findDialog();
    expect(dialog.textContent).toContain(
      "panels.teamsPanels.templates.composer.appliedNotice",
    );
    const nameInput = dialog.querySelector<HTMLInputElement>(
      "#team-template-name",
    );
    expect(nameInput?.value).toBe("Backend Review");
    expect(
      dialog.querySelector<HTMLInputElement>("#team-template-key")?.value,
    ).toBe("backend-review");
    expect(
      dialog.querySelector<HTMLInputElement>(
        "#team-template-member-0-display-name",
      )?.value,
    ).toBe("Security Reviewer");

    await click(findButton("panels.teamsPanels.templates.actions.create", dialog));
    await settle();

    expect(teamApiMocks.createRuntimeTeamTemplate).toHaveBeenCalledTimes(1);
    expect(teamApiMocks.createRuntimeTeamTemplate).toHaveBeenCalledWith(
      expect.objectContaining({
        name: "Backend Review",
        description: "Reviews backend changes",
        config: expect.objectContaining({
          template_key: "backend-review",
          name: "Backend Review",
        }),
      }),
    );
  });

  it("composes a proposal for a selected draft, applies it to the edit editor, and saves with expected_version", async () => {
    const refinedTemplate: RuntimeTeamProductConfig = {
      ...proposedTemplate,
      template_key: "ai-refined",
      name: "AI Refined Team",
      description: "Refined description",
    };
    teamApiMocks.listRuntimeTeamTemplates.mockResolvedValue({
      templates: [originalDraft],
      count: 1,
      capabilities,
    });
    teamApiMocks.getRuntimeTeamTemplate.mockResolvedValue({
      template: originalDraft,
      capabilities,
    });
    teamApiMocks.composeRuntimeTeamTemplate.mockResolvedValue(
      composeResponse(refinedTemplate),
    );
    teamApiMocks.updateRuntimeTeamTemplate.mockResolvedValue({
      template: {
        ...originalDraft,
        name: "AI Refined Team",
        description: "Refined description",
        version: 4,
        config: refinedTemplate,
      },
      capabilities,
    });

    await renderPanel();

    await click(findButton("Original Draft"));
    await settle();
    expect(teamApiMocks.getRuntimeTeamTemplate).toHaveBeenCalledWith(
      originalDraft.id,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );

    const composeButton = findButton(
      "panels.teamsPanels.templates.actions.compose",
      container,
      true,
    );
    expect(composeButton).not.toBeNull();
    await click(composeButton);

    let dialog = findDialog();
    expect(dialog.textContent).toContain(
      "panels.teamsPanels.templates.composer.editTitle",
    );
    const textarea = dialog.querySelector("textarea");
    await setInputValue(
      textarea as HTMLTextAreaElement,
      "Focus the team on security and test review.",
    );
    await click(
      findButton(
        "panels.teamsPanels.templates.composer.actions.generate",
        dialog,
      ),
    );
    await settle();

    expect(teamApiMocks.composeNewRuntimeTeamTemplate).not.toHaveBeenCalled();
    expect(teamApiMocks.composeRuntimeTeamTemplate).toHaveBeenCalledWith(
      originalDraft.id,
      { prompt: "Focus the team on security and test review." },
      { signal: expect.any(AbortSignal) },
    );

    await click(
      findButton(
        "panels.teamsPanels.templates.composer.actions.apply",
        dialog,
      ),
    );
    await settle();

    expect(teamApiMocks.updateRuntimeTeamTemplate).not.toHaveBeenCalled();
    dialog = findDialog();
    expect(dialog.textContent).toContain(
      "panels.teamsPanels.templates.composer.appliedNotice",
    );
    expect(
      dialog.querySelector<HTMLInputElement>("#team-template-name")?.value,
    ).toBe("AI Refined Team");
    expect(
      dialog.querySelector<HTMLInputElement>("#team-template-key")?.value,
    ).toBe("ai-refined");

    await click(findButton("panels.teamsPanels.templates.actions.save", dialog));
    await settle();

    expect(teamApiMocks.updateRuntimeTeamTemplate).toHaveBeenCalledTimes(1);
    expect(teamApiMocks.updateRuntimeTeamTemplate).toHaveBeenCalledWith(
      originalDraft.id,
      expect.objectContaining({
        expected_version: 3,
        name: "AI Refined Team",
        description: "Refined description",
        config: expect.objectContaining({
          template_key: "ai-refined",
          name: "AI Refined Team",
        }),
      }),
    );
  });

  it("hides AI Composer entry points when the capability is not supported", async () => {
    teamApiMocks.listRuntimeTeamTemplates.mockResolvedValue({
      templates: [originalDraft],
      count: 1,
      capabilities: {
        ...capabilities,
        template_compose: "unsupported",
      },
    });
    teamApiMocks.getRuntimeTeamTemplate.mockResolvedValue({
      template: originalDraft,
      capabilities: {
        ...capabilities,
        template_compose: "unsupported",
      },
    });

    await renderPanel();
    expect(
      findButton(
        "panels.teamsPanels.templates.actions.composeNew",
        container,
        true,
      ),
    ).toBeNull();

    await click(findButton("Original Draft"));
    await settle();
    expect(
      findButton(
        "panels.teamsPanels.templates.actions.compose",
        container,
        true,
      ),
    ).toBeNull();
    expect(
      findButton("panels.teamsPanels.templates.actions.edit"),
    ).not.toBeNull();
  });
});
