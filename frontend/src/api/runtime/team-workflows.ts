import type {
  RuntimeCloneTeamWorkflowRequest,
  RuntimeCreateTeamWorkflowRequest,
  RuntimeTeamWorkflowListQuery,
  RuntimeTeamWorkflowResponse,
  RuntimeTeamWorkflowVersionResponse,
  RuntimeTeamWorkflowVersionsResponse,
  RuntimeTeamWorkflowsResponse,
  RuntimeUpdateTeamWorkflowRequest,
  RuntimePublishTeamWorkflowRequest,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  fetchRuntimeJson,
} from "./shared";

const jsonMutationHeaders = {
  Accept: "application/json",
  "Content-Type": "application/json",
};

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

export async function createRuntimeTeamWorkflow(
  request: RuntimeCreateTeamWorkflowRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamWorkflowResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowResponse>(
    buildRuntimeUrl("/api/runtime/team-workflows"),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({ config: request.config }),
      signal: options.signal,
    },
  );
}

export async function updateRuntimeTeamWorkflow(
  workflowId: string,
  request: RuntimeUpdateTeamWorkflowRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamWorkflowResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-workflows/${encodeURIComponent(workflowId)}`,
    ),
    {
      method: "PUT",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        expected_version: request.expected_version,
        config: request.config,
      }),
      signal: options.signal,
    },
  );
}

export async function publishRuntimeTeamWorkflow(
  workflowId: string,
  request: RuntimePublishTeamWorkflowRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamWorkflowResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-workflows/${encodeURIComponent(workflowId)}/publish`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        expected_version: request.expected_version,
        version: request.version,
      }),
      signal: options.signal,
    },
  );
}

export async function archiveRuntimeTeamWorkflow(
  workflowId: string,
  options: { signal?: AbortSignal } = {},
): Promise<{ workflow_id: string; archived: boolean; request_id?: string }> {
  return fetchRuntimeJson<{
    workflow_id: string;
    archived: boolean;
    request_id?: string;
  }>(
    buildRuntimeUrl(
      `/api/runtime/team-workflows/${encodeURIComponent(workflowId)}/archive`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      signal: options.signal,
    },
  );
}

export async function cloneRuntimeTeamWorkflow(
  workflowId: string,
  request: RuntimeCloneTeamWorkflowRequest = {},
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamWorkflowResponse> {
  return fetchRuntimeJson<RuntimeTeamWorkflowResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-workflows/${encodeURIComponent(workflowId)}/clone`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        workflow_key: request.workflow_key,
        name: request.name,
        description: request.description,
        source_version: request.source_version,
      }),
      signal: options.signal,
    },
  );
}
