import type {
  RuntimeTeamRunAttemptRequest,
  RuntimeTeamRunAttemptsResponse,
  RuntimeTeamRunBudgetResponse,
  RuntimeTeamRunEventRecord,
  RuntimeTeamRunEventsQuery,
  RuntimeTeamRunEventsResponse,
  RuntimeTeamRunEventStreamHandlers,
  RuntimeTeamRunGatesResponse,
  RuntimeTeamRunLifecycleRequest,
  RuntimeTeamRunMutationOptions,
  RuntimeTeamRunOperationResponse,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  parseErrorPayload,
  RuntimeApiError,
  fetchRuntimeJson,
} from "./shared";
import { jsonMutationHeaders } from "./team-product-helpers";
import { consumeSseResponse } from "./sse";

export async function listRuntimeTeamRunGates(
  runId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunGatesResponse> {
  return fetchRuntimeJson<RuntimeTeamRunGatesResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/gates`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamRunBudget(
  runId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunBudgetResponse> {
  return fetchRuntimeJson<RuntimeTeamRunBudgetResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/budget`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

async function mutateRuntimeTeamRun(
  runId: string,
  action: "pause" | "resume" | "cancel",
  request: RuntimeTeamRunLifecycleRequest,
  options: RuntimeTeamRunMutationOptions,
): Promise<RuntimeTeamRunOperationResponse> {
  const idempotencyKey = options.idempotencyKey.trim();
  if (!idempotencyKey) {
    throw new TypeError(`idempotencyKey is required to ${action} a Team Run`);
  }
  return fetchRuntimeJson<RuntimeTeamRunOperationResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/${action}`,
    ),
    {
      method: "POST",
      headers: {
        ...jsonMutationHeaders,
        "Idempotency-Key": idempotencyKey,
      },
      body: JSON.stringify({
        expected_version: request.expected_version,
        reason: request.reason,
        summary: request.summary,
      }),
      signal: options.signal,
    },
  );
}

export function pauseRuntimeTeamRun(
  runId: string,
  request: RuntimeTeamRunLifecycleRequest,
  options: RuntimeTeamRunMutationOptions,
): Promise<RuntimeTeamRunOperationResponse> {
  return mutateRuntimeTeamRun(runId, "pause", request, options);
}

export function resumeRuntimeTeamRun(
  runId: string,
  request: RuntimeTeamRunLifecycleRequest,
  options: RuntimeTeamRunMutationOptions,
): Promise<RuntimeTeamRunOperationResponse> {
  return mutateRuntimeTeamRun(runId, "resume", request, options);
}

export function cancelRuntimeTeamRun(
  runId: string,
  request: RuntimeTeamRunLifecycleRequest,
  options: RuntimeTeamRunMutationOptions,
): Promise<RuntimeTeamRunOperationResponse> {
  return mutateRuntimeTeamRun(runId, "cancel", request, options);
}

async function createRuntimeTeamRunAttempt(
  runId: string,
  action: "retry" | "replan",
  request: RuntimeTeamRunAttemptRequest,
  options: RuntimeTeamRunMutationOptions,
): Promise<RuntimeTeamRunOperationResponse> {
  const idempotencyKey = options.idempotencyKey.trim();
  if (!idempotencyKey) {
    throw new TypeError(`idempotencyKey is required to ${action} a Team Run`);
  }
  return fetchRuntimeJson<RuntimeTeamRunOperationResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/${action}`,
    ),
    {
      method: "POST",
      headers: {
        ...jsonMutationHeaders,
        "Idempotency-Key": idempotencyKey,
      },
      body: JSON.stringify({
        expected_version: request.expected_version,
        reason: request.reason,
        goal: request.goal,
      }),
      signal: options.signal,
    },
  );
}

export function retryRuntimeTeamRun(
  runId: string,
  request: RuntimeTeamRunAttemptRequest,
  options: RuntimeTeamRunMutationOptions,
): Promise<RuntimeTeamRunOperationResponse> {
  return createRuntimeTeamRunAttempt(runId, "retry", request, options);
}

export function replanRuntimeTeamRun(
  runId: string,
  request: RuntimeTeamRunAttemptRequest,
  options: RuntimeTeamRunMutationOptions,
): Promise<RuntimeTeamRunOperationResponse> {
  return createRuntimeTeamRunAttempt(runId, "replan", request, options);
}

export async function listRuntimeTeamRunAttempts(
  runId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunAttemptsResponse> {
  return fetchRuntimeJson<RuntimeTeamRunAttemptsResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/attempts`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function listRuntimeTeamRunEvents(
  runId: string,
  query: RuntimeTeamRunEventsQuery = {},
): Promise<RuntimeTeamRunEventsResponse> {
  return fetchRuntimeJson<RuntimeTeamRunEventsResponse>(
    buildRuntimeUrlWithQuery(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/events`,
      {
        after_seq: query.afterSeq,
        event_type: query.eventType,
        limit: query.limit,
      },
    ),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export function runtimeTeamRunEventStreamUrl(
  runId: string,
  afterSeq = 0,
): string {
  return buildRuntimeUrlWithQuery(
    `/api/runtime/team-runs/${encodeURIComponent(runId)}/events/stream`,
    { after_seq: afterSeq },
  );
}

export async function streamRuntimeTeamEvents(
  runId: string,
  handlers: RuntimeTeamRunEventStreamHandlers = {},
): Promise<void> {
  const response = await fetch(
    runtimeTeamRunEventStreamUrl(runId, handlers.after ?? 0),
    {
      headers: { Accept: "text/event-stream" },
      signal: handlers.signal,
    },
  );
  if (!response.ok) {
    const payload = await parseErrorPayload(response);
    throw new RuntimeApiError(response.status, payload, response.headers);
  }
  await consumeSseResponse(response, {
    idleTimeoutMs: handlers.idleTimeoutMs,
    onClose: handlers.onClose,
    onOpen: handlers.onOpen,
    onEvent: (_eventName, payload) => {
      if (
        typeof payload.seq !== "number" ||
        typeof payload.type !== "string" ||
        typeof payload.team_id !== "string" ||
        typeof payload.timestamp !== "string"
      ) {
        return;
      }
      handlers.onEvent?.(payload as unknown as RuntimeTeamRunEventRecord);
    },
  });
}
