import type {
  RuntimeCloneBuiltInTeamProfileRequest,
  RuntimeCloneTeamProfileRequest,
  RuntimeCreateTeamProfileRequest,
  RuntimePublishTeamProfileRequest,
  RuntimeTeamProfileListQuery,
  RuntimeTeamProfileResponse,
  RuntimeTeamProfileVersionResponse,
  RuntimeTeamProfileVersionsResponse,
  RuntimeTeamProfilesResponse,
  RuntimeTeamProductCapabilities,
  RuntimeUpdateTeamProfileRequest,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  fetchRuntimeJson,
} from "./shared";
import { jsonMutationHeaders } from "./team-product-helpers";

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
