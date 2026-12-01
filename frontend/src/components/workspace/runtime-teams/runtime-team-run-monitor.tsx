import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import {
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";

import { RunPromptPreview } from "./runtime-team-prompt-preview";
import { RuntimeTeamRunAttemptsPanel } from "./runtime-team-run-attempts-panel";
import { RuntimeTeamRunArtifactsPanel } from "./runtime-team-run-artifacts-panel";
import { RuntimeTeamRunBudgetPanel } from "./runtime-team-run-budget-panel";
import { RuntimeTeamRunGatesPanel } from "./runtime-team-run-gates-panel";
import { RuntimeTeamRunPlanPanel } from "./runtime-team-run-plan-panel";
import { RuntimeTeamRunTimeline } from "./runtime-team-run-timeline";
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
  onOpenLegacyTeam: (teamId: string) => void;
  onRunUpdated: (run: RuntimeTeamRun) => void;
  onSelectRun: (runId: string) => void;
  run: RuntimeTeamRun;
};

export function RuntimeTeamRunMonitor({
  capabilities,
  onOpenLegacyTeam,
  onRunUpdated,
  onSelectRun,
  run,
}: RuntimeTeamRunMonitorProps) {
  const { t } = useTranslation("workspace");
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
    summaryLabel,
    temporarilyUnavailable,
    observedRun,
  } = useRuntimeTeamRunMonitor({ capabilities, onRunUpdated, run });

  return (
    <section className="rounded-panel border border-border bg-surface-solid p-3">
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
          <Badge>{observedRun.phase}</Badge>
          <Badge>{summaryLabel}</Badge>
        </div>
      </div>

      <RunActionBar
        canStart={canStart}
        capabilities={capabilities}
        isDraftRun={isDraftRun}
        isRefreshing={isRefreshing}
        isStarting={isStarting}
        legacyTeamId={observedRun.legacy_team_id}
        onOpenLegacyTeam={onOpenLegacyTeam}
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
          value={observedRun.phase}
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
        <RunFact
          label={t("panels.teamsPanels.runs.compatibility")}
          value={observedRun.compatibility_mode || "—"}
        />
      </dl>

      <RunPlanBinding run={observedRun} />

      <RuntimeTeamRunPlanPanel
        capabilities={capabilities}
        onRefreshRun={observeRun}
        onRunUpdated={applyRunUpdate}
        run={observedRun}
      />

      <RuntimeTeamRunBudgetPanel
        capabilities={capabilities}
        run={observedRun}
      />

      <RuntimeTeamRunArtifactsPanel
        capabilities={capabilities}
        run={observedRun}
      />

      <RuntimeTeamRunGatesPanel capabilities={capabilities} run={observedRun} />

      <div className="mt-4 rounded-card border border-border bg-surface-softer px-3 py-3 text-sm leading-6 text-muted-foreground">
        {observedRun.summary_state === "pending"
          ? t("panels.teamsPanels.runs.summaryPending")
          : observedRun.summary_state === "ready"
            ? t("panels.teamsPanels.runs.summaryReady")
            : observedRun.summary_state === "failed"
              ? t("panels.teamsPanels.runs.summaryFailed")
              : t("panels.teamsPanels.runs.summaryNotApplicable")}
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

      <RuntimeTeamRunAttemptsPanel
        capabilities={capabilities}
        run={observedRun}
      />

      <RuntimeTeamRunTimeline capabilities={capabilities} run={observedRun} />
    </section>
  );
}
