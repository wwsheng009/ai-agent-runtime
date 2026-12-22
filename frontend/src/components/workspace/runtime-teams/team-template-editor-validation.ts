import {
  teamTemplateKeyPattern,
  teamTemplateLimits,
  teamTemplateSchemaVersion,
  teamRoleSpecSchemaVersion,
  type TeamTemplateCapabilities,
  type TeamTemplateConfig,
  type TeamTemplateEditorMode,
  type TeamTemplateLimits,
  type TeamTemplateValidationFinding,
  type TeamTemplateValidationSeverity,
} from "./team-template-editor-state";
import type { RuntimeRoleSpec } from "@/types/runtime";

function finding(
  path: string,
  code: string,
  message: string,
  severity: TeamTemplateValidationSeverity = "error",
): TeamTemplateValidationFinding {
  return { path, code, message, severity };
}

function validateKebabCase(
  value: unknown,
  path: string,
  code: string,
  label: string,
): TeamTemplateValidationFinding[] {
  if (
    typeof value !== "string" ||
    value.trim() === "" ||
    value.length > 64 ||
    !teamTemplateKeyPattern.test(value)
  ) {
    return [
      finding(
        path,
        code,
        `${label} must be a lowercase kebab-case key of at most 64 characters`,
      ),
    ];
  }
  return [];
}

function validateInteger(
  value: unknown,
  path: string,
  code: string,
  message: string,
  min: number,
  max: number,
): TeamTemplateValidationFinding[] {
  if (
    typeof value !== "number" ||
    !Number.isSafeInteger(value) ||
    value < min ||
    value > max
  ) {
    return [finding(path, code, message)];
  }
  return [];
}

function validateRoleSpec(
  role: unknown,
  path: string,
): TeamTemplateValidationFinding[] {
  const value = role as Partial<RuntimeRoleSpec> | null | undefined;
  const issues: TeamTemplateValidationFinding[] = [];
  if (
    value?.schema_version !== undefined &&
    value.schema_version !== teamRoleSpecSchemaVersion
  ) {
    issues.push(
      finding(
        `${path}.schema_version`,
        "invalid_role_schema_version",
        `Role schema version must be ${teamRoleSpecSchemaVersion}`,
      ),
    );
  }
  if (typeof value?.name !== "string" || value.name.trim() === "") {
    issues.push(
      finding(`${path}.name`, "invalid_role_name", "Role name is required"),
    );
  } else if (value.name.trim().length > 128) {
    issues.push(
      finding(
        `${path}.name`,
        "invalid_role_name",
        "Role name must be at most 128 characters",
      ),
    );
  }
  if (
    value?.max_turns !== undefined &&
    (typeof value.max_turns !== "number" ||
      !Number.isSafeInteger(value.max_turns) ||
      value.max_turns < 0 ||
      value.max_turns > 10000)
  ) {
    issues.push(
      finding(
        `${path}.max_turns`,
        "invalid_max_turns",
        "Max turns must be an integer between 0 and 10000",
      ),
    );
  }
  return issues;
}

