import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
}));

import { TeamBlueprintEditor } from "./team-blueprint-editor";
import type { TeamBlueprintEditorProps } from "./team-blueprint-editor";
import {
  createTeamBlueprintDraft,
  isLegacyTeamBlueprintConfig,
  normalizeTeamBlueprintConfig,
  type TeamBlueprintConfig,
} from "./team-blueprint-editor-state";
import {
  getTeamBlueprintFieldId,
  isTeamBlueprintCapabilitySupported,
  validateTeamBlueprintConfig,
} from "./team-blueprint-editor-validation";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const validConfig: TeamBlueprintConfig = {
  schema_version: 1,
  blueprint_key: "engineering-team",
  name: "Engineering Team",
  description: "Reusable engineering roster",
  goal_template: "{{user_goal}}",
  lead_profile_ref: { profile_key: "team-lead", version: 1 },
  members: [
    {
      member_key: "backend",
      display_name: "Backend Engineer",
      profile_ref: { profile_key: "backend-engineer", version: 2 },
      capacity: 2,
      task_assignment_mode: "pinned-or-role-match",
      enabled: true,
    },
  ],
  workflow_ref: { workflow_key: "feature-delivery", version: 3 },
  limits: { max_teammates: 2, max_tasks: 40, max_replan_cycles: 2 },
  policy: { quality: { test_required_when_applicable: true } },
  preferences: { execution: { mode: "dependency_aware_parallel" } },
  skill_policy: { mode: "auto", required: ["testing"] },
  tool_policy: { inherit_team_policy: true, allowlist: ["read_file"] },
  output_contract: { format: "markdown", required_sections: ["Summary"] },
};

const baseDefinition = {
  id: "definition-1",
  name: validConfig.name,
  description: validConfig.description,
  status: "draft",
  version: 4,
  published_version: 3,
  config: validConfig,
};

function editorProps(
  overrides: Partial<TeamBlueprintEditorProps> = {},
): TeamBlueprintEditorProps {
  return {
    capabilities: {
      definition_create: "supported",
      definition_update: "supported",
      definition_validate: "supported",
      definition_publish: "supported",
      definition_archive: "supported",
    },
    config: validConfig,
    definition: baseDefinition,
    error: null,
    mode: "edit",
    busy: false,
    status: null,
    validationFindings: [],
    version: { version: 3, config: validConfig },
    onChange: vi.fn(),
    onSave: vi.fn(),
    onValidate: vi.fn(),
    onPublish: vi.fn(),
    onArchive: vi.fn(),
    onCancel: vi.fn(),
    ...overrides,
  };
}

