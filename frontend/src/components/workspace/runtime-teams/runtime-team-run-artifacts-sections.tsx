import { DownloadIcon, Trash2Icon, UploadIcon } from "lucide-react";
import type { RefObject } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import type {
  RuntimeTeamRunArtifact,
  RuntimeTeamRunArtifactPolicy,
  RuntimeTeamRunArtifactRetentionClass,
} from "@/lib/runtime-api";

import { formatBytes } from "./runtime-team-run-artifacts-utils";

export function ArtifactUploadForm({
  fileInputRef,
  isUploading,
  onFileSelected,
  onRetentionChange,
  onTaskIdChange,
  onUpload,
  retentionClass,
  selectedFile,
  taskId,
}: {
  fileInputRef: RefObject<HTMLInputElement | null>;
  isUploading: boolean;
  onFileSelected: (file: File | null) => void;
  onRetentionChange: (value: RuntimeTeamRunArtifactRetentionClass) => void;
  onTaskIdChange: (value: string) => void;
  onUpload: () => void;
  retentionClass: RuntimeTeamRunArtifactRetentionClass;
  selectedFile: File | null;
  taskId: string;
}) {
  const { t } = useTranslation("workspace");
  return (
    <div className="mt-3 rounded-control border border-border bg-surface-solid p-3">
      <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_9rem_minmax(0,1fr)_auto]">
        <label className="min-w-0 text-xs text-muted-foreground">
          <span className="mb-1 block">
            {t("panels.teamsPanels.runs.artifactsFile")}
          </span>
          <input
            ref={fileInputRef}
            type="file"
            onChange={(event) => onFileSelected(event.target.files?.[0] ?? null)}
            className="min-h-11 w-full rounded-control border border-border bg-surface-softer px-2 py-1.5 text-xs text-foreground file:mr-2 file:rounded-control file:border-0 file:bg-surface-soft file:px-2 file:py-1 file:text-xs file:text-foreground"
          />
        </label>
        <label className="text-xs text-muted-foreground">
          <span className="mb-1 block">
            {t("panels.teamsPanels.runs.artifactsRetentionClass")}
          </span>
          <select
            value={retentionClass}
            onChange={(event) =>
              onRetentionChange(
                event.target.value as RuntimeTeamRunArtifactRetentionClass,
              )
            }
            className="min-h-11 w-full rounded-control border border-border bg-surface-softer px-2 py-1.5 text-xs text-foreground"
          >
            <option value="standard">
              {t("panels.teamsPanels.runs.artifactsRetentionStandard")}
            </option>
            <option value="ephemeral">
              {t("panels.teamsPanels.runs.artifactsRetentionEphemeral")}
            </option>
            <option value="permanent">
              {t("panels.teamsPanels.runs.artifactsRetentionPermanent")}
            </option>
          </select>
        </label>
        <label className="min-w-0 text-xs text-muted-foreground">
          <span className="mb-1 block">
            {t("panels.teamsPanels.runs.artifactsTaskId")}
          </span>
          <input
            value={taskId}
            onChange={(event) => onTaskIdChange(event.target.value)}
            placeholder={t(
              "panels.teamsPanels.runs.artifactsTaskIdPlaceholder",
            )}
            className="min-h-11 w-full rounded-control border border-border bg-surface-softer px-2 py-1.5 text-xs text-foreground"
          />
        </label>
        <button
          type="button"
          onClick={onUpload}
          disabled={!selectedFile || isUploading}
          className="inline-flex min-h-11 items-center justify-center gap-1.5 self-end rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-xs font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-not-allowed disabled:opacity-60"
        >
          <UploadIcon size={14} aria-hidden="true" />
          {isUploading
            ? t("panels.teamsPanels.runs.artifactsUploading")
            : t("panels.teamsPanels.runs.artifactsUpload")}
        </button>
      </div>
    </div>
  );
}

export function ArtifactPolicyLine({
  policy,
}: {
  policy: RuntimeTeamRunArtifactPolicy;
}) {
  const { t } = useTranslation("workspace");
  return (
    <p className="mt-2 text-[11px] leading-5 text-muted-foreground">
      {t("panels.teamsPanels.runs.artifactsPolicy", {
        maxFile: formatBytes(policy.max_file_bytes),
        maxRun: formatBytes(policy.max_run_bytes),
        standard: formatRetentionWindow(policy.standard_retention_seconds),
        ephemeral: formatRetentionWindow(policy.ephemeral_retention_seconds),
      })}
    </p>
  );
}

