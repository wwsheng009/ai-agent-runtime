import type {
  RuntimeBindTeamRunPlanRequest,
  RuntimeTeamRunPlanResponse,
  RuntimeUpdateTeamRunPlanRequest,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  fetchRuntimeJson,
} from "./shared";
import { jsonMutationHeaders } from "./team-product-helpers";

export async function getRuntimeTeamRunPlan(
  runId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunPlanResponse> {
  return fetchRuntimeJson<RuntimeTeamRunPlanResponse>(
    buildRuntimeUrl(`/api/runtime/team-runs/${encodeURIComponent(runId)}/plan`),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function bindRuntimeTeamRunPlan(
  runId: string,
  request: RuntimeBindTeamRunPlanRequest,
  options: { idempotencyKey: string; signal?: AbortSignal },
): Promise<RuntimeTeamRunPlanResponse> {
  const idempotencyKey = options.idempotencyKey.trim();
  if (!idempotencyKey) {
    throw new TypeError("idempotencyKey is required to bind a Team Run plan");
  }
  return fetchRuntimeJson<RuntimeTeamRunPlanResponse>(
    buildRuntimeUrl(`/api/runtime/team-runs/${encodeURIComponent(runId)}/plan`),
    {
      method: "POST",
      headers: {
        ...jsonMutationHeaders,
        "Idempotency-Key": idempotencyKey,
      },
      body: JSON.stringify({
        expected_version: request.expected_version,
        source: request.source,
        plan_id: request.plan_id,
        plan_revision: request.plan_revision,
        blueprint_id: request.blueprint_id,
        blueprint_version: request.blueprint_version,
        goal: request.goal,
      }),
      signal: options.signal,
    },
  );
}

export async function updateRuntimeTeamRunPlan(
  runId: string,
  request: RuntimeUpdateTeamRunPlanRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunPlanResponse> {
  return fetchRuntimeJson<RuntimeTeamRunPlanResponse>(
    buildRuntimeUrl(`/api/runtime/team-runs/${encodeURIComponent(runId)}/plan`),
    {
      method: "PUT",
      headers: jsonMutationHeaders,
      body: JSON.stringify({
        expected_version: request.expected_version,
        plan: request.plan,
      }),
      signal: options.signal,
    },
  );
}
