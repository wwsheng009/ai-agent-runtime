import { useCallback, useEffect, useEffectEvent, useState } from "react";
import { useTranslation } from "react-i18next";
import { useSearchParams } from "react-router-dom";

import { RuntimeApiError } from "@/api/runtime/shared";
import {
  getRuntimeTeamRun,
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunResponse,
} from "@/lib/runtime-api";

import { RuntimeTeamRunList } from "./runtime-team-run-list";
import { RuntimeTeamRunMonitor } from "./runtime-team-run-monitor";
import { useTeamViewNavigation } from "./use-team-view-navigation";
import { TeamStudioPanel } from "./team-studio/team-studio-panel";
import {
  TeamWizardPanel,
  type TeamWizardSeed,
} from "./team-wizard/team-wizard-panel";

type RuntimeTeamRunsViewProps = {
  capabilities: RuntimeTeamProductCapabilities;
  error: string | null;
  isLoading: boolean;
  onRetry: () => void;
  onRunUpdated: (run: RuntimeTeamRun) => void;
  runs: RuntimeTeamRun[];
  sourceSessionId?: string;
};

export function RuntimeTeamRunsView({
  capabilities,
  error,
  isLoading,
  onRetry,
  onRunUpdated,
  runs,
  sourceSessionId,
}: RuntimeTeamRunsViewProps) {
  const { t } = useTranslation("workspace");
  const [searchParams, setSearchParams] = useSearchParams();
  const selectedRunId = searchParams.get("team_run_id") ?? "";
  const { openCreatedRun } = useTeamViewNavigation();
  const [requestedMode, setCreateMode] = useState<"closed" | "wizard" | "studio">(
    "closed",
  );
  const [studioSeed, setStudioSeed] = useState<TeamWizardSeed | null>(null);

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

  useEffect(() => {
    if (!selectedRunId && !isLoading && runs.length > 0) {
      selectRun(runs[0].id, true);
    }
  }, [isLoading, runs, selectRun, selectedRunId]);

  const canCreateDraft = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_draft_create",
  );

  const createMode = requestedMode;

  function closeCreator(created?: RuntimeTeamRun) {
    setCreateMode("closed");
    setStudioSeed(null);
    if (created) {
      onRunUpdated(created);
      openCreatedRun(created.id);
    }
  }

  // 向导里的「高级模式」：带着已填好的目标与名单打开完整表单，不丢上下文。
  function handleWizardAdvanced(seed: TeamWizardSeed) {
    setStudioSeed(seed);
    setCreateMode("studio");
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
          <div className="flex shrink-0 flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={() => setCreateMode("wizard")}
              className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20"
            >
              {t("panels.teamsPanels.studio.wizard.open")}
            </button>
            <button
              type="button"
              onClick={() => {
                setStudioSeed(null);
                setCreateMode("studio");
              }}
              className="min-h-11 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
            >
              {t("panels.teamsPanels.studio.wizard.advancedEntry")}
            </button>
          </div>
        ) : null}
      </div>
      {createMode === "wizard" ? (
        <TeamWizardPanel
          capabilities={capabilities}
          onAdvanced={handleWizardAdvanced}
          onCancel={() => closeCreator()}
          onCreated={closeCreator}
        />
      ) : null}
      {createMode === "studio" ? (
        <TeamStudioPanel
          capabilities={capabilities}
          initialDependencies={studioSeed?.dependencies}
          initialGoal={studioSeed?.goal}
          initialMembers={studioSeed?.members}
          initialTasks={studioSeed?.tasks}
          onCancel={() => closeCreator()}
          onCreated={closeCreator}
        />
      ) : null}
      <div className="grid gap-3 xl:grid-cols-[19rem_minmax(0,1fr)]">
        <RuntimeTeamRunList
          error={error}
          isLoading={isLoading}
          onCreateRun={
            canCreateDraft ? () => setCreateMode("wizard") : undefined
          }
          onRetry={onRetry}
          onSelectRun={selectRun}
          runs={runs}
          workspaceScope={searchParams.get("team_scope") === "workspace"}
          onScopeChange={sourceSessionId?.trim() ? (workspace) => {
            setSearchParams((current) => {
              const next = new URLSearchParams(current);
              next.delete("team_run_id");
              if (workspace) next.set("team_scope", "workspace");
              else next.delete("team_scope");
              return next;
            });
          } : undefined}
          selectedRunId={selectedRunId}
        />

        <div className="min-w-0">
          {selectedRunId ? (
            <RunSelection
              key={selectedRunId}
              runId={selectedRunId}
              capabilities={capabilities}
              onRetry={onRetry}
              onRunUpdated={onRunUpdated}
              onSelectRun={selectRun}
              runFromList={runFromList}
            />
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

// Keyed by Run ID: a new selection owns its request, error and monitor.
// Adding a linked Run to the list must not remount the monitor or lose its body.
function RunSelection({
  capabilities,
  onRetry,
  onRunUpdated,
  onSelectRun,
  runFromList,
  runId,
}: Pick<RuntimeTeamRunsViewProps, "capabilities" | "onRetry" | "onRunUpdated"> & {
  onSelectRun: (id: string, replace?: boolean) => void;
  runFromList: RuntimeTeamRun | null;
  runId: string;
}) {
  const { t } = useTranslation("workspace");
  const [detail, setDetail] = useState<RuntimeTeamRunResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const run = runFromList ?? detail?.run;
  const needsLookup = !run && error === null;

  const receive = useEffectEvent((response: RuntimeTeamRunResponse) => {
    if (response.run.id !== runId) {
      setError(t("panels.teamsPanels.runs.selectedRunUnavailable"));
      return;
    }
    setDetail(response);
    onRunUpdated(response.run);
  });
  const fail = useEffectEvent((cause: unknown) => {
    if (
      cause instanceof RuntimeApiError &&
      (cause.status === 404 || cause.status === 410)
    ) {
      // A deleted Run should fall back to the list, not a permanent error.
      onSelectRun("", true);
      return;
    }
    setError(
      cause instanceof Error
        ? cause.message
        : t("panels.teamsPanels.runs.selectedRunUnavailable"),
    );
  });

  useEffect(() => {
    if (!needsLookup) {
      return;
    }
    const controller = new AbortController();
    void getRuntimeTeamRun(runId, { signal: controller.signal }).then(
      (response) => {
        if (!controller.signal.aborted) {
          receive(response);
        }
      },
      (cause: unknown) => {
        if (!controller.signal.aborted) {
          fail(cause);
        }
      },
    );
    return () => controller.abort();
  }, [needsLookup, runId]);

  if (run) {
    return (
      <RuntimeTeamRunMonitor
        capabilities={capabilities}
        initialDetail={detail}
        onRunUpdated={onRunUpdated}
        onSelectRun={onSelectRun}
        run={run}
      />
    );
  }
  if (needsLookup) {
    return (
      <p
        role="status"
        className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-5 py-8 text-center text-sm leading-6 text-muted-foreground"
      >
        {t("panels.teamsPanels.runs.loadingLinkedRun", { id: runId })}
      </p>
    );
  }
  return (
    <div
      role="alert"
      className="rounded-panel-lg border border-accent-gold/25 bg-accent-gold/8 px-5 py-5 text-sm leading-6 text-muted-foreground"
    >
      <p>{t("panels.teamsPanels.runs.linkedRunUnavailable", { id: runId, error })}</p>
      <button
        type="button"
        onClick={() => {
          setError(null);
          onRetry();
        }}
        className="mt-3 min-h-11 rounded-control border border-border px-3 py-2 text-xs font-medium text-foreground transition hover:border-border-strong hover:bg-surface-soft-hover"
      >
        {t("panels.teamsPanels.runs.retry")}
      </button>
    </div>
  );
}
