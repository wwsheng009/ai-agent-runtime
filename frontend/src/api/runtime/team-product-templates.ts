import type {
  RuntimeComposeTeamTemplateRequest,
  RuntimeCreateTeamTemplateRequest,
  RuntimeCreateTeamMemberBindingRequest,
  RuntimeDeleteTeamMemberBindingResponse,
  RuntimePublishTeamTemplateRequest,
  RuntimeTeamTemplateArchiveResponse,
  RuntimeTeamTemplateComposeResponse,
  RuntimeTeamTemplatePublishResponse,
  RuntimeTeamTemplateResponse,
  RuntimeTeamTemplateValidationResponse,
  RuntimeTeamTemplateVersionResponse,
  RuntimeTeamTemplatesResponse,
  RuntimeTeamMemberBindingResponse,
  RuntimeTeamMemberBindingsResponse,
  RuntimeTeamProductListQuery,
  RuntimeUpdateTeamTemplateRequest,
  RuntimeUpdateTeamMemberBindingRequest,
  RuntimeValidateTeamTemplateRequest,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  fetchRuntimeJson,
} from "./shared";
import { jsonMutationHeaders } from "./team-product-helpers";

/**
 * Product Template/Run resources deliberately have a separate client facade
 * from legacy `/teams` records. Lifecycle methods are added only when the
 * Runtime exposes a verified operation contract.
 */
export async function listRuntimeTeamTemplates(
  query: RuntimeTeamProductListQuery = {},
): Promise<RuntimeTeamTemplatesResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplatesResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-templates", {
      limit: query.limit,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function listRuntimeTeamMemberBindings(
  query: RuntimeTeamProductListQuery & { member_key?: string } = {},
): Promise<RuntimeTeamMemberBindingsResponse> {
  return fetchRuntimeJson<RuntimeTeamMemberBindingsResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-member-bindings", {
      limit: query.limit,
      member_key: query.member_key,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function createRuntimeTeamMemberBinding(
  request: RuntimeCreateTeamMemberBindingRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamMemberBindingResponse> {
  return fetchRuntimeJson<RuntimeTeamMemberBindingResponse>(
    buildRuntimeUrl("/api/runtime/team-member-bindings"),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify(request),
      signal: options.signal,
    },
  );
}

export async function updateRuntimeTeamMemberBinding(
  bindingId: string,
  request: RuntimeUpdateTeamMemberBindingRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamMemberBindingResponse> {
  return fetchRuntimeJson<RuntimeTeamMemberBindingResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-member-bindings/${encodeURIComponent(bindingId)}`,
    ),
    {
      method: "PATCH",
      headers: jsonMutationHeaders,
      body: JSON.stringify(request),
      signal: options.signal,
    },
  );
}

export async function getRuntimeTeamMemberBinding(
  bindingId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamMemberBindingResponse> {
  return fetchRuntimeJson<RuntimeTeamMemberBindingResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-member-bindings/${encodeURIComponent(bindingId)}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function deleteRuntimeTeamMemberBinding(
  bindingId: string,
  expectedVersion: number,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeDeleteTeamMemberBindingResponse> {
  return fetchRuntimeJson<RuntimeDeleteTeamMemberBindingResponse>(
    buildRuntimeUrlWithQuery(
      `/api/runtime/team-member-bindings/${encodeURIComponent(bindingId)}`,
      { expected_version: expectedVersion },
    ),
    {
      method: "DELETE",
      headers: jsonMutationHeaders,
      signal: options.signal,
    },
  );
}

export async function createRuntimeTeamTemplate(
  request: RuntimeCreateTeamTemplateRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateResponse>(
    buildRuntimeUrl("/api/runtime/team-templates"),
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

export async function getRuntimeTeamTemplate(
  templateId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-templates/${encodeURIComponent(templateId)}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function updateRuntimeTeamTemplate(
  templateId: string,
  request: RuntimeUpdateTeamTemplateRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-templates/${encodeURIComponent(templateId)}`,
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

export async function validateRuntimeTeamTemplate(
  templateId: string,
  request: RuntimeValidateTeamTemplateRequest = {},
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateValidationResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateValidationResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-templates/${encodeURIComponent(templateId)}/validate`,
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

export async function composeRuntimeTeamTemplate(
  templateId: string,
  request: RuntimeComposeTeamTemplateRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateComposeResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateComposeResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-templates/${encodeURIComponent(templateId)}/compose`,
    ),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify(composeTeamTemplateRequestBody(request)),
      signal: options.signal,
    },
  );
}

export async function composeNewRuntimeTeamTemplate(
  request: RuntimeComposeTeamTemplateRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateComposeResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateComposeResponse>(
    buildRuntimeUrl("/api/runtime/team-templates/compose"),
    {
      method: "POST",
      headers: jsonMutationHeaders,
      body: JSON.stringify(composeTeamTemplateRequestBody(request)),
      signal: options.signal,
    },
  );
}

function composeTeamTemplateRequestBody(
  request: RuntimeComposeTeamTemplateRequest,
) {
  return {
    prompt: request.prompt,
    provider: request.provider,
    model: request.model,
    reasoning_effort: request.reasoning_effort,
    lead_session_id: request.lead_session_id,
  };
}

export async function publishRuntimeTeamTemplate(
  templateId: string,
  request: RuntimePublishTeamTemplateRequest,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplatePublishResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplatePublishResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-templates/${encodeURIComponent(templateId)}/publish`,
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

export async function getRuntimeTeamTemplateVersion(
  templateId: string,
  version: number,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateVersionResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateVersionResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-templates/${encodeURIComponent(templateId)}/versions/${version}`,
    ),
    {
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function archiveRuntimeTeamTemplate(
  templateId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamTemplateArchiveResponse> {
  return fetchRuntimeJson<RuntimeTeamTemplateArchiveResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-templates/${encodeURIComponent(templateId)}`,
    ),
    {
      method: "DELETE",
      headers: jsonMutationHeaders,
      signal: options.signal,
    },
  );
}
