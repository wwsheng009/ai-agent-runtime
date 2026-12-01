import {
  teamBlueprintKeyPattern,
  teamBlueprintLimits,
  teamBlueprintSchemaVersion,
  type TeamBlueprintCapabilities,
  type TeamBlueprintConfig,
  type TeamBlueprintEditorMode,
  type TeamBlueprintLimits,
  type TeamBlueprintProfileReference,
  type TeamBlueprintValidationFinding,
  type TeamBlueprintValidationSeverity,
} from "./team-blueprint-editor-state";

function finding(
  path: string,
  code: string,
  message: string,
  severity: TeamBlueprintValidationSeverity = "error",
): TeamBlueprintValidationFinding {
  return { path, code, message, severity };
}

function validateKebabCase(
  value: unknown,
  path: string,
  code: string,
  label: string,
): TeamBlueprintValidationFinding[] {
  if (
    typeof value !== "string" ||
    value.trim() === "" ||
    value.length > 64 ||
    !teamBlueprintKeyPattern.test(value)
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
): TeamBlueprintValidationFinding[] {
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

function validateProfileReference(
  reference: unknown,
  path: string,
): TeamBlueprintValidationFinding[] {
  const ref = reference as Partial<TeamBlueprintProfileReference> | null | undefined;
  const issues = validateKebabCase(
    ref?.profile_key,
    `${path}.profile_key`,
    "invalid_profile_key",
    "Profile key",
  );
  if (
    ref?.version !== undefined &&
    (typeof ref.version !== "number" ||
      !Number.isSafeInteger(ref.version) ||
      ref.version < 0)
  ) {
    issues.push(
      finding(
        `${path}.version`,
        "invalid_profile_version",
        "Profile version must be an integer of zero or greater",
      ),
    );
  }
  return issues;
}

/** Validate the local subset of the real Team Blueprint v1 server contract. */
export function validateTeamBlueprintConfig(
  source: TeamBlueprintConfig | null | undefined,
): TeamBlueprintValidationFinding[] {
  const config = source as Partial<TeamBlueprintConfig> | null | undefined;
  const issues: TeamBlueprintValidationFinding[] = [];

  issues.push(
    ...validateInteger(
      config?.schema_version,
      "schema_version",
      "unsupported_schema_version",
      "Schema version must be 1",
      teamBlueprintSchemaVersion,
      teamBlueprintSchemaVersion,
    ),
  );
  issues.push(
    ...validateKebabCase(
      config?.blueprint_key,
      "blueprint_key",
      "invalid_blueprint_key",
      "Blueprint key",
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
  issues.push(
    ...validateProfileReference(config?.lead_profile_ref, "lead_profile_ref"),
  );

  if (!Array.isArray(config?.members) || config.members.length === 0) {
    issues.push(
      finding(
        "members",
        "invalid_member_count",
        `Members must contain between 1 and ${teamBlueprintLimits.maxMembers} role slots`,
      ),
    );
  } else if (config.members.length > teamBlueprintLimits.maxMembers) {
    issues.push(
      finding(
        "members",
        "invalid_member_count",
        `Members must contain between 1 and ${teamBlueprintLimits.maxMembers} role slots`,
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
            "Member key must be unique within the Blueprint",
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
      ...validateProfileReference(member.profile_ref, `${basePath}.profile_ref`),
    );
    issues.push(
      ...validateInteger(
        member.capacity,
        `${basePath}.capacity`,
        "invalid_capacity",
        "Capacity must be an integer between 0 and 128; enabled members require at least 1",
        0,
        teamBlueprintLimits.maxMembers,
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

  const workflow = config?.workflow_ref;
  if (workflow !== undefined && workflow !== null) {
    issues.push(
      ...validateKebabCase(
        workflow.workflow_key,
        "workflow_ref.workflow_key",
        "invalid_workflow_key",
        "Workflow key",
      ),
    );
    issues.push(
      ...validateInteger(
        workflow.version,
        "workflow_ref.version",
        "invalid_workflow_version",
        "Workflow version must be a positive integer",
        1,
        Number.MAX_SAFE_INTEGER,
      ),
    );
  }

  const limits = config?.limits as Partial<TeamBlueprintLimits> | undefined;
  issues.push(
    ...validateInteger(
      limits?.max_teammates,
      "limits.max_teammates",
      "invalid_max_teammates",
      "Max teammates must be an integer between 1 and 128",
      1,
      teamBlueprintLimits.maxMembers,
    ),
  );
  issues.push(
    ...validateInteger(
      limits?.max_tasks,
      "limits.max_tasks",
      "invalid_max_tasks",
      "Max tasks must be an integer between 1 and 1000",
      1,
      teamBlueprintLimits.maxTasks,
    ),
  );
  issues.push(
    ...validateInteger(
      limits?.max_replan_cycles,
      "limits.max_replan_cycles",
      "invalid_max_replan_cycles",
      "Max replan cycles must be an integer between 0 and 10",
      0,
      teamBlueprintLimits.maxReplanCycles,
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

export const validateTeamBlueprint = validateTeamBlueprintConfig;

const memberFieldIds: Record<string, string> = {
  member_key: "key",
  display_name: "display-name",
  "profile_ref.profile_key": "profile-key",
  "profile_ref.version": "profile-version",
  capacity: "capacity",
  task_assignment_mode: "task-assignment-mode",
  enabled: "enabled",
};

/** Convert a server/local finding path into an editor control anchor. */
export function getTeamBlueprintFieldId(path: string): string {
  const normalizedPath = path.trim();
  const memberMatch = /^members\[(\d+)\](?:\.(.+))?$/.exec(normalizedPath);
  if (memberMatch) {
    const index = memberMatch[1];
    const memberField = memberMatch[2];
    if (!memberField) {
      return "team-blueprint-members";
    }
    return `team-blueprint-member-${index}-${memberFieldIds[memberField] ?? "key"}`;
  }
  const direct: Record<string, string> = {
    config: "team-blueprint-schema-version",
    schema_version: "team-blueprint-schema-version",
    blueprint_key: "team-blueprint-key",
    name: "team-blueprint-name",
    description: "team-blueprint-description",
    goal_template: "team-blueprint-goal-template",
    "lead_profile_ref.profile_key": "team-blueprint-lead-profile-key",
    "lead_profile_ref.version": "team-blueprint-lead-profile-version",
    workflow_ref: "team-blueprint-workflow-key",
    "workflow_ref.workflow_key": "team-blueprint-workflow-key",
    "workflow_ref.version": "team-blueprint-workflow-version",
    members: "team-blueprint-members",
    "limits.max_teammates": "team-blueprint-max-teammates",
    "limits.max_tasks": "team-blueprint-max-tasks",
    "limits.max_replan_cycles": "team-blueprint-max-replan-cycles",
    policy: "team-blueprint-policy",
    preferences: "team-blueprint-preferences",
    skill_policy: "team-blueprint-skill-policy",
    tool_policy: "team-blueprint-tool-policy",
    output_contract: "team-blueprint-output-contract",
  };
  const directTarget = direct[normalizedPath];
  if (directTarget) {
    return directTarget;
  }
  const jsonField = (
    [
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
    ? `team-blueprint-${jsonField.replaceAll("_", "-")}`
    : "team-blueprint-schema-version";
}

export const getTeamBlueprintFindingTargetId = getTeamBlueprintFieldId;

export function isTeamBlueprintCapabilitySupported(
  capabilities: TeamBlueprintCapabilities | null | undefined,
  capability: string,
): boolean {
  return capabilities?.[capability] === "supported";
}

export function isTeamBlueprintCreateMode(mode: TeamBlueprintEditorMode): boolean {
  return mode === "create" || mode === "new";
}

export function isTeamBlueprintReadOnlyMode(mode: TeamBlueprintEditorMode): boolean {
  return mode === "view" || mode === "inspect";
}
