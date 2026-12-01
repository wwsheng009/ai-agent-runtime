import type {
  RuntimeCompileTeamPlanOptions,
  RuntimeCompileTeamPlanRequest,
  RuntimeTeamPlanListQuery,
  RuntimeTeamPlanRevisionResponse,
  RuntimeTeamPlanRevisionsResponse,
  RuntimeTeamPlanResponse,
  RuntimeTeamPlansResponse,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  fetchRuntimeJson,
} from "./shared";
import { jsonMutationHeaders } from "./team-product-helpers";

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