describe("Team Blueprint editor state", () => {
  it("creates an independent v1 draft and preserves all JSON settings", () => {
    const draft = createTeamBlueprintDraft(validConfig);
    expect(draft.schema_version).toBe(1);
    expect(draft.blueprint_key).toBe("engineering-team");
    expect(draft.members[0]?.profile_ref).toEqual({
      profile_key: "backend-engineer",
      version: 2,
    });
    expect(draft.policy).toEqual(validConfig.policy);
    expect(draft.preferences).toEqual(validConfig.preferences);
    expect(draft.skill_policy).toEqual(validConfig.skill_policy);
    expect(draft.tool_policy).toEqual(validConfig.tool_policy);
    expect(draft.output_contract).toEqual(validConfig.output_contract);

    (draft.policy as { quality: { test_required_when_applicable: boolean } }).quality
      .test_required_when_applicable = false;
    expect(validConfig.policy).toEqual({
      quality: { test_required_when_applicable: true },
    });
  });

  it("maps a legacy pre-v1 config onto an editable v1 draft instead of a blank form", () => {
    const legacy = {
      max_teammates: 3,
      members: [
        { id: "w1", role: "writer", session_id: "session_x", state: "idle" },
        { id: "w2", role: "reviewer", session_id: "session_y", state: "idle" },
      ],
      tasks: [{ id: "t1", title: "Write file", goal: "Create the report file." }],
    };

    expect(isLegacyTeamBlueprintConfig(legacy)).toBe(true);

    const draft = createTeamBlueprintDraft(
      legacy as unknown as Partial<TeamBlueprintConfig>,
      { fallbackName: "dispatch-def" },
    );
    expect(draft.schema_version).toBe(1);
    expect(draft.name).toBe("dispatch-def");
    expect(draft.blueprint_key).toBe("dispatch-def");
    expect(draft.goal_template).toBe("Create the report file.");
    expect(draft.members.map((member) => member.display_name)).toStrictEqual([
      "writer",
      "reviewer",
    ]);
    expect(draft.members.every((member) => member.enabled)).toBe(true);
    expect(draft.limits.max_teammates).toBe(3);

    // A v1 config must not be treated as legacy.
    expect(isLegacyTeamBlueprintConfig(validConfig)).toBe(false);
  });

  it("normalizes editable text without changing the contract or unpinned versions", () => {
    const dirty = createTeamBlueprintDraft({
      ...validConfig,
      blueprint_key: " engineering-team ",
      name: " Engineering Team ",
      lead_profile_ref: { profile_key: " team-lead ", version: 0 },
      members: [
        {
          ...validConfig.members[0]!,
          member_key: " backend ",
          display_name: " Backend Engineer ",
          profile_ref: { profile_key: " backend-engineer ", version: 0 },
          task_assignment_mode: "",
        },
      ],
    });
    const normalized = normalizeTeamBlueprintConfig(dirty);
    expect(normalized).toMatchObject({
      blueprint_key: "engineering-team",
      name: "Engineering Team",
      lead_profile_ref: { profile_key: "team-lead", version: 0 },
      members: [
        {
          member_key: "backend",
          display_name: "Backend Engineer",
          profile_ref: { profile_key: "backend-engineer", version: 0 },
          task_assignment_mode: "",
        },
      ],
    });
  });

  it("returns addressable required, kebab-case, range, capacity, and limit findings", () => {
    const findings = validateTeamBlueprintConfig({
      ...validConfig,
      blueprint_key: "Bad Key",
      name: "  ",
      goal_template: " ",
      lead_profile_ref: { profile_key: "Bad Profile", version: -1 },
      members: [
        {
          ...validConfig.members[0]!,
          member_key: "Backend Role",
          display_name: "",
          capacity: 3,
        },
      ],
      limits: { max_teammates: 2.5, max_tasks: 0, max_replan_cycles: 11 },
    });

    expect(findings).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ path: "blueprint_key", code: "invalid_blueprint_key" }),
        expect.objectContaining({ path: "name", code: "invalid_name" }),
        expect.objectContaining({ path: "goal_template", code: "invalid_goal_template" }),
        expect.objectContaining({ path: "lead_profile_ref.profile_key", code: "invalid_profile_key" }),
        expect.objectContaining({ path: "lead_profile_ref.version", code: "invalid_profile_version" }),
        expect.objectContaining({ path: "members[0].member_key", code: "invalid_member_key" }),
        expect.objectContaining({ path: "members[0].display_name", code: "invalid_display_name" }),
        expect.objectContaining({ path: "limits.max_teammates", code: "invalid_max_teammates" }),
        expect.objectContaining({ path: "limits.max_tasks", code: "invalid_max_tasks" }),
        expect.objectContaining({ path: "limits.max_replan_cycles", code: "invalid_max_replan_cycles" }),
      ]),
    );
    expect(findings.every((finding) => finding.path && finding.code && finding.message && finding.severity)).toBe(true);
  });

  it("requires enabled capacity to fit max_teammates and validates workflow versions", () => {
    const findings = validateTeamBlueprintConfig({
      ...validConfig,
      workflow_ref: { workflow_key: "valid-workflow", version: 0 },
      limits: { ...validConfig.limits, max_teammates: 1 },
    });
    expect(findings).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ path: "workflow_ref.version", code: "invalid_workflow_version" }),
        expect.objectContaining({
          path: "limits.max_teammates",
          code: "max_teammates_below_enabled_capacity",
        }),
      ]),
    );

    const disabledSlot = validateTeamBlueprintConfig({
      ...validConfig,
      members: [{ ...validConfig.members[0]!, enabled: false, capacity: 0 }],
      limits: { ...validConfig.limits, max_teammates: 1 },
    });
    expect(disabledSlot).not.toEqual(
      expect.arrayContaining([
        expect.objectContaining({ code: "max_teammates_below_enabled_capacity" }),
      ]),
    );
  });

  it("maps server finding paths to controls and fails closed on absent capabilities", () => {
    expect(getTeamBlueprintFieldId("members[0].profile_ref.version")).toBe(
      "team-blueprint-member-0-profile-version",
    );
    expect(getTeamBlueprintFieldId("limits.max_tasks")).toBe("team-blueprint-max-tasks");
    expect(isTeamBlueprintCapabilitySupported(undefined, "definition_publish")).toBe(false);
    expect(isTeamBlueprintCapabilitySupported({}, "definition_publish")).toBe(false);
    expect(isTeamBlueprintCapabilitySupported({ definition_publish: "unknown" }, "definition_publish")).toBe(false);
    expect(isTeamBlueprintCapabilitySupported({ definition_publish: "supported" }, "definition_publish")).toBe(true);
  });
});