/** Validate the local subset of the real Team Template v1 server contract. */
export function validateTeamTemplateConfig(
  source: TeamTemplateConfig | null | undefined,
): TeamTemplateValidationFinding[] {
  const config = source as Partial<TeamTemplateConfig> | null | undefined;
  const issues: TeamTemplateValidationFinding[] = [];

  issues.push(
    ...validateInteger(
      config?.schema_version,
      "schema_version",
      "unsupported_schema_version",
      "Schema version must be 1",
      teamTemplateSchemaVersion,
      teamTemplateSchemaVersion,
    ),
  );
  issues.push(
    ...validateKebabCase(
      config?.template_key,
      "template_key",
      "invalid_template_key",
      "Template key",
    ),
  );
  if (typeof config?.name !== "string" || config.name.trim() === "") {
    issues.push(finding("name", "invalid_name", "Name is required"));
  }
  if (
    typeof config?.goal_template !== "string" ||
    config.goal_template.trim() === ""
  ) {
    issues.push(
      finding("goal_template", "invalid_goal_template", "Goal template is required"),
    );
  }
  issues.push(...validateRoleSpec(config?.lead, "lead"));

  if (!Array.isArray(config?.members) || config.members.length === 0) {
    issues.push(
      finding(
        "members",
        "invalid_member_count",
        `Members must contain between 1 and ${teamTemplateLimits.maxMembers} role slots`,
      ),
    );
  } else if (config.members.length > teamTemplateLimits.maxMembers) {
    issues.push(
      finding(
        "members",
        "invalid_member_count",
        `Members must contain between 1 and ${teamTemplateLimits.maxMembers} role slots`,
      ),
    );
  }

  const memberKeys = new Set<string>();
  let enabledCapacity = 0;
  const memberList = Array.isArray(config?.members) ? config.members : [];
  for (const [index, member] of memberList.entries()) {
    const basePath = `members[${index}]`;
    if (!member || typeof member !== "object") {
      issues.push(finding(basePath, "invalid_member", "Member must be an object"));
      continue;
    }
    issues.push(
      ...validateKebabCase(
        member.member_key,
        `${basePath}.member_key`,
        "invalid_member_key",
        "Member key",
      ),
    );
    if (typeof member.member_key === "string" && member.member_key.trim()) {
      if (memberKeys.has(member.member_key)) {
        issues.push(
          finding(
            `${basePath}.member_key`,
            "duplicate_member_key",
            "Member key must be unique within the Template",
          ),
        );
      }
      memberKeys.add(member.member_key);
    }
    if (
      typeof member.display_name !== "string" ||
      member.display_name.trim() === ""
    ) {
      issues.push(
        finding(
          `${basePath}.display_name`,
          "invalid_display_name",
          "Display name is required",
        ),
      );
    }
    issues.push(
      ...validateRoleSpec(member.role, `${basePath}.role`),
    );
    issues.push(
      ...validateInteger(
        member.capacity,
        `${basePath}.capacity`,
        "invalid_capacity",
        "Capacity must be an integer between 0 and 128; enabled members require at least 1",
        0,
        teamTemplateLimits.maxMembers,
      ),
    );
    if (member.enabled && member.capacity === 0) {
      issues.push(
        finding(
          `${basePath}.capacity`,
          "enabled_capacity_required",
          "Enabled members must have capacity greater than 0",
        ),
      );
    }
    if (member.enabled && Number.isSafeInteger(member.capacity) && member.capacity > 0) {
      enabledCapacity += member.capacity;
    }
    if (
      member.task_assignment_mode !== "" &&
      member.task_assignment_mode !== "pinned-or-role-match" &&
      member.task_assignment_mode !== "role-match"
    ) {
      issues.push(
        finding(
          `${basePath}.task_assignment_mode`,
          "invalid_task_assignment_mode",
          "Task assignment mode must be pinned-or-role-match or role-match",
        ),
      );
    }
  }

  const workflow = config?.workflow;
  if (workflow !== undefined && workflow !== null) {
    if (typeof workflow !== "object" || Array.isArray(workflow)) {
      issues.push(
        finding(
          "workflow",
          "invalid_workflow",
          "Embedded workflow must be a JSON object",
        ),
      );
    } else {
      const workflowObject = workflow as Record<string, unknown>;
      if (
        workflowObject.workflow_key !== undefined &&
        workflowObject.workflow_key !== ""
      ) {
        issues.push(
          ...validateKebabCase(
            String(workflowObject.workflow_key),
            "workflow.workflow_key",
            "invalid_workflow_key",
            "Workflow key",
          ),
        );
      }
      if (
        workflowObject.phases !== undefined &&
        !Array.isArray(workflowObject.phases)
      ) {
        issues.push(
          finding(
            "workflow.phases",
            "invalid_workflow_phases",
            "Workflow phases must be an array",
          ),
        );
      }
      if (
        String(
          (config as Record<string, unknown> | undefined)?.planning_mode ?? "",
        )
          .trim()
          .toLowerCase() === "goal_driven"
      ) {
        issues.push(
          finding(
            "workflow",
            "goal_driven_workflow_conflict",
            "Goal-driven Templates must omit workflow",
          ),
        );
      }
    }
  }

  const limits = config?.limits as Partial<TeamTemplateLimits> | undefined;
  issues.push(
    ...validateInteger(
      limits?.max_teammates,
      "limits.max_teammates",
      "invalid_max_teammates",
      "Max teammates must be an integer between 1 and 128",
      1,
      teamTemplateLimits.maxMembers,
    ),
  );
  issues.push(
    ...validateInteger(
      limits?.max_tasks,
      "limits.max_tasks",
      "invalid_max_tasks",
      "Max tasks must be an integer between 1 and 1000",
      1,
      teamTemplateLimits.maxTasks,
    ),
  );
  issues.push(
    ...validateInteger(
      limits?.max_replan_cycles,
      "limits.max_replan_cycles",
      "invalid_max_replan_cycles",
      "Max replan cycles must be an integer between 0 and 10",
      0,
      teamTemplateLimits.maxReplanCycles,
    ),
  );
  if (
    typeof limits?.max_teammates === "number" &&
    Number.isSafeInteger(limits.max_teammates) &&
    limits.max_teammates < enabledCapacity
  ) {
    issues.push(
      finding(
        "limits.max_teammates",
        "max_teammates_below_enabled_capacity",
        "Max teammates cannot be lower than the combined capacity of enabled members",
      ),
    );
  }

  return issues;
}

