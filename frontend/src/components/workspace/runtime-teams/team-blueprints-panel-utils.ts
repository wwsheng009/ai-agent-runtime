import type {
  RuntimeTeamProfile,
  RuntimeTeamWorkflow,
} from "@/types/runtime";

import type { TeamBlueprintReferenceOption } from "./team-blueprint-editor-state";

export const teamDefinitionConflictCode = "TEAM_DEFINITION_VERSION_CONFLICT";

export function getTeamBlueprintErrorMessage(
  error: unknown,
  fallback: string,
): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

export function buildTeamBlueprintProfileOptions(
  profiles: readonly RuntimeTeamProfile[],
  builtIns: readonly {
    version: number;
    config: { profile_key: string; name: string };
  }[],
): TeamBlueprintReferenceOption[] {
  const options = new Map<string, TeamBlueprintReferenceOption>();
  for (const profile of profiles) {
    if (profile.status !== "published" || !profile.published_version) {
      continue;
    }
    options.set(profile.profile_key, {
      key: profile.profile_key,
      label: `${profile.name} · ${profile.profile_key} · v${profile.published_version}`,
      version: profile.published_version,
    });
  }
  for (const profile of builtIns) {
    if (
      !profile.config.profile_key ||
      !Number.isInteger(profile.version) ||
      profile.version <= 0
    ) {
      continue;
    }
    if (!options.has(profile.config.profile_key)) {
      options.set(profile.config.profile_key, {
        key: profile.config.profile_key,
        label: `${profile.config.name} · ${profile.config.profile_key} · v${profile.version}`,
        version: profile.version,
      });
    }
  }
  return [...options.values()].sort((left, right) =>
    left.key.localeCompare(right.key),
  );
}

export function buildTeamBlueprintWorkflowOptions(
  workflows: readonly RuntimeTeamWorkflow[],
): TeamBlueprintReferenceOption[] {
  return workflows
    .filter((workflow) => Boolean(workflow.published_version))
    .map((workflow) => ({
      key: workflow.workflow_key,
      label: `${workflow.name} · ${workflow.workflow_key} · v${workflow.published_version}`,
      version: workflow.published_version ?? 1,
    }))
    .sort((left, right) => left.key.localeCompare(right.key));
}
