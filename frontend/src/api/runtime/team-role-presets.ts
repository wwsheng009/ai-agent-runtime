import type {
  RuntimeAgentDefinitionListResponse,
  RuntimeAgentDefinitionShowResponse,
  RuntimeTeamRolePresetsResponse,
} from "@/types/runtime";

import { buildRuntimeUrl, buildRuntimeUrlWithQuery, fetchRuntimeJson } from "./shared";

export async function listRuntimeTeamRolePresets(
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRolePresetsResponse> {
  return fetchRuntimeJson<RuntimeTeamRolePresetsResponse>(
    buildRuntimeUrl("/api/runtime/team-role-presets"),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function listRuntimeAgentDefinitionNames(
  options: { workspacePath?: string; signal?: AbortSignal } = {},
): Promise<RuntimeAgentDefinitionListResponse> {
  return fetchRuntimeJson<RuntimeAgentDefinitionListResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/agent-definitions", {
      action: "list",
      workspace_path: options.workspacePath,
    }),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function getRuntimeAgentDefinition(
  name: string,
  options: { workspacePath?: string; signal?: AbortSignal } = {},
): Promise<RuntimeAgentDefinitionShowResponse> {
  return fetchRuntimeJson<RuntimeAgentDefinitionShowResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/agent-definitions", {
      action: "show",
      name,
      workspace_path: options.workspacePath,
    }),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}