describe("TeamBlueprintEditor", () => {
  let container: HTMLDivElement;
  let root: Root;
  const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    HTMLElement.prototype.scrollIntoView = vi.fn();
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    HTMLElement.prototype.scrollIntoView = originalScrollIntoView;
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  function renderEditor(props: TeamBlueprintEditorProps = editorProps()) {
    act(() => {
      root.render(createElement(TeamBlueprintEditor, props));
    });
  }

  it("renders the v1 schema fields, member slots, limits, and preserved JSON editors", () => {
    renderEditor();
    for (const id of [
      "team-blueprint-schema-version",
      "team-blueprint-key",
      "team-blueprint-name",
      "team-blueprint-description",
      "team-blueprint-goal-template",
      "team-blueprint-lead-profile-key",
      "team-blueprint-lead-profile-version",
      "team-blueprint-member-0-key",
      "team-blueprint-member-0-display-name",
      "team-blueprint-member-0-profile-key",
      "team-blueprint-member-0-profile-version",
      "team-blueprint-member-0-capacity",
      "team-blueprint-member-0-task-assignment-mode",
      "team-blueprint-member-0-enabled",
      "team-blueprint-workflow-key",
      "team-blueprint-workflow-version",
      "team-blueprint-max-teammates",
      "team-blueprint-max-tasks",
      "team-blueprint-max-replan-cycles",
      "team-blueprint-policy",
      "team-blueprint-preferences",
      "team-blueprint-skill-policy",
      "team-blueprint-tool-policy",
      "team-blueprint-output-contract",
    ]) {
      expect(container.querySelector(`#${id}`), id).not.toBeNull();
    }
    expect(container.querySelector<HTMLTextAreaElement>("#team-blueprint-policy")?.value).toContain(
      "test_required_when_applicable",
    );
  });

  it("offers only compatible bindings and opens quick-create with the slot capacity", () => {
    const props = editorProps({
      memberBindings: [
        {
          id: "binding-compatible",
          profile_key: "backend-engineer",
          user_id: "engineer-1",
          display_name: "Engineer 1",
          capacity: 2,
          enabled: true,
        },
        {
          id: "binding-small",
          profile_key: "backend-engineer",
          user_id: "engineer-2",
          capacity: 1,
          enabled: true,
        },
        {
          id: "binding-other-profile",
          profile_key: "designer",
          user_id: "designer-1",
          capacity: 4,
          enabled: true,
        },
      ],
      onCreateMemberBinding: vi.fn(),
    });
    renderEditor(props);

    const bindingSelect = container.querySelector<HTMLButtonElement>(
      "#team-blueprint-member-0-binding-id",
    );
    expect(bindingSelect).not.toBeNull();
    act(() => bindingSelect?.click());
    expect(
      Array.from(document.querySelectorAll('[role="option"]')).map(
        (option) => option.textContent,
      ),
    ).toEqual([
      "panels.teamsPanels.blueprints.fields.unassignedMember",
      "Engineer 1 · engineer-1",
    ]);

    const createButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes(
          "panels.teamsPanels.memberBindings.createForRole",
        ),
    );
    expect(createButton).toBeDefined();
    act(() => createButton?.click());

    const quickCreateDialog = container.querySelector<HTMLElement>(
      '[role="dialog"][aria-label="panels.teamsPanels.memberBindings.dialogTitle"]',
    );
    expect(quickCreateDialog).not.toBeNull();
    expect(
      quickCreateDialog?.querySelector<HTMLInputElement>(
        "#team-member-binding-capacity",
      )?.value,
    ).toBe("2");
  });

  it("surfaces server findings with path, code, message, severity, and a field link", () => {
    renderEditor(
      editorProps({
        validationFindings: [
          {
            path: "members[0].profile_ref.version",
            code: "profile_version_unpublished",
            message: "Referenced Profile version is not published",
            severity: "warning",
          },
          {
            path: "members[1].profile_ref.profile_key",
            code: "unmapped_server_code",
            message: "Unmapped server message",
            severity: "error",
          },
        ],
      }),
    );
    // 已知 code 走本地化文案，未映射的 code 保留服务端原文（不静默丢信息）。
    expect(container.textContent).toContain(
      "panels.teamsPanels.blueprints.validation.finding.profile_version_unpublished",
    );
    expect(container.textContent).toContain("Unmapped server message");
    // severity 徽标不再直出英文枚举值。
    expect(container.textContent).toContain(
      "panels.teamsPanels.blueprints.validation.severityWarning",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.blueprints.validation.severityError",
    );
    expect(
      container.querySelector('a[href="#team-blueprint-member-0-profile-version"]'),
    ).not.toBeNull();
  });

  it("blocks invalid saves, then sends a normalized valid config to the parent", () => {
    const props = editorProps({
      config: { ...validConfig, blueprint_key: "Bad Key" },
      definition: null,
      mode: "create",
    });
    renderEditor(props);

    const createButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.create"),
    );
    expect(createButton).toBeDefined();
    act(() => createButton?.click());
    expect(props.onSave).not.toHaveBeenCalled();
    expect(container.textContent).toContain("invalid_blueprint_key");

    const correctedProps = editorProps({
      config: { ...validConfig, blueprint_key: " engineering-team " },
      definition: null,
      mode: "create",
    });
    renderEditor(correctedProps);
    const correctedButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.create"),
    );
    act(() => correctedButton?.click());
    expect(correctedProps.onSave).toHaveBeenCalledWith(
      expect.objectContaining({ blueprint_key: "engineering-team" }),
    );
  });

  it("gates validate, publish, and archive on explicit capabilities and draft status", () => {
    const missingCapabilities = editorProps({ capabilities: {} });
    renderEditor(missingCapabilities);
    const validateButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.validate"),
    );
    const publishButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.publish"),
    );
    expect(validateButton?.disabled).toBe(true);
    expect(publishButton?.disabled).toBe(true);
    expect(container.textContent).not.toContain("panels.teamsPanels.blueprints.actions.archive");

    const props = editorProps();
    renderEditor(props);
    const validate = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.validate"),
    );
    const publish = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.publish"),
    );
    const archive = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.archive"),
    );
    expect(validate?.disabled).toBe(false);
    expect(publish?.disabled).toBe(false);
    expect(archive).toBeDefined();
    act(() => {
      validate?.click();
      publish?.click();
      archive?.click();
    });
    expect(props.onValidate).toHaveBeenCalledOnce();
    expect(props.onPublish).toHaveBeenCalledOnce();
    expect(props.onArchive).toHaveBeenCalledOnce();

    renderEditor(
      editorProps({
        definition: { ...baseDefinition, status: "published" },
      }),
    );
    expect(
      Array.from(container.querySelectorAll("button")).some((button) =>
        button.textContent?.includes("panels.teamsPanels.blueprints.actions.publish"),
      ),
    ).toBe(false);
  });

  it("keeps expected-version and API mutation handling in the parent and disables controls while busy", () => {
  const props = editorProps({ busy: true });
    renderEditor(props);
    const saveButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.save"),
    );
    const validateButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.blueprints.actions.validate"),
    );
    expect(saveButton?.disabled).toBe(true);
    expect(validateButton?.disabled).toBe(true);
    expect(props.onPublish).not.toHaveBeenCalled();
    expect(props.onSave).not.toHaveBeenCalled();
  });
});
