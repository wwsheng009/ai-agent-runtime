import type {
  RuntimeTeamProfile,
  RuntimeTeamWorkflow,
} from "@/types/runtime";

import { RuntimeApiError, readErrorEnvelope } from "@/api/runtime/shared";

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

// 发布/校验失败的错误码直接决定用户下一步该做什么（发布角色、发布流程、重载版本…），
// 因此先把已知错误码翻成可执行的中文提示，未知错误码再回退到服务端原始消息。
const blueprintErrorKeys: Record<string, string> = {
  TEAM_DEFINITION_PROFILE_UNRESOLVED: "panels.teamsPanels.blueprints.profileUnresolved",
  TEAM_DEFINITION_PROFILE_VERSION_UNPUBLISHED:
    "panels.teamsPanels.blueprints.profileNotPublished",
  TEAM_DEFINITION_WORKFLOW_UNRESOLVED: "panels.teamsPanels.blueprints.workflowUnresolved",
  TEAM_DEFINITION_WORKFLOW_VERSION_UNPUBLISHED:
    "panels.teamsPanels.blueprints.workflowNotPublished",
  TEAM_DEFINITION_VERSION_CONFLICT: "panels.teamsPanels.blueprints.versionConflict",
};

export function localizeTeamBlueprintError(
  error: unknown,
  fallback: string,
  translate: (key: string) => string,
): string {
  if (error instanceof RuntimeApiError) {
    const { code } = readErrorEnvelope(error.payload);
    const key = code ? blueprintErrorKeys[code] : undefined;
    if (key) {
      const localized = translate(key);
      if (localized && localized !== key) return localized;
    }
  }
  return getTeamBlueprintErrorMessage(error, fallback);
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
