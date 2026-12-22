import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamTemplate,
  RuntimeTeamTemplateComposeResponse,
  RuntimeTeamProductConfig,
} from "@/types/runtime";

const composerApiMocks = vi.hoisted(() => ({
  composeNewRuntimeTeamTemplate: vi.fn(),
  composeRuntimeTeamTemplate: vi.fn(),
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

vi.mock("@/api/runtime/teams", () => composerApiMocks);

vi.mock("@/lib/runtime-api", () => runtimeApiMocks);

import { TeamTemplateComposerDialog } from "./team-template-composer-dialog";
import type { TeamTemplateConfig } from "./team-template-editor-state";

type DialogProps = {
  definition: RuntimeTeamTemplate | null;
  onClose: () => void;
  onApply: (
    config: TeamTemplateConfig,
    response: RuntimeTeamTemplateComposeResponse,
  ) => void;
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const proposalTemplate: RuntimeTeamProductConfig = {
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
  policy: { quality: { require_evidence_for_completion: true } },
};

function composeResponse(
  overrides: Partial<RuntimeTeamTemplateComposeResponse> = {},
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
      template: proposalTemplate,
      role_suggestions: [
        {
          role: "reviewer",
          member_key: "security",
          display_name: "Security Reviewer",
          rationale: "Owns the security review.",
        },
      ],
      risks: [
        {
          path: "template.limits",
          code: "single_member",
          message: "Only one member is proposed.",
          severity: "info",
        },
      ],
      gaps: [],
      provenance,
      content_hash: "hash-1",
    },
    valid: true,
    findings: [],
    provenance,
    ...overrides,
  };
}

const targetDefinition: RuntimeTeamTemplate = {
  id: "tdef_target",
  owner_id: "alice",
  workspace_id: "workspace-a",
  name: "Existing Review Team",
  description: "Existing draft",
  status: "draft",
  version: 3,
  config: proposalTemplate,
  created_at: "2026-12-19T00:00:00Z",
  updated_at: "2026-12-19T00:00:00Z",
};

function setNativeValue(
  element: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement,
  value: string,
) {
  const prototype =
    element instanceof HTMLTextAreaElement
      ? HTMLTextAreaElement.prototype
      : element instanceof HTMLSelectElement
        ? HTMLSelectElement.prototype
        : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(prototype, "value")?.set;
  setter?.call(element, value);
  element.dispatchEvent(
    new Event(element instanceof HTMLSelectElement ? "change" : "input", {
      bubbles: true,
    }),
  );
}

describe("TeamTemplateComposerDialog", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => {
      callback(0);
      return 0;
    });
    composerApiMocks.composeNewRuntimeTeamTemplate.mockReset();
    composerApiMocks.composeRuntimeTeamTemplate.mockReset();
    runtimeApiMocks.listRuntimeModels.mockReset();
    runtimeApiMocks.listRuntimeModels.mockResolvedValue({
      default_provider: "mdkj",
      default_model: "gpt-6.3-astra",
      providers: [
        {
          name: "mdkj",
          default_model: "gpt-6.3-astra",
          models: ["gpt-6.3-astra"],
          model_count: 1,
        },
      ],
      count: 1,
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    vi.unstubAllGlobals();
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

  function renderDialog(
    overrides: Partial<DialogProps> = {},
  ): DialogProps & {
    definition: RuntimeTeamTemplate | null;
    onClose: ReturnType<typeof vi.fn>;
    onApply: ReturnType<typeof vi.fn>;
  } {
    const props = {
      definition: null,
      onClose: vi.fn(),
      onApply: vi.fn(),
      ...overrides,
    } as DialogProps & {
      definition: RuntimeTeamTemplate | null;
      onClose: ReturnType<typeof vi.fn>;
      onApply: ReturnType<typeof vi.fn>;
    };
    act(() => {
      root.render(createElement(TeamTemplateComposerDialog, props));
    });
    return props;
  }

  function findButton(text: string): HTMLButtonElement | null {
    return (
      Array.from(container.querySelectorAll("button")).find((button) =>
        button.textContent?.includes(text),
      ) ?? null
    );
  }

  function findTextArea(): HTMLTextAreaElement {
    const textarea = container.querySelector("textarea");
    if (!(textarea instanceof HTMLTextAreaElement)) {
      throw new Error("prompt textarea not found");
    }
    return textarea;
  }

  function findLabeledControl<
    T extends HTMLInputElement | HTMLSelectElement,
  >(labelText: string, selector: "input" | "select"): T {
    const label = Array.from(container.querySelectorAll("label")).find(
      (candidate) => candidate.textContent?.includes(labelText),
    );
    const forId = label?.getAttribute("for");
    const control = Array.from(container.querySelectorAll(selector)).find(
      (candidate) => candidate.id === forId,
    );
    if (!control) {
      throw new Error(`control with label ${labelText} not found`);
    }
    return control as T;
  }

  async function setValue(
    element: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement,
    value: string,
  ) {
    await act(async () => {
      setNativeValue(element, value);
    });
  }

  async function clickButton(button: HTMLButtonElement | null) {
    if (!button) {
      throw new Error("button not found");
    }
    await act(async () => {
      button.click();
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  it("blocks an empty prompt, sends optional model settings for a new proposal, and applies without saving", async () => {
    const response = composeResponse();
    composerApiMocks.composeNewRuntimeTeamTemplate.mockResolvedValue(response);
    const props = renderDialog();
    await settle();

    const textarea = findTextArea();
    await clickButton(findButton("panels.teamsPanels.templates.composer.actions.generate"));
    expect(composerApiMocks.composeNewRuntimeTeamTemplate).not.toHaveBeenCalled();
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.composer.validation.promptRequired",
    );
    expect(document.activeElement).toBe(textarea);

    await setValue(textarea, "Design a focused backend review team.");
    await setValue(
      findLabeledControl<HTMLInputElement>(
        "panels.teamsPanels.templates.composer.modelSettings.provider",
        "input",
      ),
      "mdkj",
    );
    await setValue(
      findLabeledControl<HTMLInputElement>(
        "panels.teamsPanels.templates.composer.modelSettings.model",
        "input",
      ),
      "gpt-6.3-astra",
    );
    await setValue(
      findLabeledControl<HTMLSelectElement>(
        "panels.teamsPanels.templates.composer.modelSettings.reasoning",
        "select",
      ),
      "high",
    );

    await clickButton(findButton("panels.teamsPanels.templates.composer.actions.generate"));
    await settle();

    expect(composerApiMocks.composeNewRuntimeTeamTemplate).toHaveBeenCalledTimes(1);
    expect(composerApiMocks.composeNewRuntimeTeamTemplate).toHaveBeenCalledWith(
      {
        prompt: "Design a focused backend review team.",
        provider: "mdkj",
        model: "gpt-6.3-astra",
        reasoning_effort: "high",
      },
      { signal: expect.any(AbortSignal) },
    );
    expect(composerApiMocks.composeRuntimeTeamTemplate).not.toHaveBeenCalled();

    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.composer.result.aiBadge",
    );
    expect(container.textContent).toContain("Backend Review");
    expect(container.textContent).toContain("Security Reviewer");
    expect(container.textContent).toContain("hash-1");
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.composer.result.suggestions",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.composer.result.risks",
    );

    const apply = findButton("panels.teamsPanels.templates.composer.actions.apply");
    expect(apply?.disabled).toBe(false);
    await clickButton(apply);

    expect(props.onApply).toHaveBeenCalledTimes(1);
    const [appliedConfig, appliedResponse] = props.onApply.mock.calls[0] as [
      Record<string, unknown>,
      RuntimeTeamTemplateComposeResponse,
    ];
    expect(appliedConfig).toMatchObject({
      template_key: "backend-review",
      name: "Backend Review",
      lead: expect.objectContaining({ name: "Team Lead" }),
    });
    expect(appliedResponse).toBe(response);
    // Applying only hands the normalized proposal to the parent; it never saves.
    expect(composerApiMocks.composeNewRuntimeTeamTemplate).toHaveBeenCalledTimes(1);
    expect(props.onClose).not.toHaveBeenCalled();
  });

  it("disables Apply for an invalid proposal, shows findings, and re-enables it after regeneration", async () => {
    const invalid = composeResponse({
      valid: false,
      findings: [
        {
          path: "template.lead.name",
          code: "invalid_role",
          message: "missing role name",
          severity: "error",
        },
      ],
    });
    composerApiMocks.composeNewRuntimeTeamTemplate
      .mockResolvedValueOnce(invalid)
      .mockResolvedValueOnce(composeResponse());
    const props = renderDialog();
    await settle();

    await setValue(findTextArea(), "Design a team with a missing role name.");
    await clickButton(findButton("panels.teamsPanels.templates.composer.actions.generate"));
    await settle();

    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.composer.result.invalidApplyHint",
    );
    expect(container.textContent).toContain("template.lead.name");
    expect(container.textContent).toContain("invalid_role");
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.validation.severityError",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.validation.finding.invalid_role",
    );
    const disabledApply = findButton(
      "panels.teamsPanels.templates.composer.actions.apply",
    );
    expect(disabledApply?.disabled).toBe(true);
    await clickButton(disabledApply);
    expect(props.onApply).not.toHaveBeenCalled();
    await clickButton(findButton("panels.teamsPanels.templates.composer.actions.regenerate"));
    await settle();

    const enabledApply = findButton(
      "panels.teamsPanels.templates.composer.actions.apply",
    );
    expect(enabledApply?.disabled).toBe(false);
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.templates.composer.result.invalidApplyHint",
    );
    expect(composerApiMocks.composeNewRuntimeTeamTemplate).toHaveBeenCalledTimes(2);
  });

  it("keeps the prompt and shows a retryable error when generation fails", async () => {
    composerApiMocks.composeNewRuntimeTeamTemplate.mockRejectedValueOnce(
      new Error("synthetic upstream failure"),
    );
    renderDialog();
    await settle();

    await setValue(findTextArea(), "Design a review team.");
    await clickButton(findButton("panels.teamsPanels.templates.composer.actions.generate"));
    await settle();

    const alert = container.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain("synthetic upstream failure");
    expect(findTextArea().value).toBe("Design a review team.");
    expect(findButton("panels.teamsPanels.templates.composer.actions.generate")?.disabled).toBe(
      false,
    );
    expect(findButton("panels.teamsPanels.templates.composer.actions.apply")).toBeNull();
  });

  it("targets the selected definition in edit mode and aborts the in-flight request on close", async () => {
    let aborted = false;
    composerApiMocks.composeRuntimeTeamTemplate.mockImplementation(
      (
        _definitionId: string,
        _request: unknown,
        options?: { signal?: AbortSignal },
      ) =>
        new Promise((_resolve, reject) => {
          options?.signal?.addEventListener("abort", () => {
            aborted = true;
            const error = new Error("aborted");
            error.name = "AbortError";
            reject(error);
          });
        }),
    );
    const props = renderDialog({ definition: targetDefinition });
    await settle();

    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.composer.editTitle",
    );
    await setValue(findTextArea(), "Tighten the review workflow.");
    await clickButton(findButton("panels.teamsPanels.templates.composer.actions.generate"));

    expect(composerApiMocks.composeNewRuntimeTeamTemplate).not.toHaveBeenCalled();
    expect(composerApiMocks.composeRuntimeTeamTemplate).toHaveBeenCalledWith(
      targetDefinition.id,
      { prompt: "Tighten the review workflow." },
      { signal: expect.any(AbortSignal) },
    );
    const signal = composerApiMocks.composeRuntimeTeamTemplate.mock.calls[0]?.[2]?.signal as
      | AbortSignal
      | undefined;
    expect(signal?.aborted).toBe(false);
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.composer.generating",
    );

    const close = container.querySelector<HTMLButtonElement>(
      'button[aria-label="panels.teamsPanels.formDialog.close"]',
    );
    await clickButton(close);
    await settle();

    expect(aborted).toBe(true);
    expect(signal?.aborted).toBe(true);
    expect(props.onClose).toHaveBeenCalledTimes(1);
    expect(props.onApply).not.toHaveBeenCalled();
    expect(container.querySelector('[role="alert"]')).toBeNull();
  });
});
