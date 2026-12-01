import type { RuntimeTeamRunCapabilities } from "./team-product-core";

export type RuntimeTeamRunArtifactRetentionClass =
  "ephemeral" | "standard" | "permanent";

export type RuntimeTeamRunArtifactPolicy = {
  enabled: boolean;
  max_file_bytes: number;
  max_run_bytes: number;
  standard_retention_seconds: number;
  ephemeral_retention_seconds: number;
};

export type RuntimeTeamRunArtifact = {
  id: string;
  run_id: string;
  task_id?: string;
  name: string;
  media_type: string;
  bytes: number;
  sha256: string;
  retention_class: RuntimeTeamRunArtifactRetentionClass | string;
  retention_until?: string | null;
  visibility: string;
  created_by: string;
  created_at: string;
  deleted_at?: string | null;
  expired: boolean;
  downloadable: boolean;
};

export type RuntimeTeamRunArtifactsResponse = {
  run_id: string;
  artifacts: RuntimeTeamRunArtifact[];
  count: number;
  policy: RuntimeTeamRunArtifactPolicy;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunArtifactUploadRequest = {
  file: File;
  name?: string;
  taskId?: string;
  retentionClass?: RuntimeTeamRunArtifactRetentionClass;
};

export type RuntimeTeamRunArtifactUploadOptions = {
  idempotencyKey: string;
  signal?: AbortSignal;
};

export type RuntimeTeamRunArtifactUploadResponse = {
  run_id: string;
  artifact: RuntimeTeamRunArtifact;
  replayed: boolean;
  policy: RuntimeTeamRunArtifactPolicy;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunArtifactDeleteResponse = {
  run_id: string;
  artifact: RuntimeTeamRunArtifact;
  deleted: boolean;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunArtifactPruneResult = {
  run_id?: string;
  pruned: number;
  bytes_reclaimed: number;
  limit: number;
};

export type RuntimeTeamRunArtifactPruneResponse = {
  run_id: string;
  prune: RuntimeTeamRunArtifactPruneResult;
  policy: RuntimeTeamRunArtifactPolicy;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunArtifactDownload = {
  blob: Blob;
  filename: string;
  mediaType: string;
};
