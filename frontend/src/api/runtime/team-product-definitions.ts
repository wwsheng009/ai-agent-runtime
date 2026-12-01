import type {
  RuntimeCreateTeamDefinitionRequest,
  RuntimePublishTeamDefinitionRequest,
  RuntimeTeamDefinitionArchiveResponse,
  RuntimeTeamDefinitionPublishResponse,
  RuntimeTeamDefinitionResponse,
  RuntimeTeamDefinitionValidationResponse,
  RuntimeTeamDefinitionVersionResponse,
  RuntimeTeamDefinitionsResponse,
  RuntimeTeamProductListQuery,
  RuntimeUpdateTeamDefinitionRequest,
  RuntimeValidateTeamDefinitionRequest,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  fetchRuntimeJson,
} from "./shared";
import { jsonMutationHeaders } from "./team-product-helpers";

/**
 * Product Definition/Run resources deliberately have a separate client facade
 * from legacy `/teams` records. Lifecycle methods are added only when the
 * Runtime exposes a verified operation contract.
 */
export async function listRuntimeTeamDefinitions(
  query: RuntimeTeamProductListQuery = {},
): Promise<RuntimeTeamDefinitionsResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionsResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-definitions", {
      limit: query.limit,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function createRuntimeTeamDefinition(
  request: RuntimeCreateTeamDefinitionRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamDefinitionResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionResponse>(
    buildRuntimeUrl("/api/runtime/team-definitions"),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        name: request.name,
        description: request.description,
        config: request.config,
      }),
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamDefinition(
  definitionId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamDefinitionResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-definitions/${encodeURIComponent(definitionId)}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function updateRuntimeTeamDefinition(
  definitionId: string,
  request: RuntimeUpdateTeamDefinitionRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamDefinitionResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-definitions/${encodeURIComponent(definitionId)}`,
    ),
    {
      method: "PATCH",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        expected_version: request.expected_version,
        name: request.name,
        description: request.description,
        config: request.config,
      }),
      signal: options.signal,
    },
  );
}

export async function validateRuntimeTeamDefinition(
  definitionId: string,
  request: RuntimeValidateTeamDefinitionRequest = {},
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamDefinitionValidationResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionValidationResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-definitions/${encodeURIComponent(definitionId)}/validate`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        expected_version: request.expected_version,
      }),
      signal: options.signal,
    },
  );
}

export async function publishRuntimeTeamDefinition(
  definitionId: string,
  request: RuntimePublishTeamDefinitionRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamDefinitionPublishResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionPublishResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-definitions/${encodeURIComponent(definitionId)}/publish`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        expected_version: request.expected_version,
      }),
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamDefinitionVersion(
  definitionId: string,
  version: number,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamDefinitionVersionResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionVersionResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-definitions/${encodeURIComponent(definitionId)}/versions/${version}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function archiveRuntimeTeamDefinition(
  definitionId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamDefinitionArchiveResponse> {
  return fetchRuntimeJson<RuntimeTeamDefinitionArchiveResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-definitions/${encodeURIComponent(definitionId)}`,
    ),
    {
      method: "DELETE",
      headers: jsonMutationHeaders,
      signal: options.signal,
    },
  );
}
