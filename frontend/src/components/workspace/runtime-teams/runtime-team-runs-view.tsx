import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useSearchParams } from "react-router-dom";

import { RuntimeApiError } from "@/api/runtime/shared";
import {
  getRuntimeTeamRun,
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";

import { RuntimeTeamRunList } from "./runtime-team-run-list";
import { RuntimeTeamRunMonitor } from "./runtime-team-run-monitor";
import { TeamStudioPanel } from "./team-studio/team-studio-panel";

type RuntimeTeamRunsViewProps = {
  capabilities: RuntimeTeamProductCapabilities;
  error: string | null;
  isLoading: boolean;
  onOpenLegacyTeam: (teamId: string) => void;
  onRetry: () => void;
  onRunUpdated: (run: RuntimeTeamRun) => void;
  runs: RuntimeTeamRun[];
};

export function RuntimeTeamRunsView({
  capabilities,
  error,
  isLoading,
  onOpenLegacyTeam,
  onRetry,
  onRunUpdated,
  runs,
}: RuntimeTeamRunsViewProps) {
  const { t } = useTranslation("workspace");
  const [searchParams, setSearchParams] = useSearchParams();
  const selectedRunId = searchParams.get("team_run_id") ?? "";
  const [studioOpen, setStudioOpen] = useState(false);
  const [linkedRun, setLinkedRun] = useState<RuntimeTeamRun | null>(null);
  const [loadingRunId, setLoadingRunId] = useState("");
  const [linkedRunError, setLinkedRunError] = useState<{
    runId: string;
    message: string;
  } | null>(null);
  const [selectionRequestVersion, setSelectionRequestVersion] = useState(0);
  const onRunUpdatedRef = useRef(onRunUpdated);
  onRunUpdatedRef.current = onRunUpdated;
  const tRef = useRef(t);
  tRef.current = t;

  const selectRun = useCallback(
    (runId: string, replace = false) => {
      setSearchParams(
        (current) => {
          const next = new URLSearchParams(current);
          next.set("team_view", "runs");
          if (runId) {
            next.set("team_run_id", runId);
          } else {
            next.delete("team_run_id");
          }
          return next;
        },
        { replace },
      );
    },
    [setSearchParams],
  );

  const runFromList = runs.find((run) => run.id === selectedRunId) ?? null;
  const selectedRun =
    runFromList ?? (linkedRun?.id === selectedRunId ? linkedRun : null);

  useEffect(() => {
    if (!selectedRunId && !isLoading && runs.length > 0) {
      selectRun(runs[0].id, true);
    }
  }, [isLoading, runs, selectRun, selectedRunId]);

  useEffect(() => {
    if (!selectedRunId || runFromList) {
      setLinkedRun(null);
      setLoadingRunId("");
      setLinkedRunError(null);
      return;
    }

    const controller = new AbortController();
    setLoadingRunId(selectedRunId);
    setLinkedRunError(null);
    void getRuntimeTeamRun(selectedRunId, { signal: controller.signal })
      .then((response) => {
        if (controller.signal.aborted) {
          return;
        }
        setLinkedRun(response.run);
        onRunUpdatedRef.current(response.run);
      })
      .catch((loadError: unknown) => {
        if (controller.signal.aborted) {
          return;
        }
        // URL 里携带的 team_run_id 可能来自其它视图或不存在的历史 Run：
        // 这类"确实不存在"的情况静默丢弃选择，回退到列表首项，而不是报错。
        if (
          loadError instanceof RuntimeApiError &&
          (loadError.status === 404 || loadError.status === 410)
        ) {
          setLinkedRunError(null);
          selectRun("", true);
          return;
        }
        setLinkedRunError({
          runId: selectedRunId,
          message:
            loadError instanceof Error
              ? loadError.message
              : tRef.current("panels.teamsPanels.runs.selectedRunUnavailable"),
        });
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoadingRunId((current) =>
            current === selectedRunId ? "" : current,
          );
        }
      });

    return () => controller.abort();
  }, [runFromList, selectRun, selectedRunId, selectionRequestVersion]);
  const canCreateDraft = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_draft_create",
  );

  function handleStudioCreated(run: RuntimeTeamRun) {
    onRunUpdated(run);
    selectRun(run.id);
    setStudioOpen(false);
  }

  return (
    <>
      <div className="mb-3 flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {t("panels.teamsPanels.studio.quickStartEyebrow")}
          </div>
          <p className="mt-1 text-sm leading-6 text-muted-foreground">
            {canCreateDraft
              ? t("panels.teamsPanels.studio.quickStart")
              : t("panels.teamsPanels.studio.quickStartUnsupported")}
          </p>
        </div>
        {canCreateDraft ? (
          <button
            type="button"
            onClick={() => setStudioOpen((open) => !open)}
            className="min-h-11 shrink-0 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20"
          >
            {studioOpen
              ? t("panels.teamsPanels.studio.close")
              : t("panels.teamsPanels.studio.open")}
          </button>
        ) : null}
      </div>
      {studioOpen ? (
        <TeamStudioPanel
          capabilities={capabilities}
          onCancel={() => setStudioOpen(false)}
          onCreated={handleStudioCreated}
        />
      ) : null}
      <div className="grid gap-3 xl:grid-cols-[19rem_minmax(0,1fr)]">
        <RuntimeTeamRunList
          error={error}
          isLoading={isLoading}
          onRetry={onRetry}
          onSelectRun={selectRun}
          runs={runs}
          selectedRunId={selectedRunId}
        />

        <div className="min-w-0">
          {selectedRun ? (
            <RuntimeTeamRunMonitor
              capabilities={capabilities}
              onOpenLegacyTeam={onOpenLegacyTeam}
              onRunUpdated={onRunUpdated}
              onSelectRun={selectRun}
              run={selectedRun}
            />
          ) : selectedRunId && loadingRunId === selectedRunId ? (
            <p
              role="status"
              aria-live="polite"
              className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-5 py-8 text-center text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.loadingLinkedRun", {
                id: selectedRunId,
              })}
            </p>
          ) : selectedRunId && linkedRunError?.runId === selectedRunId ? (
            <div
              role="alert"
              className="rounded-panel-lg border border-accent-gold/25 bg-accent-gold/8 px-5 py-5 text-sm leading-6 text-muted-foreground"
            >
              <p>
                {t("panels.teamsPanels.runs.linkedRunUnavailable", {
                  id: selectedRunId,
                  error: linkedRunError.message,
                })}
              </p>
              <button
                type="button"
                onClick={() => {
                  setSelectionRequestVersion((version) => version + 1);
                  onRetry();
                }}
                className="mt-3 min-h-11 rounded-control border border-border px-3 py-2 text-xs font-medium text-foreground transition hover:border-border-strong hover:bg-surface-soft-hover"
              >
                {t("panels.teamsPanels.runs.retry")}
              </button>
            </div>
          ) : (
            <div className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-5 py-8 text-center text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.noSelection")}
            </div>
          )}
        </div>
      </div>
    </>
  );
}
