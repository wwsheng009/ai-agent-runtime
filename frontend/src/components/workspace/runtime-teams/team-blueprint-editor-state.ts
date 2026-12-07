export const teamBlueprintSchemaVersion = 1;
export const teamBlueprintKeyPattern = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

export const teamBlueprintLimits = {
  maxMembers: 128,
  maxTasks: 1000,
  maxReplanCycles: 10,
} as const;

export type TeamBlueprintJsonValue =
  | null
  | boolean
  | number
  | string
  | TeamBlueprintJsonValue[]
  | { [key: string]: TeamBlueprintJsonValue };

export type TeamBlueprintProfileReference = {
  profile_key: string;
  version: number;
};

export type TeamBlueprintWorkflowReference = {
  workflow_key: string;
  version: number;
};

export type TeamBlueprintMember = {
  member_key: string;
  display_name: string;
  profile_ref: TeamBlueprintProfileReference;
  binding_id?: string;
  capacity: number;
  task_assignment_mode: string;
  enabled: boolean;
};

export type TeamBlueprintLimits = {
  max_teammates: number;
  max_tasks: number;
  max_replan_cycles: number;
};

/**
 * Local compatibility type for the runtime's Team Blueprint v1 JSON object.
 * The API currently exposes config as JSON rather than as a shared frontend
 * type, so this file intentionally owns the editor's structural contract.
 */
export type TeamBlueprintConfig = {
  schema_version: number;
  blueprint_key: string;
  name: string;
  description?: string;
  goal_template: string;
  lead_profile_ref: TeamBlueprintProfileReference;
  members: TeamBlueprintMember[];
  workflow_ref?: TeamBlueprintWorkflowReference | null;
  policy?: TeamBlueprintJsonValue;
  preferences?: TeamBlueprintJsonValue;
  skill_policy?: TeamBlueprintJsonValue;
  tool_policy?: TeamBlueprintJsonValue;
  output_contract?: TeamBlueprintJsonValue;
  limits: TeamBlueprintLimits;
} & Record<string, unknown>;

export type TeamBlueprintDefinition = {
  id: string;
  owner_id?: string;
  workspace_id?: string;
  name: string;
  description?: string;
  status?: string;
  version: number;
  published_version?: number;
  config?: unknown;
  archived_at?: string | null;
  created_at?: string;
  updated_at?: string;
};

export type TeamBlueprintVersion = {
  id?: string;
  definition_id?: string;
  version: number;
  schema_version?: number;
  config?: unknown;
  resolved_profiles?: unknown[];
  resolved_workflow?: unknown | null;
  content_hash?: string;
  created_by?: string;
  created_at?: string;
  published?: boolean;
};

export type TeamBlueprintCapabilityState = string | undefined;
export type TeamBlueprintCapabilities = Record<
  string,
  TeamBlueprintCapabilityState
>;

export type TeamBlueprintValidationSeverity =
  "error" | "warning" | "info" | string;

export type TeamBlueprintValidationFinding = {
  path: string;
  code: string;
  message: string;
  severity: TeamBlueprintValidationSeverity;
};

export type TeamBlueprintValidationReport = {
  definition_id?: string;
  version?: number;
  valid?: boolean;
  findings?: TeamBlueprintValidationFinding[];
};

export type TeamBlueprintEditorMode =
  "create" | "edit" | "view" | "inspect" | "new" | "existing";

export type TeamBlueprintConfigJsonField =
  "policy" | "preferences" | "skill_policy" | "tool_policy" | "output_contract";

export type TeamBlueprintReferenceOption = {
  key: string;
  label: string;
  version: number;
};

export function createTeamBlueprintMemberDraft(): TeamBlueprintMember {
  return {
    member_key: "",
    display_name: "",
    profile_ref: {
      profile_key: "",
      version: 0,
    },
    binding_id: "",
    capacity: 1,
    task_assignment_mode: "pinned-or-role-match",
    enabled: true,
  };
}