export const validateTeamTemplate = validateTeamTemplateConfig;

const memberFieldIds: Record<string, string> = {
  member_key: "key",
  display_name: "display-name",
  "role.name": "role-name",
  "role.description": "role-description",
  "role.role_prompt": "role-prompt",
  capacity: "capacity",
  task_assignment_mode: "task-assignment-mode",
  enabled: "enabled",
};

/** Convert a server/local finding path into an editor control anchor. */
export function getTeamTemplateFieldId(path: string): string {
  let normalizedPath = path.trim();
  if (normalizedPath.startsWith("template.")) {
    normalizedPath = normalizedPath.slice("template.".length);
  }
  const memberMatch = /^members\[(\d+)\](?:\.(.+))?$/.exec(normalizedPath);
  if (memberMatch) {
    const index = memberMatch[1];
    const memberField = memberMatch[2];
    if (!memberField) {
      return "team-template-members";
    }
    if (memberField === "role" || memberField.startsWith("role.")) {
      return `team-template-member-${index}-${
        memberFieldIds[memberField] ?? "role-name"
      }`;
    }
    return `team-template-member-${index}-${memberFieldIds[memberField] ?? "key"}`;
  }
  if (normalizedPath === "lead" || normalizedPath.startsWith("lead.")) {
    return normalizedPath === "lead.role_prompt"
      ? "team-template-lead-role-prompt"
      : "team-template-lead-role-name";
  }
  const direct: Record<string, string> = {
    config: "team-template-schema-version",
    schema_version: "team-template-schema-version",
    template_key: "team-template-key",
    name: "team-template-name",
    description: "team-template-description",
    goal_template: "team-template-goal-template",
    "lead.name": "team-template-lead-role-name",
    "lead.description": "team-template-lead-role-description",
    "lead.role_prompt": "team-template-lead-role-prompt",
    workflow: "team-template-workflow",
    members: "team-template-members",
    "limits.max_teammates": "team-template-max-teammates",
    "limits.max_tasks": "team-template-max-tasks",
    "limits.max_replan_cycles": "team-template-max-replan-cycles",
    policy: "team-template-policy",
    preferences: "team-template-preferences",
    skill_policy: "team-template-skill-policy",
    tool_policy: "team-template-tool-policy",
    output_contract: "team-template-output-contract",
  };
  const directTarget = direct[normalizedPath];
  if (directTarget) {
    return directTarget;
  }
  const jsonField = (
    [
      "workflow",
      "policy",
      "preferences",
      "skill_policy",
      "tool_policy",
      "output_contract",
    ] as const
  ).find(
    (field) =>
      normalizedPath.startsWith(`${field}.`) ||
      normalizedPath.startsWith(`${field}[`),
  );
  return jsonField
    ? `team-template-${jsonField.replaceAll("_", "-")}`
    : "team-template-schema-version";
}

export const getTeamTemplateFindingTargetId = getTeamTemplateFieldId;

export function isTeamTemplateCapabilitySupported(
  capabilities: TeamTemplateCapabilities | null | undefined,
  capability: string,
): boolean {
  return capabilities?.[capability] === "supported";
}

export function isTeamTemplateCreateMode(mode: TeamTemplateEditorMode): boolean {
  return mode === "create" || mode === "new";
}

export function isTeamTemplateReadOnlyMode(mode: TeamTemplateEditorMode): boolean {
  return mode === "view" || mode === "inspect";
}
