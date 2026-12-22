import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
}));

import { TeamTemplateEditor } from "./team-template-editor";
import type { TeamTemplateEditorProps } from "./team-template-editor";
import type { TeamTemplateConfig } from "./team-template-editor-state";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const validConfig: TeamTemplateConfig = {
  schema_version: 1,
  template_key: "engineering-team",
  name: "Engineering Team",
  description: "Reusable engineering roster",
  goal_template: "{{user_goal}}",
  lead: {
    schema_version: 1,
    name: "Team Lead",
    description: "Leads the team",
    role_prompt: "Coordinate the team.",
  },
  members: [
    {
      member_key: "backend",
      display_name: "Backend Engineer",
      role: {
        schema_version: 1,
        name: "Backend Engineer",
        description: "Implements backend changes",
      },
      capacity: 2,
      task_assignment_mode: "pinned-or-role-match",
      enabled: true,
    },
  ],
  workflow: {
    schema_version: 1,
    workflow_key: "feature-delivery",
    name: "Feature Delivery",
    phases: [
      {
        phase_key: "build",
        name: "Build",
        task_templates: [
          {
            task_key: "implement",
            role: "team-lead",
            goal_template: "Implement the change",
            required: true,
          },
        ],
      },
    ],
    limits: { max_fix_cycles: 1, max_dynamic_tasks: 2 },
  },
  limits: { max_teammates: 2, max_tasks: 40, max_replan_cycles: 2 },
  policy: { quality: { test_required_when_applicable: true } },
  preferences: { execution: { mode: "dependency_aware_parallel" } },
  skill_policy: { mode: "auto", required: ["testing"] },
  tool_policy: { inherit_team_policy: true, allowlist: ["read_file"] },
  output_contract: { format: "markdown", required_sections: ["Summary"] },
};

const baseDefinition = {
  id: "template-1",
  owner_id: "alice",
  workspace_id: "workspace-a",
  name: validConfig.name,
  description: validConfig.description,
  status: "draft",
  version: 4,
  published_version: 3,
  config: validConfig,
  created_at: "2026-12-19T00:00:00Z",
  updated_at: "2026-12-19T00:00:00Z",
};

function editorProps(
  overrides: Partial<TeamTemplateEditorProps> = {},
): TeamTemplateEditorProps {
  return {
    capabilities: {
      template_create: "supported",
      template_update: "supported",
      template_validate: "supported",
      template_publish: "supported",
      template_archive: "supported",
    },
    config: validConfig,
    definition: baseDefinition,
    error: null,
    mode: "edit",
    busy: false,
    status: null,
    validationFindings: [],
    version: { version: 3 },
    onChange: vi.fn(),
    onSave: vi.fn(),
    onValidate: vi.fn(),
    onPublish: vi.fn(),
    onArchive: vi.fn(),
    onCancel: vi.fn(),
    ...overrides,
  };
}

