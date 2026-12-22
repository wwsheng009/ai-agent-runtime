import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import {
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunResponse,
} from "@/lib/runtime-api";

import { RunPromptPreview } from "./runtime-team-prompt-preview";
import { RuntimeTeamRunLineage } from "./runtime-team-run-lineage";
import { RuntimeTeamRunAttemptsPanel } from "./runtime-team-run-attempts-panel";
import { RuntimeTeamRunArtifactsPanel } from "./runtime-team-run-artifacts-panel";
import { RuntimeTeamRunBudgetPanel } from "./runtime-team-run-budget-panel";
import { RuntimeTeamRunExecutionPanel } from "./runtime-team-run-execution-panel";
import { RuntimeTeamRunGatesPanel } from "./runtime-team-run-gates-panel";
import { RuntimeTeamRunPlanPanel } from "./runtime-team-run-plan-panel";
import { RuntimeTeamRunTimeline } from "./runtime-team-run-timeline";
import { TeamDisclosure } from "./team-disclosure";
import { useRuntimeTeamStatusLabels } from "./use-runtime-team-status-labels";
import { TeamRunControls } from "./team-run-controls";
import {
  RunActionBar,
  RunFact,
  RunPlanBinding,
  RunPreflightSummary,
} from "./runtime-team-run-monitor-sections";
import { formatTimestamp } from "./runtime-team-runs-view-utils";
import { useRuntimeTeamRunMonitor } from "./use-runtime-team-run-monitor";

type RuntimeTeamRunMonitorProps = {
  capabilities: RuntimeTeamProductCapabilities;
  initialDetail?: RuntimeTeamRunResponse | null;
  onRunUpdated: (run: RuntimeTeamRun) => void;
  onSelectRun: (runId: string) => void;
  run: RuntimeTeamRun;
};

/**
 * 运行是否需要用户立刻关注（失败/取消/总结失败）。
 * 只用于决定默认展开哪些诊断面板，不改变任何状态判定。
 */
function runNeedsAttention(run: RuntimeTeamRun): boolean {
  const status = run.status.trim().toLowerCase();
  return (
    status === "failed" ||
    status === "canceled" ||
    status === "cancelled" ||
    run.summary_state === "failed"
  );
}

