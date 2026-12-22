import { describe, expect, it } from "vitest";

import {
  createTeamTemplateDraft,
  isLegacyTeamTemplateConfig,
  normalizeTeamTemplateConfig,
  type TeamTemplateConfig,
} from "./team-template-editor-state";
import {
  getTeamTemplateFieldId,
  isTeamTemplateCapabilitySupported,
  validateTeamTemplateConfig,
} from "./team-template-editor-validation";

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

describe("Team Template editor state", () => {
  it("creates an independent v1 draft and preserves all JSON settings", () => {
    const draft = createTeamTemplateDraft(validConfig);
    expect(draft.schema_version).toBe(1);
    expect(draft.template_key).toBe("engineering-team");
    expect(draft.lead.name).toBe("Team Lead");
    expect(draft.members[0]?.role.name).toBe("Backend Engineer");
    expect(draft.policy).toEqual(validConfig.policy);
    expect(draft.preferences).toEqual(validConfig.preferences);
    expect(draft.skill_policy).toEqual(validConfig.skill_policy);
    expect(draft.tool_policy).toEqual(validConfig.tool_policy);
    expect(draft.output_contract).toEqual(validConfig.output_contract);
    expect(draft.workflow).toEqual(validConfig.workflow);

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

    expect(isLegacyTeamTemplateConfig(legacy)).toBe(true);

    const draft = createTeamTemplateDraft(
      legacy as unknown as Partial<TeamTemplateConfig>,
      { fallbackName: "dispatch-def" },
    );
    expect(draft.schema_version).toBe(1);
    expect(draft.name).toBe("dispatch-def");
    expect(draft.template_key).toBe("dispatch-def");
    expect(draft.goal_template).toBe("Create the report file.");
    expect(draft.members.map((member) => member.display_name)).toStrictEqual([
      "writer",
      "reviewer",
    ]);
    expect(draft.members.every((member) => member.enabled)).toBe(true);
    expect(draft.limits.max_teammates).toBe(3);

    // A v1 config must not be treated as legacy.
    expect(isLegacyTeamTemplateConfig(validConfig)).toBe(false);
  });

  it("normalizes editable text without changing the embedded role contract", () => {
    const dirty = createTeamTemplateDraft({
      ...validConfig,
      template_key: " engineering-team ",
      name: " Engineering Team ",
      lead: { ...validConfig.lead, name: " Team Lead " },
      members: [
        {
          ...validConfig.members[0]!,
          member_key: " backend ",
          display_name: " Backend Engineer ",
          role: { ...validConfig.members[0]!.role, name: " Backend Engineer " },
          task_assignment_mode: "",
        },
      ],
    });
    const normalized = normalizeTeamTemplateConfig(dirty);
    expect(normalized).toMatchObject({
      template_key: "engineering-team",
      name: "Engineering Team",
      lead: expect.objectContaining({ name: "Team Lead" }),
      members: [
        {
          member_key: "backend",
          display_name: "Backend Engineer",
          role: expect.objectContaining({ name: "Backend Engineer" }),
          task_assignment_mode: "",
        },
      ],
    });
  });

  it("returns addressable required, kebab-case, range, capacity, and limit findings", () => {
    const findings = validateTeamTemplateConfig({
      ...validConfig,
      template_key: "Bad Key",
      name: "  ",
      goal_template: " ",
      lead: { schema_version: 1, name: "", max_turns: -1 },
      members: [
        {
          ...validConfig.members[0]!,
          member_key: "Backend Role",
          display_name: "",
          role: { schema_version: 1, name: "" },
          capacity: 3,
        },
      ],
      limits: { max_teammates: 2.5, max_tasks: 0, max_replan_cycles: 11 },
    });

    expect(findings).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ path: "template_key", code: "invalid_template_key" }),
        expect.objectContaining({ path: "name", code: "invalid_name" }),
        expect.objectContaining({ path: "goal_template", code: "invalid_goal_template" }),
        expect.objectContaining({ path: "lead.name", code: "invalid_role_name" }),
        expect.objectContaining({ path: "lead.max_turns", code: "invalid_max_turns" }),
        expect.objectContaining({ path: "members[0].member_key", code: "invalid_member_key" }),
        expect.objectContaining({ path: "members[0].display_name", code: "invalid_display_name" }),
        expect.objectContaining({ path: "members[0].role.name", code: "invalid_role_name" }),
        expect.objectContaining({ path: "limits.max_teammates", code: "invalid_max_teammates" }),
        expect.objectContaining({ path: "limits.max_tasks", code: "invalid_max_tasks" }),
        expect.objectContaining({ path: "limits.max_replan_cycles", code: "invalid_max_replan_cycles" }),
      ]),
    );
    expect(findings.every((finding) => finding.path && finding.code && finding.message && finding.severity)).toBe(true);
  });

  it("requires enabled capacity to fit max_teammates and validates embedded workflow", () => {
    const findings = validateTeamTemplateConfig({
      ...validConfig,
      workflow: {
        schema_version: 1,
        workflow_key: "Bad Workflow",
        name: "Bad",
        phases: "not-an-array",
      },
      limits: { ...validConfig.limits, max_teammates: 1 },
    });
    expect(findings).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          path: "workflow.workflow_key",
          code: "invalid_workflow_key",
        }),
        expect.objectContaining({
          path: "workflow.phases",
          code: "invalid_workflow_phases",
        }),
        expect.objectContaining({
          path: "limits.max_teammates",
          code: "max_teammates_below_enabled_capacity",
        }),
      ]),
    );

    const disabledSlot = validateTeamTemplateConfig({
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
    expect(getTeamTemplateFieldId("members[0].role.role_prompt")).toBe(
      "team-template-member-0-role-prompt",
    );
    expect(getTeamTemplateFieldId("lead.role_prompt")).toBe(
      "team-template-lead-role-prompt",
    );
    expect(getTeamTemplateFieldId("limits.max_tasks")).toBe("team-template-max-tasks");
    expect(getTeamTemplateFieldId("workflow")).toBe("team-template-workflow");
    expect(isTeamTemplateCapabilitySupported(undefined, "template_publish")).toBe(false);
    expect(isTeamTemplateCapabilitySupported({}, "template_publish")).toBe(false);
    expect(isTeamTemplateCapabilitySupported({ template_publish: "unknown" }, "template_publish")).toBe(false);
    expect(isTeamTemplateCapabilitySupported({ template_publish: "supported" }, "template_publish")).toBe(true);
  });
});
