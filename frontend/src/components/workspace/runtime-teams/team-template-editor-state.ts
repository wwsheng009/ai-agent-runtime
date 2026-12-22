import type {
  RuntimeRoleSpec,
  RuntimeTeamTemplate,
} from "@/types/runtime";

export const teamTemplateSchemaVersion = 1;
export const teamRoleSpecSchemaVersion = 1;
export const teamTemplateKeyPattern = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

export const teamTemplateLimits = {
  maxMembers: 128,
  maxTasks: 1000,
  maxReplanCycles: 10,
} as const;

export type TeamTemplateJsonValue =
  | null
  | boolean
  | number
  | string
  | TeamTemplateJsonValue[]
  | { [key: string]: TeamTemplateJsonValue };

export type TeamTemplateMember = {
  member_key: string;
  display_name: string;
  role: RuntimeRoleSpec;
  binding_id?: string;
  capacity: number;
  task_assignment_mode: string;
  enabled: boolean;
};

export type TeamTemplateLimits = {
  max_teammates: number;
  max_tasks: number;
  max_replan_cycles: number;
};

/**
 * Structural contract for the Team Template v1 JSON object edited by the
 * frontend. Members embed their RoleSpec directly; there is no Profile
 * reference or external role registry.
 */
export type TeamTemplateConfig = {
  schema_version: number;
  template_key: string;
  name: string;
  description?: string;
  goal_template: string;
  planning_mode?: string;
  lead: RuntimeRoleSpec;
  members: TeamTemplateMember[];
  workflow?: TeamTemplateJsonValue;
  policy?: TeamTemplateJsonValue;
  preferences?: TeamTemplateJsonValue;
  skill_policy?: TeamTemplateJsonValue;
  tool_policy?: TeamTemplateJsonValue;
  output_contract?: TeamTemplateJsonValue;
  limits: TeamTemplateLimits;
} & Record<string, unknown>;

export type TeamTemplateCapabilityState = string | undefined;
export type TeamTemplateCapabilities = Record<
  string,
  TeamTemplateCapabilityState
>;

export type TeamTemplateValidationSeverity =
  "error" | "warning" | "info" | string;

export type TeamTemplateValidationFinding = {
  path: string;
  code: string;
  message: string;
  severity: TeamTemplateValidationSeverity;
};

export type TeamTemplateValidationReport = {
  template_id?: string;
  version?: number;
  valid?: boolean;
  findings?: TeamTemplateValidationFinding[];
};

export type TeamTemplateEditorMode =
  "create" | "edit" | "view" | "inspect" | "new" | "existing";

export type TeamTemplateConfigJsonField =
  | "workflow"
  | "policy"
  | "preferences"
  | "skill_policy"
  | "tool_policy"
  | "output_contract";

export function emptyRoleSpec(name = ""): RuntimeRoleSpec {
  return {
    schema_version: teamRoleSpecSchemaVersion,
    name,
  };
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function cloneJsonValue(value: unknown): TeamTemplateJsonValue | undefined {
  if (value === undefined) {
    return undefined;
  }
  if (value === null || typeof value !== "object") {
    return value as TeamTemplateJsonValue;
  }
  if (Array.isArray(value)) {
    return value.map((item) => cloneJsonValue(item) ?? null);
  }
  const result: { [key: string]: TeamTemplateJsonValue } = {};
  for (const [key, item] of Object.entries(value)) {
    const cloned = cloneJsonValue(item);
    if (cloned !== undefined) {
      result[key] = cloned;
    }
  }
  return result;
}

function asNumber(value: unknown, fallback: number): number {
  return typeof value === "number" ? value : fallback;
}

function asString(value: unknown, fallback = ""): string {
  return typeof value === "string" ? value : fallback;
}

function cloneStringArray(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) {
    return undefined;
  }
  const items = value
    .filter((item): item is string => typeof item === "string")
    .map((item) => item.trim())
    .filter(Boolean);
  return items.length > 0 ? items : undefined;
}

function cloneObjectField<T>(value: unknown): T | undefined {
  if (!isPlainObject(value)) {
    return undefined;
  }
  const cloned = cloneJsonValue(value);
  return cloned as unknown as T;
}

