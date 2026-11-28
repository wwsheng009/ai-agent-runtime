import type {
  RuntimeCreateTeamDefinitionRequest,
  RuntimeCreateTeamRunDraftOptions,
  RuntimeCreateTeamRunDraftRequest,
  RuntimeCloneBuiltInTeamProfileRequest,
  RuntimeCloneTeamProfileRequest,
  RuntimeCreateTeamProfileRequest,
  RuntimePublishTeamProfileRequest,
  RuntimeCompileTeamPlanOptions,
  RuntimeCompileTeamPlanRequest,
  RuntimeStartTeamRunOptions,
  RuntimeStartTeamRunRequest,
  RuntimeTeamDefinitionResponse,
  RuntimeTeamDefinitionsResponse,
  RuntimeTeamPlanRevisionResponse,
  RuntimeTeamPlanRevisionsResponse,
  RuntimeTeamPlanResponse,
  RuntimeTeamPlanListQuery,
  RuntimeTeamPlansResponse,
  RuntimeTeamProfileListQuery,
  RuntimeTeamProfileResponse,
  RuntimeTeamProfileVersionResponse,
  RuntimeTeamProfilesResponse,
  RuntimeTeamProfileVersionsResponse,
  RuntimeTeamProductCapabilities,
  RuntimeTeamProductListQuery,
  RuntimeTeamRunResponse,
  RuntimeTeamRunPromptPreviewRequest,
  RuntimeTeamRunPromptPreviewResponse,
  RuntimeTeamRunPreflightResponse,
  RuntimeTeamRunsResponse,
  RuntimeUpdateTeamProfileRequest,
  RuntimeUpdateTeamDefinitionRequest,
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

export async function listRuntimeTeamPlans(
  query: RuntimeTeamPlanListQuery = {},
): Promise<RuntimeTeamPlansResponse> {
  return fetchRuntimeJson<RuntimeTeamPlansResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-plans", {
      limit: query.limit,
      status: query.status,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function compileRuntimeTeamPlan(
  request: RuntimeCompileTeamPlanRequest,
  options: RuntimeCompileTeamPlanOptions,
): Promise<RuntimeTeamPlanResponse> {
  const idempotencyKey = options.idempotencyKey.trim();
  if (!idempotencyKey) {
    throw new TypeError("idempotencyKey is required to compile a Team Plan");
  }
  return fetchRuntimeJson<RuntimeTeamPlanResponse>(
    buildRuntimeUrl("/api/runtime/team-plans"),
    {
      method: "POST",
      headers: {
        ...jsonMutationHeaders,
        "Idempotency-Key": idempotencyKey,
      },
      body: JSON.stringify({
        blueprint_id: request.blueprint_id,
        blueprint_version: request.blueprint_version,
        plan_id: request.plan_id,
        expected_revision: request.expected_revision,
        goal: request.goal,
      }),
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamPlan(
  planId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamPlanResponse> {
  return fetchRuntimeJson<RuntimeTeamPlanResponse>(
    buildRuntimeUrl(`/api/runtime/team-plans/${encodeURIComponent(planId)}`),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function listRuntimeTeamPlanRevisions(
  planId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamPlanRevisionsResponse> {
  return fetchRuntimeJson<RuntimeTeamPlanRevisionsResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-plans/${encodeURIComponent(planId)}/revisions`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamPlanRevision(
  planId: string,
  revision: number,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamPlanRevisionResponse> {
  return fetchRuntimeJson<RuntimeTeamPlanRevisionResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-plans/${encodeURIComponent(planId)}/revisions/${revision}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function listRuntimeTeamRuns(
  query: RuntimeTeamProductListQuery = {},
): Promise<RuntimeTeamRunsResponse> {
  return fetchRuntimeJson<RuntimeTeamRunsResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-runs", {
      limit: query.limit,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function createRuntimeTeamRunDraft(
  request: RuntimeCreateTeamRunDraftRequest,
  options: RuntimeCreateTeamRunDraftOptions,
): Promise<RuntimeTeamRunResponse> {
  const idempotencyKey = options.idempotencyKey.trim();
  if (!idempotencyKey) {
    throw new TypeError("idempotencyKey is required to create a Team Run draft");
  }
  return fetchRuntimeJson<RuntimeTeamRunResponse>(
    buildRuntimeUrl("/api/runtime/team-runs"),
    {
      method: "POST",
      headers: {
        ...jsonMutationHeaders,
        "Idempotency-Key": idempotencyKey,
      },
      body: JSON.stringify({
        definition_id: request.definition_id,
        expected_definition_version: request.expected_definition_version,
        plan_id: request.plan_id,
        plan_revision: request.plan_revision,
        goal: request.goal,
        config: request.config,
      }),
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamRun(
  runId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunResponse> {
  return fetchRuntimeJson<RuntimeTeamRunResponse>(
    buildRuntimeUrl(`/api/runtime/team-runs/${encodeURIComponent(runId)}`),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamRunPreflight(
  runId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunPreflightResponse> {
  return fetchRuntimeJson<RuntimeTeamRunPreflightResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/preflight`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function previewRuntimeTeamPrompt(
  runId: string,
  request: RuntimeTeamRunPromptPreviewRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunPromptPreviewResponse> {
  return fetchRuntimeJson<RuntimeTeamRunPromptPreviewResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/prompt-preview`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify(request),
      signal: options.signal,
    },
  );
}

export async function startRuntimeTeamRun(
  runId: string,
  request: RuntimeStartTeamRunRequest,
  options: RuntimeStartTeamRunOptions,
): Promise<RuntimeTeamRunResponse> {
  const idempotencyKey = options.idempotencyKey.trim();
  if (!idempotencyKey) {
    throw new TypeError("idempotencyKey is required to start a Team Run");
  }
  return fetchRuntimeJson<RuntimeTeamRunResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/start`,
    ),
    {
      method: "POST",
      headers: {
        ...jsonMutationHeaders,
        "Idempotency-Key": idempotencyKey,
      },
      body: JSON.stringify({
        expected_version: request.expected_version,
      }),
      signal: options.signal,
    },
  );
}

export async function listRuntimeTeamProfiles(
  query: RuntimeTeamProfileListQuery = {},
): Promise<RuntimeTeamProfilesResponse> {
  return fetchRuntimeJson<RuntimeTeamProfilesResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-profiles", {
      limit: query.limit,
      status: query.status,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function createRuntimeTeamProfile(
  request: RuntimeCreateTeamProfileRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileResponse>(
    buildRuntimeUrl("/api/runtime/team-profiles"),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({ config: request.config }),
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamProfile(
  profileId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/${encodeURIComponent(profileId)}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function updateRuntimeTeamProfile(
  profileId: string,
  request: RuntimeUpdateTeamProfileRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/${encodeURIComponent(profileId)}`,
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

export async function listRuntimeTeamProfileVersions(
  profileId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileVersionsResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileVersionsResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/${encodeURIComponent(profileId)}/versions`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamProfileVersion(
  profileId: string,
  version: number,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileVersionResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileVersionResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/${encodeURIComponent(profileId)}/versions/${version}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function publishRuntimeTeamProfile(
  profileId: string,
  request: RuntimePublishTeamProfileRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/${encodeURIComponent(profileId)}/publish`,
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

export async function cloneRuntimeTeamProfile(
  profileId: string,
  request: RuntimeCloneTeamProfileRequest = {},
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/${encodeURIComponent(profileId)}/clone`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        profile_key: request.profile_key,
        name: request.name,
        description: request.description,
        source_version: request.source_version,
      }),
      signal: options.signal,
    },
  );
}

export async function cloneRuntimeBuiltInTeamProfile(
  profileKey: string,
  request: RuntimeCloneBuiltInTeamProfileRequest = {},
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamProfileResponse> {
  return fetchRuntimeJson<RuntimeTeamProfileResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/builtins/${encodeURIComponent(profileKey)}/clone`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        profile_key: request.profile_key,
        name: request.name,
        description: request.description,
      }),
      signal: options.signal,
    },
  );
}

export async function archiveRuntimeTeamProfile(
  profileId: string,
  options: { signal?: AbortSignal } = {},
): Promise<{ profile_id: string; archived: boolean; request_id?: string }> {
  return fetchRuntimeJson<{
    profile_id: string;
    archived: boolean;
    request_id?: string;
  }>(
    buildRuntimeUrl(
      `/api/runtime/team-profiles/${encodeURIComponent(profileId)}/archive`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      signal: options.signal,
    },
  );
}

export function isRuntimeTeamProductCapabilitySupported(
  capabilities: RuntimeTeamProductCapabilities | undefined,
  capability: string,
): boolean {
  return capabilities?.[capability] === "supported";
}