export function ArtifactCard({
  artifact,
  deleting,
  downloading,
  onDelete,
  onDownload,
  retentionSupported,
}: {
  artifact: RuntimeTeamRunArtifact;
  deleting: boolean;
  downloading: boolean;
  onDelete: () => void;
  onDownload: () => void;
  retentionSupported: boolean;
}) {
  const { t } = useTranslation("workspace");
  return (
    <li className="rounded-control border border-border bg-surface-solid px-3 py-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-words text-sm font-semibold text-foreground">
            {artifact.name}
          </div>
          <div className="mt-0.5 break-all font-mono text-[11px] text-muted-foreground">
            {artifact.id}
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          {artifact.expired ? (
            <Badge>{t("panels.teamsPanels.runs.artifactsExpired")}</Badge>
          ) : null}
          <Badge>{formatBytes(artifact.bytes)}</Badge>
          <Badge>{retentionClassLabel(artifact.retention_class, t)}</Badge>
        </div>
      </div>
      <div className="mt-2 grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
        <ArtifactFact
          label={t("panels.teamsPanels.runs.artifactsMediaType")}
          value={artifact.media_type || "—"}
        />
        <ArtifactFact
          label={t("panels.teamsPanels.runs.artifactsTask")}
          value={artifact.task_id || "—"}
        />
        <ArtifactFact
          label={t("panels.teamsPanels.runs.artifactsCreatedAt")}
          value={formatTimestamp(artifact.created_at)}
        />
        <ArtifactFact
          label={t("panels.teamsPanels.runs.artifactsCreatedBy")}
          value={artifact.created_by || "—"}
        />
        <ArtifactFact
          label={t("panels.teamsPanels.runs.artifactsExpires")}
          value={
            artifact.retention_until
              ? formatTimestamp(artifact.retention_until)
              : t("panels.teamsPanels.runs.artifactsNever")
          }
        />
        <ArtifactFact
          label={t("panels.teamsPanels.runs.artifactsHash")}
          value={shortHash(artifact.sha256)}
        />
      </div>
      {artifact.task_id ? (
        <p className="mt-2 break-all text-[11px] leading-5 text-muted-foreground">
          {t("panels.teamsPanels.runs.artifactsLineage", {
            run: artifact.run_id,
            task: artifact.task_id,
          })}
        </p>
      ) : null}
      <div className="mt-3 flex flex-wrap gap-2">
        <button
          type="button"
          onClick={onDownload}
          disabled={!artifact.downloadable || downloading}
          className="inline-flex min-h-11 items-center gap-1.5 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-xs font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-not-allowed disabled:opacity-60"
        >
          <DownloadIcon size={14} aria-hidden="true" />
          {downloading
            ? t("panels.teamsPanels.runs.artifactsDownloading")
            : t("panels.teamsPanels.runs.artifactsDownload")}
        </button>
        {retentionSupported ? (
          <button
            type="button"
            onClick={onDelete}
            disabled={deleting}
            className="inline-flex min-h-11 items-center gap-1.5 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-xs font-medium text-foreground transition hover:bg-accent-red/15 disabled:cursor-wait disabled:opacity-60"
          >
            <Trash2Icon size={14} aria-hidden="true" />
            {deleting
              ? t("panels.teamsPanels.runs.artifactsDeleting")
              : t("panels.teamsPanels.runs.artifactsDelete")}
          </button>
        ) : null}
      </div>
    </li>
  );
}

function ArtifactFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-control border border-border/70 px-2 py-1.5">
      <dt className="app-text-10 uppercase tracking-[0.1em] text-muted-foreground">
        {label}
      </dt>
      <dd className="mt-0.5 break-all text-xs leading-5 text-foreground">
        {value}
      </dd>
    </div>
  );
}

function retentionClassLabel(value: string, t: TFunction<"workspace">): string {
  switch (value) {
    case "ephemeral":
      return t("panels.teamsPanels.runs.artifactsRetentionEphemeral");
    case "permanent":
      return t("panels.teamsPanels.runs.artifactsRetentionPermanent");
    default:
      return t("panels.teamsPanels.runs.artifactsRetentionStandard");
  }
}

function formatRetentionWindow(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) {
    return "—";
  }
  if (seconds >= 86400) {
    return `${(seconds / 86400).toFixed(seconds % 86400 === 0 ? 0 : 1)} d`;
  }
  return `${(seconds / 3600).toFixed(seconds % 3600 === 0 ? 0 : 1)} h`;
}

function formatTimestamp(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return value;
  }
  return date.toLocaleString();
}

function shortHash(value: string): string {
  const trimmed = value.trim();
  if (trimmed.length <= 16) {
    return trimmed || "—";
  }
  return `${trimmed.slice(0, 12)}…${trimmed.slice(-4)}`;
}
