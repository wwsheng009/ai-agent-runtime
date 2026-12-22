import type {
  RuntimePortableAgentDefinition,
  RuntimeRoleSpec,
} from "@/types/runtime";

import { normalizeRoleSpec } from "./team-template-editor-state";

/** Copy a file Agent Definition into the embedded Team RoleSpec schema. */
export function roleSpecFromAgentDefinition(
  definition: RuntimePortableAgentDefinition,
): RuntimeRoleSpec {
  const role: RuntimeRoleSpec = {
    schema_version: 1,
    name: definition.name ?? "",
  };
  if (definition.description) role.description = definition.description;
  if (definition.body) role.role_prompt = definition.body;
  if (definition.tools?.length || definition.disallowedTools?.length) {
    role.tool_policy = {
      ...(definition.tools?.length
        ? { allowlist: definition.tools.filter(Boolean) }
        : {}),
      ...(definition.disallowedTools?.length
        ? { denylist: definition.disallowedTools.filter(Boolean) }
        : {}),
      inherit_team_policy: true,
    };
  }
  if (definition.skills?.length) {
    role.skill_policy = {
      mode: "preferred",
      preferred: definition.skills.filter(Boolean),
    };
  }
  const preference: NonNullable<RuntimeRoleSpec["model_preference"]> = {};
  if (definition.provider) preference.provider = definition.provider;
  if (definition.model) preference.model = definition.model;
  if (definition.reasoning_effort) {
    preference.reasoning_effort = definition.reasoning_effort;
  }
  if (Object.keys(preference).length > 0) {
    role.model_preference = preference;
  }
  if (definition.permissionMode) role.permission_mode = definition.permissionMode;
  if (definition.sandbox) role.sandbox = definition.sandbox;
  if (typeof definition.read_only === "boolean") {
    role.read_only = definition.read_only;
  }
  if (
    typeof definition.max_turns === "number" &&
    Number.isFinite(definition.max_turns) &&
    definition.max_turns > 0
  ) {
    role.max_turns = definition.max_turns;
  }
  if (definition.completionRequirement) {
    role.completion_requirement = definition.completionRequirement;
  }
  return normalizeRoleSpec(role);
}