/** Normalize an imported RoleSpec and keep only fields accepted by the server. */
export function normalizeRoleSpec(
  source: unknown,
  fallbackName = "",
): RuntimeRoleSpec {
  const raw = isPlainObject(source) ? source : {};
  const role: RuntimeRoleSpec = {
    schema_version: asNumber(raw.schema_version, teamRoleSpecSchemaVersion),
    name: asString(raw.name, fallbackName),
  };
  const description = asString(raw.description);
  if (description) role.description = description;
  const rolePrompt = asString(raw.role_prompt);
  if (rolePrompt) role.role_prompt = rolePrompt;
  const responsibilities = cloneStringArray(raw.responsibilities);
  if (responsibilities) role.responsibilities = responsibilities;
  const expertise = cloneStringArray(raw.expertise);
  if (expertise) role.expertise = expertise;
  const decisionPolicy = cloneStringArray(raw.decision_policy);
  if (decisionPolicy) role.decision_policy = decisionPolicy;
  const workingStyle = cloneObjectField<RuntimeRoleSpec["working_style"]>(
    raw.working_style,
  );
  if (workingStyle) role.working_style = workingStyle;
  const outputContract = cloneObjectField<RuntimeRoleSpec["output_contract"]>(
    raw.output_contract,
  );
  if (outputContract) role.output_contract = outputContract;
  const reviewPolicy = cloneObjectField<RuntimeRoleSpec["review_policy"]>(
    raw.review_policy,
  );
  if (reviewPolicy) role.review_policy = reviewPolicy;
  const toolPolicy = cloneObjectField<RuntimeRoleSpec["tool_policy"]>(
    raw.tool_policy,
  );
  if (toolPolicy) role.tool_policy = toolPolicy;
  const skillPolicy = cloneObjectField<RuntimeRoleSpec["skill_policy"]>(
    raw.skill_policy,
  );
  if (skillPolicy) role.skill_policy = skillPolicy;
  const modelPreference = cloneObjectField<RuntimeRoleSpec["model_preference"]>(
    raw.model_preference,
  );
  if (modelPreference) role.model_preference = modelPreference;
  const contextPolicy = cloneObjectField<RuntimeRoleSpec["context_policy"]>(
    raw.context_policy,
  );
  if (contextPolicy) role.context_policy = contextPolicy;
  if (typeof raw.read_only === "boolean") role.read_only = raw.read_only;
  const permissionMode = asString(raw.permission_mode);
  if (permissionMode) role.permission_mode = permissionMode;
  const sandbox = asString(raw.sandbox);
  if (sandbox) role.sandbox = sandbox;
  const maxTurns = raw.max_turns;
  if (typeof maxTurns === "number") role.max_turns = maxTurns;
  const completionRequirement = asString(raw.completion_requirement);
  if (completionRequirement) role.completion_requirement = completionRequirement;
  return role;
}

export function cloneRoleSpec(role: RuntimeRoleSpec): RuntimeRoleSpec {
  return normalizeRoleSpec(cloneJsonValue(role));
}

export function createTeamTemplateMemberDraft(): TeamTemplateMember {
  return {
    member_key: "",
    display_name: "",
    role: emptyRoleSpec(),
    binding_id: "",
    capacity: 1,
    task_assignment_mode: "pinned-or-role-match",
    enabled: true,
  };
}

function normalizeMember(
  source: Partial<TeamTemplateMember> & Record<string, unknown>,
): TeamTemplateMember {
  return {
    member_key: asString(source.member_key),
    display_name: asString(source.display_name),
    role: normalizeRoleSpec(source.role),
    binding_id: asString(source.binding_id),
    capacity: asNumber(source.capacity, 0),
    task_assignment_mode: asString(source.task_assignment_mode),
    enabled: Boolean(source.enabled),
  };
}

/** Derive a kebab-case key from a human readable name (legacy definitions only). */
function legacyKeyFromName(name: string): string {
  return name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 64);
}

export function isLegacyTeamTemplateConfig(
  raw: Record<string, unknown> | null | undefined,
): boolean {
  if (!raw) return false;
  if (raw.schema_version !== undefined || raw.template_key !== undefined) {
    return false;
  }
  const members: unknown = raw.members;
  if (!Array.isArray(members) || members.length === 0) {
    return false;
  }
  return members.some(
    (member) =>
      Boolean(member) &&
      typeof member === "object" &&
      typeof (member as Record<string, unknown>).role === "string",
  );
}

/**
 * Map a pre-1.0 definition config onto the v1 editor draft so legacy definitions
 * stay editable instead of opening a blank form that would overwrite data.
 */
function legacyConfigToDraft(
  raw: Record<string, unknown>,
  fallbackName?: string,
): Partial<TeamTemplateConfig> {
  const name = asString(raw.name) || asString(fallbackName);
  const legacyMembers = Array.isArray(raw.members) ? raw.members : [];
  const tasks = Array.isArray(raw.tasks) ? raw.tasks : [];
  const firstTask = tasks[0] as Record<string, unknown> | undefined;
  return {
    schema_version: teamTemplateSchemaVersion,
    template_key: asString(raw.template_key) || legacyKeyFromName(name),
    name,
    description: asString(raw.description),
    goal_template:
      asString(raw.goal_template) ||
      asString(firstTask?.goal) ||
      asString(firstTask?.title),
    lead: emptyRoleSpec("Lead"),
    members: legacyMembers
      .filter(
        (member): member is Record<string, unknown> =>
          Boolean(member) && typeof member === "object",
      )
      .map((member) => {
        const role = asString(member.role) || asString(member.id);
        return {
          member_key: legacyKeyFromName(asString(member.id) || role) || "member",
          display_name: role,
          role: emptyRoleSpec(role),
          capacity: 1,
          task_assignment_mode: "pinned-or-role-match",
          enabled: true,
        } satisfies TeamTemplateMember;
      }),
    limits: {
      max_teammates: asNumber(raw.max_teammates, legacyMembers.length || 1),
      max_tasks: asNumber(raw.max_tasks, 100),
      max_replan_cycles: asNumber(raw.max_replan_cycles, 0),
    },
  } as Partial<TeamTemplateConfig>;
}