describe("TeamTemplateEditor", () => {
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

  function renderEditor(props: TeamTemplateEditorProps = editorProps()) {
    act(() => {
      root.render(createElement(TeamTemplateEditor, props));
    });
  }

  it("renders the v1 schema fields, member slots, limits, and preserved JSON editors", () => {
    renderEditor();
    for (const id of [
      "team-template-schema-version",
      "team-template-key",
      "team-template-name",
      "team-template-description",
      "team-template-goal-template",
      "team-template-lead-role-name",
      "team-template-lead-role-prompt",
      "team-template-member-0-key",
      "team-template-member-0-display-name",
      "team-template-member-0-role-name",
      "team-template-member-0-role-prompt",
      "team-template-member-0-capacity",
      "team-template-member-0-task-assignment-mode",
      "team-template-member-0-enabled",
      "team-template-workflow",
      "team-template-max-teammates",
      "team-template-max-tasks",
      "team-template-max-replan-cycles",
      "team-template-policy",
      "team-template-preferences",
      "team-template-skill-policy",
      "team-template-tool-policy",
      "team-template-output-contract",
    ]) {
      expect(container.querySelector(`#${id}`), id).not.toBeNull();
    }
    expect(container.querySelector<HTMLTextAreaElement>("#team-template-policy")?.value).toContain(
      "test_required_when_applicable",
    );
  });

  it("offers only compatible bindings and opens quick-create with the slot capacity", () => {
    const props = editorProps({
      memberBindings: [
        {
          id: "binding-compatible",
          member_key: "backend",
          user_id: "engineer-1",
          display_name: "Engineer 1",
          capacity: 2,
          enabled: true,
        },
        {
          id: "binding-small",
          member_key: "backend",
          user_id: "engineer-2",
          capacity: 1,
          enabled: true,
        },
        {
          id: "binding-other-member",
          member_key: "designer",
          user_id: "designer-1",
          capacity: 4,
          enabled: true,
        },
      ],
      onCreateMemberBinding: vi.fn(),
    });
    renderEditor(props);

    const bindingSelect = container.querySelector<HTMLButtonElement>(
      "#team-template-member-0-binding-id",
    );
    expect(bindingSelect).not.toBeNull();
    act(() => bindingSelect?.click());
    expect(
      Array.from(document.querySelectorAll('[role="option"]')).map(
        (option) => option.textContent,
      ),
    ).toEqual([
      "panels.teamsPanels.templates.fields.unassignedMember",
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
            path: "members[0].role.role_prompt",
            code: "invalid_role",
            message: "Referenced role prompt is invalid",
            severity: "warning",
          },
          {
            path: "members[1].role.name",
            code: "unmapped_server_code",
            message: "Unmapped server message",
            severity: "error",
          },
        ],
      }),
    );
    // 已知 code 走本地化文案，未映射的 code 保留服务端原文（不静默丢信息）。
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.validation.finding.invalid_role",
    );
    expect(container.textContent).toContain("Unmapped server message");
    // severity 徽标不再直出英文枚举值。
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.validation.severityWarning",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.templates.validation.severityError",
    );
    expect(
      container.querySelector('a[href="#team-template-member-0-role-prompt"]'),
    ).not.toBeNull();
  });

  it("blocks invalid saves, then sends a normalized valid config to the parent", () => {
    const props = editorProps({
      config: { ...validConfig, template_key: "Bad Key" },
      definition: null,
      mode: "create",
    });
    renderEditor(props);

    const createButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.create"),
    );
    expect(createButton).toBeDefined();
    act(() => createButton?.click());
    expect(props.onSave).not.toHaveBeenCalled();
    expect(container.textContent).toContain("invalid_template_key");

    const correctedProps = editorProps({
      config: { ...validConfig, template_key: " engineering-team " },
      definition: null,
      mode: "create",
    });
    renderEditor(correctedProps);
    const correctedButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.create"),
    );
    act(() => correctedButton?.click());
    expect(correctedProps.onSave).toHaveBeenCalledWith(
      expect.objectContaining({ template_key: "engineering-team" }),
    );
  });

  it("gates validate, publish, and archive on explicit capabilities and draft status", () => {
    const missingCapabilities = editorProps({ capabilities: {} });
    renderEditor(missingCapabilities);
    const validateButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.validate"),
    );
    const publishButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.publish"),
    );
    expect(validateButton?.disabled).toBe(true);
    expect(publishButton?.disabled).toBe(true);
    expect(container.textContent).not.toContain("panels.teamsPanels.templates.actions.archive");

    const props = editorProps();
    renderEditor(props);
    const validate = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.validate"),
    );
    const publish = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.publish"),
    );
    const archive = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.archive"),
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
        button.textContent?.includes("panels.teamsPanels.templates.actions.publish"),
      ),
    ).toBe(false);
  });

  it("keeps expected-version and API mutation handling in the parent and disables controls while busy", () => {
  const props = editorProps({ busy: true });
    renderEditor(props);
    const saveButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.save"),
    );
    const validateButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("panels.teamsPanels.templates.actions.validate"),
    );
    expect(saveButton?.disabled).toBe(true);
    expect(validateButton?.disabled).toBe(true);
    expect(props.onPublish).not.toHaveBeenCalled();
    expect(props.onSave).not.toHaveBeenCalled();
  });
});
