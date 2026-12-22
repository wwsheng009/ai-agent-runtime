import type {
  RuntimeProposeTeamRunPlanRequest,
  RuntimeTeamRunPlanResponse,
  RuntimeTeamRunPlanProposalResponse,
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

export async function updateRuntimeTeamRunPlan(
  runId: string,
  request: RuntimeUpdateTeamRunPlanRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunPlanResponse> {
  const body: Record<string, unknown> = {
    expected_version: request.expected_version,
    plan: request.plan,
  };
  const proposalHash = request.proposal_hash?.trim();
  if (proposalHash) {
    body.proposal_hash = proposalHash;
  }
  return fetchRuntimeJson<RuntimeTeamRunPlanResponse>(
    buildRuntimeUrl(`/api/runtime/team-runs/${encodeURIComponent(runId)}/plan`),
    {
      method: "PUT",
      headers: jsonMutationHeaders,
      body: JSON.stringify(body),
      signal: options.signal,
    },
  );
}

export async function proposeRuntimeTeamRunPlan(
  runId: string,
  request: RuntimeProposeTeamRunPlanRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunPlanProposalResponse> {
  const body: Record<string, unknown> = {
    expected_version: request.expected_version,
  };
  const instruction = request.instruction?.trim();
  const provider = request.provider?.trim();
  const model = request.model?.trim();
  const reasoningEffort = request.reasoning_effort?.trim();
  if (instruction) body.instruction = instruction;
  if (provider) body.provider = provider;
  if (model) body.model = model;
  if (reasoningEffort) body.reasoning_effort = reasoningEffort;
  return fetchRuntimeJson<RuntimeTeamRunPlanProposalResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/plan/propose`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify(body),
      signal: options.signal,
    },
  );
}
