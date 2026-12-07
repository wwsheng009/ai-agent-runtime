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
  // 跨面板导流：执行计划详情页「用此计划新建运行 →」会带这两个参数跳过来。
  const linkPlanId = (searchParams.get("team_plan_id") ?? "").trim();
  const linkPlanRevisionNumber = Number(
    searchParams.get("team_plan_revision") ?? "",
  );
  const linkPlanRevision =
    Number.isInteger(linkPlanRevisionNumber) && linkPlanRevisionNumber > 0
      ? linkPlanRevisionNumber
      : null;
  const [createMode, setCreateMode] = useState<"closed" | "wizard" | "studio">(
    "closed",
  );
  const [studioSeed, setStudioSeed] = useState<TeamWizardSeed | null>(null);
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

  // 带 team_plan_id 进来时自动展开向导，让「计划 → 运行」一步到位。
  useEffect(() => {
    if (!linkPlanId || !canCreateDraft) {
      return;
    }
    setCreateMode("wizard");
  }, [canCreateDraft, linkPlanId]);

  function clearPlanLink() {
    setSearchParams(
      (current) => {
        const next = new URLSearchParams(current);
        next.delete("team_plan_id");
        next.delete("team_plan_revision");
        return next;
      },
      { replace: true },
    );
  }

  function handleStudioCreated(run: RuntimeTeamRun) {
    onRunUpdated(run);
    selectRun(run.id);
    setCreateMode("closed");
    setStudioSeed(null);
    if (linkPlanId) {
      clearPlanLink();
    }
  }

  function handleStudioCancel() {
    setCreateMode("closed");
    setStudioSeed(null);
    if (linkPlanId) {
      clearPlanLink();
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
          initialPlanId={linkPlanId || undefined}
          initialPlanRevision={linkPlanRevision}
          onAdvanced={handleWizardAdvanced}
          onCancel={handleStudioCancel}
          onCreated={handleStudioCreated}
        />
      ) : null}
      {createMode === "studio" ? (
        <TeamStudioPanel
          capabilities={capabilities}
          initialDependencies={studioSeed?.dependencies}
          initialGoal={studioSeed?.goal}
          initialMembers={studioSeed?.members}
          initialPlanId={linkPlanId || undefined}
          initialPlanRevision={linkPlanRevision}
          initialTasks={studioSeed?.tasks}
          onCancel={handleStudioCancel}
          onCreated={handleStudioCreated}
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
          sourceSessionId={sourceSessionId}
          selectedRunId={selectedRunId}
        />

        <div className="min-w-0">
          {selectedRun ? (
            <RuntimeTeamRunMonitor
              capabilities={capabilities}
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
