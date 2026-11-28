import type {
  RuntimeTeamWorkflowListQuery,
  RuntimeTeamWorkflowResponse,
  RuntimeTeamWorkflowVersionResponse,
  RuntimeTeamWorkflowVersionsResponse,
  RuntimeTeamWorkflowsResponse,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  fetchRuntimeJson,
} from "./shared";

export async function listRuntimeTeamWorkflows(
  query: RuntimeTeamWorkflowListQuery = {},
): Promise<RuntimeTeamWorkflowsResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowsResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-workflows", {
      limit: query.limit,
      status: query.status,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function getRuntimeTeamWorkflow(
  workflowId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamWorkflowResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-workflows/${encodeURIComponent(workflowId)}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function listRuntimeTeamWorkflowVersions(
  workflowId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamWorkflowVersionsResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowVersionsResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-workflows/${encodeURIComponent(workflowId)}/versions`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamWorkflowVersion(
  workflowId: string,
  version: number,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamWorkflowVersionResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowVersionResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-workflows/${encodeURIComponent(workflowId)}/versions/${version}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}
