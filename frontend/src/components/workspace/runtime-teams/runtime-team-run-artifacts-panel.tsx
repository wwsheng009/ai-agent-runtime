import { RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import {
  deleteRuntimeTeamRunArtifact,
  downloadRuntimeTeamRunArtifact,
  isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunArtifacts,
  pruneRuntimeTeamRunArtifacts,
  uploadRuntimeTeamRunArtifact,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunArtifact,
  type RuntimeTeamRunArtifactDownload,
  type RuntimeTeamRunArtifactPolicy,
  type RuntimeTeamRunArtifactPruneResult,
  type RuntimeTeamRunArtifactRetentionClass,
} from "@/lib/runtime-api";

import {
  ArtifactCard,
  ArtifactPolicyLine,
  ArtifactUploadForm,
} from "./runtime-team-run-artifacts-sections";
import { formatBytes } from "./runtime-team-run-artifacts-utils";

type RuntimeTeamRunArtifactsPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  run: RuntimeTeamRun;
};

export function RuntimeTeamRunArtifactsPanel({
  capabilities,
  run,
}: RuntimeTeamRunArtifactsPanelProps) {
  const { t } = useTranslation("workspace");
  const supported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "artifact_download",
  );
  const retentionSupported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "artifact_retention",
  );
  const [artifacts, setArtifacts] = useState<RuntimeTeamRunArtifact[]>([]);
  const [policy, setPolicy] = useState<RuntimeTeamRunArtifactPolicy | null>(
    null,
  );
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [isUploading, setIsUploading] = useState(false);
  const [downloadingId, setDownloadingId] = useState("");
  const [deletingId, setDeletingId] = useState("");
  const [isPruning, setIsPruning] = useState(false);
  const [refreshEpoch, setRefreshEpoch] = useState(0);
  const [selectedFile, setSelectedFile] = useState<File | null>(null);
  const [taskId, setTaskId] = useState("");
  const [retentionClass, setRetentionClass] =
    useState<RuntimeTeamRunArtifactRetentionClass>("standard");
  const controllerRef = useRef<AbortController | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const runIDRef = useRef(run.id);
  const loadedRunIDRef = useRef("");
  const tRef = useRef(t);
  runIDRef.current = run.id;
  tRef.current = t;

  const loadArtifacts = useCallback(async () => {
    if (!supported) {
      setArtifacts([]);
      setPolicy(null);
      setError(null);
      setIsLoading(false);
      return;
    }
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const requestedRunID = runIDRef.current;
    if (loadedRunIDRef.current !== requestedRunID) {
      loadedRunIDRef.current = requestedRunID;
      setArtifacts([]);
      setPolicy(null);
      setStatus(null);
      setError(null);
    }
    setIsLoading(true);
    try {
      const response = await listRuntimeTeamRunArtifacts(requestedRunID, {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        runIDRef.current !== requestedRunID
      ) {
        return;
      }
      if (response.run_id !== requestedRunID) {
        setArtifacts([]);
        setPolicy(null);
        setError(
          tRef.current("panels.teamsPanels.runs.artifactsInvalidResponse"),
        );
        return;
      }
      setArtifacts(response.artifacts ?? []);
      setPolicy(response.policy ?? null);
      setError(null);
    } catch (loadError) {
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller
      ) {
        return;
      }
      setError(
        loadError instanceof Error
          ? loadError.message
          : tRef.current("panels.teamsPanels.runs.artifactsLoadFailed"),
      );
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        setIsLoading(false);
      }
    }
  }, [supported]);

  useEffect(() => {
    void loadArtifacts();
  }, [loadArtifacts, refreshEpoch, run.event_seq, run.id, run.version]);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  async function handleUpload() {
    if (!selectedFile || !retentionSupported || isUploading) {
      return;
    }
    setIsUploading(true);
    setError(null);
    setStatus(null);
    try {
      const response = await uploadRuntimeTeamRunArtifact(
        run.id,
        {
          file: selectedFile,
          taskId,
          retentionClass,
        },
        { idempotencyKey: createArtifactUploadKey(run.id) },
      );
      if (response.run_id !== run.id || response.artifact.run_id !== run.id) {
        throw new Error(t("panels.teamsPanels.runs.artifactsInvalidResponse"));
      }
      setSelectedFile(null);
      setTaskId("");
      if (fileInputRef.current) {
        fileInputRef.current.value = "";
      }
      setStatus(
        response.replayed
          ? t("panels.teamsPanels.runs.artifactsUploadReplayed")
          : t("panels.teamsPanels.runs.artifactsUploaded"),
      );
      setRefreshEpoch((current) => current + 1);
    } catch (uploadError) {
      setError(
        uploadError instanceof Error
          ? uploadError.message
          : t("panels.teamsPanels.runs.artifactsUploadFailed"),
      );
    } finally {
      setIsUploading(false);
    }
  }

  async function handleDownload(artifact: RuntimeTeamRunArtifact) {
    if (!artifact.downloadable || downloadingId) {
      return;
    }
    setDownloadingId(artifact.id);
    setError(null);
    setStatus(null);
    try {
      const file = await downloadRuntimeTeamRunArtifact(run.id, artifact.id, {
        fallbackName: artifact.name,
      });
      saveArtifactDownload(file);
      setStatus(
        t("panels.teamsPanels.runs.artifactsDownloaded", {
          name: file.filename,
        }),
      );
    } catch (downloadError) {
      setError(
        downloadError instanceof Error
          ? downloadError.message
          : t("panels.teamsPanels.runs.artifactsDownloadFailed"),
      );
    } finally {
      setDownloadingId("");
    }
  }

  async function handleDelete(artifact: RuntimeTeamRunArtifact) {
    if (!retentionSupported || deletingId) {
      return;
    }
    setDeletingId(artifact.id);
    setError(null);
    setStatus(null);
    try {
      await deleteRuntimeTeamRunArtifact(run.id, artifact.id);
      setStatus(
        t("panels.teamsPanels.runs.artifactsDeleted", { name: artifact.name }),
      );
      setRefreshEpoch((current) => current + 1);
    } catch (deleteError) {
      setError(
        deleteError instanceof Error
          ? deleteError.message
          : t("panels.teamsPanels.runs.artifactsDeleteFailed"),
      );
    } finally {
      setDeletingId("");
    }
  }

  async function handlePrune() {
    if (!retentionSupported || isPruning) {
      return;
    }
    setIsPruning(true);
    setError(null);
    setStatus(null);
    try {
      const response = await pruneRuntimeTeamRunArtifacts(run.id, {
        limit: 50,
      });
      setStatus(pruneResultLabel(response.prune, t));
      setRefreshEpoch((current) => current + 1);
    } catch (pruneError) {
      setError(
        pruneError instanceof Error
          ? pruneError.message
          : t("panels.teamsPanels.runs.artifactsPruneFailed"),
      );
    } finally {
      setIsPruning(false);
    }
  }

  return (
    <section
      aria-labelledby="team-run-artifacts-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.artifactsEyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h4
              id="team-run-artifacts-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.artifactsTitle")}
            </h4>
            {supported ? <Badge>{artifacts.length}</Badge> : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.artifactsBoundary")}
          </p>
        </div>
        {supported ? (
          <div className="flex flex-wrap gap-2">
            {retentionSupported ? (
              <button
                type="button"
                onClick={() => void handlePrune()}
                disabled={isPruning}
                className="min-h-11 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
              >
                {isPruning
                  ? t("panels.teamsPanels.runs.artifactsPruning")
                  : t("panels.teamsPanels.runs.artifactsPrune")}
              </button>
            ) : null}
            <button
              type="button"
              onClick={() => setRefreshEpoch((current) => current + 1)}
              disabled={isLoading}
              className="inline-flex min-h-11 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
            >
              <RefreshCcwIcon
                size={14}
                aria-hidden="true"
                className={isLoading ? "animate-spin" : ""}
              />
              {t("panels.teamsPanels.runs.artifactsRefresh")}
            </button>
          </div>
        ) : null}
      </div>

      {!supported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.artifactsUnsupported")}
        </p>
      ) : (
        <>
          {!retentionSupported ? (
            <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.runs.artifactsRetentionUnsupported")}
            </p>
          ) : (
            <ArtifactUploadForm
              fileInputRef={fileInputRef}
              isUploading={isUploading}
              onFileSelected={setSelectedFile}
              onRetentionChange={setRetentionClass}
              onTaskIdChange={setTaskId}
              onUpload={() => void handleUpload()}
              retentionClass={retentionClass}
              selectedFile={selectedFile}
              taskId={taskId}
            />
          )}
          {policy ? <ArtifactPolicyLine policy={policy} /> : null}
          {status ? (
            <p
              role="status"
              className="mt-3 rounded-control border border-accent-teal/25 bg-accent-teal/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
            >
              {status}
            </p>
          ) : null}
          {error ? (
            <p
              role="alert"
              className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.artifactsError", { error })}
            </p>
          ) : null}
          {isLoading && artifacts.length === 0 ? (
            <p
              role="status"
              aria-live="polite"
              className="mt-3 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.artifactsLoading")}
            </p>
          ) : artifacts.length === 0 ? (
            <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.artifactsEmpty")}
            </p>
          ) : (
            <ul className="mt-3 space-y-2">
              {artifacts.map((artifact) => (
                <ArtifactCard
                  artifact={artifact}
                  deleting={deletingId === artifact.id}
                  downloading={downloadingId === artifact.id}
                  key={artifact.id}
                  onDelete={() => void handleDelete(artifact)}
                  onDownload={() => void handleDownload(artifact)}
                  retentionSupported={retentionSupported}
                />
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
}

function createArtifactUploadKey(runId: string): string {
  const cryptoApi = globalThis.crypto;
  if (cryptoApi && typeof cryptoApi.randomUUID === "function") {
    return `web-team-artifact-${runId}-${cryptoApi.randomUUID()}`;
  }
  return `web-team-artifact-${runId}-${Date.now()}`;
}

function saveArtifactDownload(file: RuntimeTeamRunArtifactDownload) {
  if (typeof URL.createObjectURL !== "function") {
    return;
  }
  const url = URL.createObjectURL(file.blob);
  try {
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = file.filename;
    anchor.rel = "noopener";
    document.body.appendChild(anchor);
    anchor.click();
    anchor.remove();
  } finally {
    URL.revokeObjectURL(url);
  }
}

function pruneResultLabel(
  result: RuntimeTeamRunArtifactPruneResult,
  t: TFunction<"workspace">,
): string {
  return t("panels.teamsPanels.runs.artifactsPruneResult", {
    count: result.pruned,
    bytes: formatBytes(result.bytes_reclaimed),
  });
}