export function RuntimeTeamRunMonitor({
  capabilities,
  initialDetail,
  onRunUpdated,
  onSelectRun,
  run,
}: RuntimeTeamRunMonitorProps) {
  const { t } = useTranslation("workspace");
  const { labelPhase } = useRuntimeTeamStatusLabels();
  const {
    applyRunUpdate,
    canStart,
    error,
    handleStart,
    isDraftRun,
    isPreflightLoading,
    isRefreshing,
    isStarting,
    loadPreflight,
    observeRun,
    preflight,
    preflightBlockers,
    preflightDetailsAnchor,
    preflightError,
    preflightFindings,
    preflightInfos,
    preflightIsSupported,
    preflightWarnings,
    setPreflightDetailsAnchor,
    startError,
    statusLabel,
    summaryDetail,
    summaryLabel,
    temporarilyUnavailable,
    observedRun,
  } = useRuntimeTeamRunMonitor({ capabilities, initialDetail, onRunUpdated, run });
  const summaryText = summaryDetail?.latest_summary?.trim();

  return (
    <section className="rounded-panel border border-border bg-surface-solid p-3">
      <RuntimeTeamRunLineage run={observedRun} />
      <div className="flex flex-col gap-3 border-b border-border pb-3 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {t("panels.teamsPanels.runs.monitorEyebrow")}
          </div>
          <h3 className="mt-1 break-words text-lg font-semibold text-foreground">
            {observedRun.goal || t("panels.teamsPanels.runs.untitled")}
          </h3>
          <div className="mt-1 break-all font-mono text-xs text-muted-foreground">
            {observedRun.id}
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge>{statusLabel}</Badge>
          <Badge>{labelPhase(observedRun.phase)}</Badge>
          <Badge>{summaryLabel}</Badge>
        </div>
      </div>

      {runNeedsAttention(observedRun) ? (
        <div
          role="alert"
          className="mt-3 rounded-card border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          <p className="font-medium text-foreground">
            {t("panels.teamsPanels.runs.attentionTitle", {
              status: statusLabel,
              phase: labelPhase(observedRun.phase),
            })}
          </p>
          <p className="mt-1 text-xs leading-5">
            {t("panels.teamsPanels.runs.attentionHint")}
          </p>
        </div>
      ) : null}

      <RunActionBar
        canStart={canStart}
        capabilities={capabilities}
        isDraftRun={isDraftRun}
        isRefreshing={isRefreshing}
        isStarting={isStarting}
        onRefresh={() => void observeRun()}
        onStart={() => void handleStart()}
        preflight={preflight}
        preflightError={preflightError}
        preflightIsSupported={preflightIsSupported}
        workerSessionLiveness={capabilities.worker_session_liveness}
      />

      <TeamRunControls
        capabilities={capabilities}
        onRefreshRun={observeRun}
        onRunSelected={onSelectRun}
        onRunUpdated={applyRunUpdate}
        run={observedRun}
      />

      {error ? (
        <div
          role="status"
          aria-live="polite"
          className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {temporarilyUnavailable
            ? t("panels.teamsPanels.runs.temporarilyUnavailable", { error })
            : t("panels.teamsPanels.runs.stale", { error })}
        </div>
      ) : null}
      {startError ? (
        <div className="mt-3 rounded-card border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.startFailedWithReason", {
            error: startError,
          })}
        </div>
      ) : null}

      <dl className="mt-4 grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        <RunFact
          label={t("panels.teamsPanels.runs.phase")}
          value={labelPhase(observedRun.phase)}
        />
        <RunFact
          label={t("panels.teamsPanels.runs.version")}
          value={String(observedRun.version)}
        />
        <RunFact
          label={t("panels.teamsPanels.runs.compatibilityTeamEventSequence")}
          value={String(observedRun.event_seq)}
        />
        <RunFact
          label={t("panels.teamsPanels.runs.summary")}
          value={summaryLabel}
        />
        <RunFact
          label={t("panels.teamsPanels.runs.createdAt")}
          value={formatTimestamp(observedRun.created_at)}
        />
        <RunFact
          label={t("panels.teamsPanels.runs.startedAt")}
          value={formatTimestamp(observedRun.started_at)}
        />
        <RunFact
          label={t("panels.teamsPanels.runs.terminalAt")}
          value={formatTimestamp(observedRun.terminal_at)}
        />
      </dl>

      <RunPlanBinding run={observedRun} />

      <RuntimeTeamRunExecutionPanel
        capabilities={capabilities}
        run={observedRun}
      />

      <RuntimeTeamRunPlanPanel
        capabilities={capabilities}
        onRefreshRun={observeRun}
        onRunUpdated={applyRunUpdate}
        run={observedRun}
      />

      <div className="mt-4 space-y-2">
        <TeamDisclosure summary={t("panels.teamsPanels.runs.budgetTitle")}>
          <RuntimeTeamRunBudgetPanel
            capabilities={capabilities}
            run={observedRun}
          />
        </TeamDisclosure>

        <TeamDisclosure
          defaultOpen={runNeedsAttention(observedRun)}
          summary={t("panels.teamsPanels.runs.gatesTitle")}
        >
          <RuntimeTeamRunGatesPanel
            capabilities={capabilities}
            run={observedRun}
          />
        </TeamDisclosure>

        <TeamDisclosure
          defaultOpen={runNeedsAttention(observedRun)}
          summary={t("panels.teamsPanels.runs.artifactsTitle")}
        >
          <RuntimeTeamRunArtifactsPanel
            capabilities={capabilities}
            run={observedRun}
          />
        </TeamDisclosure>

        <TeamDisclosure summary={t("panels.teamsPanels.runs.attemptsTitle")}>
          <RuntimeTeamRunAttemptsPanel
            capabilities={capabilities}
            run={observedRun}
          />
        </TeamDisclosure>

        <TeamDisclosure summary={t("panels.teamsPanels.runs.timelineTitle")}>
          <RuntimeTeamRunTimeline
            capabilities={capabilities}
            run={observedRun}
          />
        </TeamDisclosure>
      </div>

      <div className="mt-4 min-w-0 rounded-card border border-border bg-surface-softer px-3 py-3 text-sm leading-6 text-muted-foreground">
        <p role="status">
          {observedRun.summary_state === "pending"
            ? t("panels.teamsPanels.runs.summaryPending")
            : observedRun.summary_state === "ready"
              ? t("panels.teamsPanels.runs.summaryReady")
              : observedRun.summary_state === "failed"
                ? t("panels.teamsPanels.runs.summaryFailed")
                : t("panels.teamsPanels.runs.summaryNotApplicable")}
          {summaryText && summaryDetail?.latest_summary_fallback ? (
            <span className="ml-2 font-medium text-foreground">
              {t("panels.teamsPanels.runs.summaryFallback")}
            </span>
          ) : null}
        </p>
        {summaryText ? (
          <p className="mt-2 whitespace-pre-wrap text-foreground [overflow-wrap:anywhere]">
            {summaryText}
          </p>
        ) : observedRun.summary_state === "ready" && !error ? (
          <p className="mt-1">
            {isRefreshing
              ? t("panels.teamsPanels.runs.summaryLoading")
              : t("panels.teamsPanels.runs.summaryUnavailable")}
          </p>
        ) : null}
      </div>

      {isDraftRun ? (
        <RunPreflightSummary
          anchor={preflightDetailsAnchor}
          isPreflightLoading={isPreflightLoading}
          observedRun={observedRun}
          onCloseDetails={() => setPreflightDetailsAnchor(null)}
          onRefreshPreflight={() => void loadPreflight()}
          onShowDetails={setPreflightDetailsAnchor}
          preflight={preflight}
          preflightBlockers={preflightBlockers}
          preflightError={preflightError}
          preflightFindings={preflightFindings}
          preflightInfos={preflightInfos}
          preflightIsSupported={preflightIsSupported}
          preflightWarnings={preflightWarnings}
        />
      ) : null}

      <RunPromptPreview
        key={`${observedRun.id}:${observedRun.version}:${observedRun.snapshot_checksum}`}
        capabilities={capabilities}
        observedRun={observedRun}
      />
    </section>
  );
}
