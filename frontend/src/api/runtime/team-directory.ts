import type {
  RuntimeTeamDirectoryResponse,
} from "@/types/runtime";

import { buildRuntimeUrlWithQuery, fetchRuntimeJson } from "./shared";

export function listRuntimeTeamDirectory(
  query: { limit?: number; signal?: AbortSignal } = {},
): Promise<RuntimeTeamDirectoryResponse> {
  return fetchRuntimeJson<RuntimeTeamDirectoryResponse>(
    buildRuntimeUrlWithQuery("/api/runtime/team-directory", {
      limit: query.limit,
    }),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}