export function createTeamTemplateDraft(
  source?: Partial<TeamTemplateConfig> | null,
  options?: { fallbackName?: string },
): TeamTemplateConfig {
  const raw = source as
    | (Partial<TeamTemplateConfig> & Record<string, unknown>)
    | null
    | undefined;
  const migrated = isLegacyTeamTemplateConfig(raw)
    ? legacyConfigToDraft(raw as Record<string, unknown>, options?.fallbackName)
    : raw;
  const sourceMembers: unknown = migrated?.members;
  const members = Array.isArray(sourceMembers)
    ? sourceMembers
        .filter(
          (member): member is Record<string, unknown> =>
            Boolean(member) && typeof member === "object",
        )
        .map((member) =>
          normalizeMember(
            member as Partial<TeamTemplateMember> & Record<string, unknown>,
          ),
        )
    : [];
  const planningMode = asString(migrated?.planning_mode).trim();
  const draft: TeamTemplateConfig = {
    schema_version: asNumber(
      migrated?.schema_version,
      teamTemplateSchemaVersion,
    ),
    template_key: asString(migrated?.template_key),
    name: asString(migrated?.name),
    description: asString(migrated?.description),
    goal_template: asString(migrated?.goal_template),
    ...(planningMode ? { planning_mode: planningMode } : {}),
    lead: normalizeRoleSpec(migrated?.lead, "Lead"),
    members,
    limits: {
      max_teammates: asNumber(
        (migrated?.limits as Record<string, unknown> | undefined)?.max_teammates,
        1,
      ),
      max_tasks: asNumber(
        (migrated?.limits as Record<string, unknown> | undefined)?.max_tasks,
        100,
      ),
      max_replan_cycles: asNumber(
        (migrated?.limits as Record<string, unknown> | undefined)
          ?.max_replan_cycles,
        0,
      ),
    },
  };

  for (const field of [
    "workflow",
    "policy",
    "preferences",
    "skill_policy",
    "tool_policy",
    "output_contract",
  ] as const) {
    const value = cloneJsonValue(migrated?.[field]);
    if (value !== undefined) {
      draft[field] = value;
    }
  }

  return draft;
}

export function createTeamTemplateDraftFromDefinition(
  definition: Pick<RuntimeTeamTemplate, "config" | "name">,
): TeamTemplateConfig {
  return createTeamTemplateDraft(
    definition.config as Partial<TeamTemplateConfig>,
    { fallbackName: definition.name },
  );
}

function normalizeRoleForSave(role: RuntimeRoleSpec): RuntimeRoleSpec {
  const normalized = cloneRoleSpec(role);
  normalized.name = normalized.name.trim();
  if (normalized.description !== undefined) {
    normalized.description = normalized.description.trim();
  }
  if (normalized.role_prompt !== undefined) {
    normalized.role_prompt = normalized.role_prompt.trim();
  }
  if (normalized.permission_mode !== undefined) {
    normalized.permission_mode = normalized.permission_mode.trim();
  }
  if (normalized.sandbox !== undefined) {
    normalized.sandbox = normalized.sandbox.trim();
  }
  if (normalized.completion_requirement !== undefined) {
    normalized.completion_requirement =
      normalized.completion_requirement.trim();
  }
  if (normalized.model_preference) {
    const preference = { ...normalized.model_preference };
    if (typeof preference.provider === "string") {
      preference.provider = preference.provider.trim();
      if (!preference.provider) delete preference.provider;
    }
    if (typeof preference.model === "string") {
      preference.model = preference.model.trim();
      if (!preference.model) delete preference.model;
    }
    if (typeof preference.reasoning_effort === "string") {
      preference.reasoning_effort = preference.reasoning_effort.trim();
      if (!preference.reasoning_effort) delete preference.reasoning_effort;
    }
    if (
      preference.provider === undefined &&
      preference.model === undefined &&
      preference.reasoning_effort === undefined
    ) {
      delete normalized.model_preference;
    } else {
      normalized.model_preference = preference;
    }
  }
  return normalized;
}

export function normalizeTeamTemplateConfig(
  source: TeamTemplateConfig,
): TeamTemplateConfig {
  const draft = createTeamTemplateDraft(source);
  draft.schema_version = source.schema_version;
  draft.goal_template = asString(source.goal_template);
  draft.description = asString(source.description).trim();
  draft.template_key = source.template_key.trim();
  draft.name = source.name.trim();
  const planningMode = asString(source.planning_mode).trim();
  if (planningMode) {
    draft.planning_mode = planningMode;
  } else {
    delete draft.planning_mode;
  }
  draft.lead = normalizeRoleForSave(source.lead);
  draft.members = draft.members.map((member) => ({
    ...member,
    member_key: member.member_key.trim(),
    display_name: member.display_name.trim(),
    role: normalizeRoleForSave(member.role),
    task_assignment_mode: member.task_assignment_mode.trim(),
  }));
  return draft;
}
