import type {
  RuntimeTeamRunArtifactDeleteResponse,
  RuntimeTeamRunArtifactDownload,
  RuntimeTeamRunArtifactPruneResponse,
  RuntimeTeamRunArtifactsResponse,
  RuntimeTeamRunArtifactUploadOptions,
  RuntimeTeamRunArtifactUploadRequest,
  RuntimeTeamRunArtifactUploadResponse,
} from "@/types/runtime";

import {
  buildRuntimeUrl,
  buildRuntimeUrlWithQuery,
  parseErrorPayload,
  RuntimeApiError,
  fetchRuntimeJson,
} from "./shared";

export async function listRuntimeTeamRunArtifacts(
  runId: string,
  query: { limit?: number; signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunArtifactsResponse> {
  return fetchRuntimeJson<RuntimeTeamRunArtifactsResponse>(
    buildRuntimeUrlWithQuery(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/artifacts`,
      { limit: query.limit },
    ),
    {
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}

export async function uploadRuntimeTeamRunArtifact(
  runId: string,
  request: RuntimeTeamRunArtifactUploadRequest,
  options: RuntimeTeamRunArtifactUploadOptions,
): Promise<RuntimeTeamRunArtifactUploadResponse> {
  const idempotencyKey = options.idempotencyKey.trim();
  if (!idempotencyKey) {
    throw new TypeError(
      "idempotencyKey is required to upload a Team Run artifact",
    );
  }
  if (!request.file) {
    throw new TypeError("file is required to upload a Team Run artifact");
  }
  const form = new FormData();
  form.set("file", request.file, request.file.name);
  const name = request.name?.trim();
  if (name) {
    form.set("name", name);
  }
  const taskId = request.taskId?.trim();
  if (taskId) {
    form.set("task_id", taskId);
  }
  if (request.retentionClass) {
    form.set("retention_class", request.retentionClass);
  }
  return fetchRuntimeJson<RuntimeTeamRunArtifactUploadResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/artifacts`,
    ),
    {
      method: "POST",
      headers: {
        Accept: "application/json",
        "Idempotency-Key": idempotencyKey,
      },
      body: form,
      signal: options.signal,
    },
  );
}

export async function downloadRuntimeTeamRunArtifact(
  runId: string,
  artifactId: string,
  options: { signal?: AbortSignal; fallbackName?: string } = {},
): Promise<RuntimeTeamRunArtifactDownload> {
  const response = await fetch(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/artifacts/${encodeURIComponent(artifactId)}/download`,
    ),
    {
      headers: { Accept: "application/octet-stream" },
      signal: options.signal,
    },
  );
  if (!response.ok) {
    const payload = await parseErrorPayload(response);
    throw new RuntimeApiError(response.status, payload, response.headers);
  }
  const blob = await response.blob();
  return {
    blob,
    filename: parseArtifactDownloadFilename(
      response.headers.get("Content-Disposition"),
      options.fallbackName || artifactId,
    ),
    mediaType:
      response.headers.get("Content-Type")?.trim() ||
      blob.type ||
      "application/octet-stream",
  };
}

function parseArtifactDownloadFilename(
  contentDisposition: string | null,
  fallback: string,
): string {
  if (!contentDisposition) {
    return fallback;
  }
  const encoded = contentDisposition.match(/filename\*=UTF-8''([^;]+)/i)?.[1];
  if (encoded) {
    try {
      return decodeURIComponent(encoded.replace(/^"|"$/g, ""));
    } catch {
      return encoded.replace(/^"|"$/g, "") || fallback;
    }
  }
  const quoted = contentDisposition.match(/filename="([^"]*)"/i)?.[1];
  if (quoted) {
    return quoted;
  }
  const plain = contentDisposition.match(/filename=([^;]+)/i)?.[1]?.trim();
  return plain || fallback;
}

export async function deleteRuntimeTeamRunArtifact(
  runId: string,
  artifactId: string,
  options: { signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunArtifactDeleteResponse> {
  return fetchRuntimeJson<RuntimeTeamRunArtifactDeleteResponse>(
    buildRuntimeUrl(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/artifacts/${encodeURIComponent(artifactId)}`,
    ),
    {
      method: "DELETE",
      headers: { Accept: "application/json" },
      signal: options.signal,
    },
  );
}

export async function pruneRuntimeTeamRunArtifacts(
  runId: string,
  query: { limit?: number; signal?: AbortSignal } = {},
): Promise<RuntimeTeamRunArtifactPruneResponse> {
  return fetchRuntimeJson<RuntimeTeamRunArtifactPruneResponse>(
    buildRuntimeUrlWithQuery(
      `/api/runtime/team-runs/${encodeURIComponent(runId)}/artifacts/prune`,
      { limit: query.limit },
    ),
    {
      method: "POST",
      headers: { Accept: "application/json" },
      signal: query.signal,
    },
  );
}
