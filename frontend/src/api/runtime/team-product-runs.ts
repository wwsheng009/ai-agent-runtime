import type {
  RuntimeCreateTeamRunDraftOptions,
  RuntimeCreateTeamRunDraftRequest,
  RuntimeStartTeamRunOptions,
  RuntimeStartTeamRunRequest,
  RuntimeTeamProductListQuery,
  RuntimeTeamRunPreflightResponse,
  RuntimeTeamRunPromptPreviewRequest,
  RuntimeTeamRunPromptPreviewResponse,
  RuntimeTeamRunResponse,
  RuntimeTeamRunTasksResponse,
  RuntimeTeamRunTeammatesResponse,
  RuntimeTeamRunsResponse,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  fetchRuntimeJson,
} from "./shared";
import { jsonMutationHeaders } from "./team-product-helpers";

export async function listRuntimeTeamRuns(
  query: RuntimeTeamProductListQuery = {},
): Promise<RuntimeTeamRunsResponse> {
  return fetchRuntimeJson<RuntimeTeamRunsResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-runs", {
      limit: query.limit,
      source_session_id: query.sourceSessionId?.trim(),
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
    throw new TypeError(
      "idempotencyKey is required to create a Team Run draft",
    );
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

export async function listRuntimeTeamRunTasks(
  runId: string,
  query: {
    limit?: number;
    signal?: AbortSignal;
  } = {},
): Promise<RuntimeTeamRunTasksResponse> {
  return fetchRuntimeJson<RuntimeTeamRunTasksResponse>(
    buildRuntimeUrlWithQuery(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/tasks`,
      { limit: query.limit },
    ),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function listRuntimeTeamRunTeammates(
  runId: string,
  query: {
    limit?: number;
    signal?: AbortSignal;
  } = {},
): Promise<RuntimeTeamRunTeammatesResponse> {
  return fetchRuntimeJson<RuntimeTeamRunTeammatesResponse>(
    buildRuntimeUrlWithQuery(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/teammates`,
      { limit: query.limit },
    ),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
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