function cloneJsonValue(value: unknown): TeamBlueprintJsonValue | undefined {
  if (value === undefined) {
    return undefined;
  }
  if (value === null || typeof value !== "object") {
    return value as TeamBlueprintJsonValue;
  }
  if (Array.isArray(value)) {
    return value.map((item) => cloneJsonValue(item) ?? null);
  }
  const result: { [key: string]: TeamBlueprintJsonValue } = {};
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

function normalizeProfileReference(
  source:
    | (Partial<TeamBlueprintProfileReference> & Record<string, unknown>)
    | null
    | undefined,
): TeamBlueprintProfileReference {
  return {
    profile_key: asString(source?.profile_key),
    version: asNumber(source?.version, 0),
  };
}

function normalizeMember(
  source: Partial<TeamBlueprintMember> & Record<string, unknown>,
): TeamBlueprintMember {
  const profileRef = source.profile_ref as
    | (Partial<TeamBlueprintProfileReference> & Record<string, unknown>)
    | null
    | undefined;
  return {
    member_key: asString(source.member_key),
    display_name: asString(source.display_name),
    profile_ref: normalizeProfileReference(
      profileRef ??
        ({
          profile_key: source.profile_key,
          version: source.version,
        } as Partial<TeamBlueprintProfileReference> & Record<string, unknown>),
    ),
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

export function isLegacyTeamBlueprintConfig(raw: Record<string, unknown> | null | undefined): boolean {
  if (!raw) return false;
  if (raw.schema_version !== undefined || raw.blueprint_key !== undefined) {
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
      "role" in (member as Record<string, unknown>),
  );
}

/**
 * Map a pre-1.0 definition config onto the v1 editor draft so legacy definitions
 * stay editable instead of opening a blank form that would overwrite data.
 */
function legacyConfigToDraft(
  raw: Record<string, unknown>,
  fallbackName?: string,
): Partial<TeamBlueprintConfig> {
  const name = asString(raw.name) || asString(fallbackName);
  const legacyMembers = Array.isArray(raw.members) ? raw.members : [];
  const tasks = Array.isArray(raw.tasks) ? raw.tasks : [];
  const firstTask = tasks[0] as Record<string, unknown> | undefined;
  return {
    schema_version: teamBlueprintSchemaVersion,
    blueprint_key: asString(raw.blueprint_key) || legacyKeyFromName(name),
    name,
    description: asString(raw.description),
    goal_template:
      asString(raw.goal_template) ||
      asString(firstTask?.goal) ||
      asString(firstTask?.title),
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
          profile_ref: { profile_key: "", version: 0 },
          capacity: 1,
          task_assignment_mode: "pinned-or-role-match",
          enabled: true,
        } satisfies TeamBlueprintMember;
      }),
    limits: {
      max_teammates: asNumber(raw.max_teammates, legacyMembers.length || 1),
      max_tasks: asNumber(raw.max_tasks, 100),
      max_replan_cycles: asNumber(raw.max_replan_cycles, 0),
    },
  } as Partial<TeamBlueprintConfig>;
}

export function createTeamBlueprintDraft(
  source?: Partial<TeamBlueprintConfig> | null,
  options?: { fallbackName?: string },
): TeamBlueprintConfig {
  const raw = source as
    (Partial<TeamBlueprintConfig> & Record<string, unknown>) | null | undefined;
  const migrated = isLegacyTeamBlueprintConfig(raw)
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
            member as Partial<TeamBlueprintMember> & Record<string, unknown>,
          ),
        )
    : [];
  const workflow = migrated?.workflow_ref;
  const workflowRef =
    workflow && typeof workflow === "object"
      ? {
          workflow_key: asString(
            (workflow as Record<string, unknown>).workflow_key,
          ),
          version: asNumber((workflow as Record<string, unknown>).version, 0),
        }
      : undefined;

  const draft: TeamBlueprintConfig = {
    schema_version: asNumber(migrated?.schema_version, teamBlueprintSchemaVersion),
    blueprint_key: asString(migrated?.blueprint_key),
    name: asString(migrated?.name),
    description: asString(migrated?.description),
    goal_template: asString(migrated?.goal_template),
    lead_profile_ref: normalizeProfileReference(
      (migrated?.lead_profile_ref as
        | (Partial<TeamBlueprintProfileReference> & Record<string, unknown>)
        | null
        | undefined) ?? undefined,
    ),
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
        (migrated?.limits as Record<string, unknown> | undefined)?.max_replan_cycles,
        0,
      ),
    },
  };

  if (workflowRef) {
    draft.workflow_ref = workflowRef;
  }

  for (const field of [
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

export function normalizeTeamBlueprintConfig(
  source: TeamBlueprintConfig,
): TeamBlueprintConfig {
  const draft = createTeamBlueprintDraft(source);
  draft.schema_version = source.schema_version;
  draft.goal_template = asString(source.goal_template);
  draft.description = asString(source.description).trim();
  draft.blueprint_key = source.blueprint_key.trim();
  draft.name = source.name.trim();
  draft.lead_profile_ref.profile_key =
    source.lead_profile_ref.profile_key.trim();
  draft.workflow_ref = source.workflow_ref
    ? {
        ...source.workflow_ref,
        workflow_key: source.workflow_ref.workflow_key.trim(),
      }
    : undefined;
  draft.members = draft.members.map((member) => ({
    ...member,
    member_key: member.member_key.trim(),
    display_name: member.display_name.trim(),
    profile_ref: {
      ...member.profile_ref,
      profile_key: member.profile_ref.profile_key.trim(),
    },
    task_assignment_mode: member.task_assignment_mode.trim(),
  }));
  return draft;
}
