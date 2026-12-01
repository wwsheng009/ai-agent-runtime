import { RefreshCcwIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { PopoverPanel } from "@/components/ui/popover-panel";
import {
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunPreflightFinding,
  type RuntimeTeamRunPreflightReport,
} from "@/lib/runtime-api";
import { cn } from "@/lib/utils";
import { RunPreflightFindingGroup } from "./runtime-team-run-preflight-findings";
import { RunRoutePreviewList } from "./runtime-team-run-route-preview";

export function RunPlanBinding({ run }: { run: RuntimeTeamRun }) {
  const { t } = useTranslation("workspace");
  if (!run.plan_id) {
    return null;
  }

  return (
    <section
      aria-labelledby="team-run-plan-binding-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <h4
        id="team-run-plan-binding-title"
        className="text-sm font-semibold text-foreground"
      >
        {t("panels.teamsPanels.runs.planBindingTitle")}
      </h4>
      <p className="mt-1 text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.runs.planBindingBoundary")}
      </p>
      <dl className="mt-3 grid gap-2 sm:grid-cols-2">
        <RunFact
          label={t("panels.teamsPanels.runs.planId")}
          value={run.plan_id}
        />
        <RunFact
          label={t("panels.teamsPanels.runs.planRevision")}
          value={String(run.plan_revision ?? "—")}
        />
        {run.plan_revision_id ? (
          <RunFact
            label={t("panels.teamsPanels.runs.planRevisionId")}
            value={run.plan_revision_id}
          />
        ) : null}
        {run.plan_content_hash ? (
          <RunFact
            label={t("panels.teamsPanels.runs.planContentHash")}
            value={run.plan_content_hash}
          />
        ) : null}
        {run.blueprint_definition_id ? (
          <RunFact
            label={t("panels.teamsPanels.runs.blueprintDefinitionId")}
            value={run.blueprint_definition_id}
          />
        ) : null}
        {run.blueprint_version !== undefined ? (
          <RunFact
            label={t("panels.teamsPanels.runs.blueprintVersion")}
            value={String(run.blueprint_version)}
          />
        ) : null}
        {run.blueprint_revision_id ? (
          <RunFact
            label={t("panels.teamsPanels.runs.blueprintRevisionId")}
            value={run.blueprint_revision_id}
          />
        ) : null}
        {run.blueprint_content_hash ? (
          <RunFact
            label={t("panels.teamsPanels.runs.blueprintContentHash")}
            value={run.blueprint_content_hash}
          />
        ) : null}
      </dl>
    </section>
  );
}

export type RunActionBarProps = {
  canStart: boolean;
  capabilities: RuntimeTeamProductCapabilities;
  isDraftRun: boolean;
  isRefreshing: boolean;
  isStarting: boolean;
  legacyTeamId: string | null | undefined;
  onOpenLegacyTeam: (teamId: string) => void;
  onRefresh: () => void;
  onStart: () => void;
  preflight: RuntimeTeamRunPreflightReport | null;
  preflightError: string | null;
  preflightIsSupported: boolean;
  workerSessionLiveness: string | undefined;
};

// 动作栏上移到面板顶部：此前"启动"按钮位于预检明细与事实表之后，草稿 Run
// 的预检一旦有多条发现，主操作就会被推到首屏之外。这里让「是否可启动」
// 与「启动」始终与状态徽标同屏。
export function RunActionBar({
  canStart,
  capabilities,
  isDraftRun,
  isRefreshing,
  isStarting,
  legacyTeamId,
  onOpenLegacyTeam,
  onRefresh,
  onStart,
  preflight,
  preflightError,
  preflightIsSupported,
  workerSessionLiveness,
}: RunActionBarProps) {
  const { t } = useTranslation("workspace");
  const canAdvertiseStart = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_start",
  );
  const livenessUnknown = workerSessionLiveness === "unsupported";
  const blockingReason = !isDraftRun
    ? ""
    : !canAdvertiseStart
      ? t("panels.teamsPanels.runs.startUnsupported")
      : !preflightIsSupported
        ? t("panels.teamsPanels.runs.preflightUnsupported")
        : preflightError
          ? t("panels.teamsPanels.runs.startBlockedByPreflightError")
          : preflight && !preflight.ready
            ? t("panels.teamsPanels.runs.startBlockedByFindings", {
                blockers: preflight.blocker_count,
              })
            : "";

  return (
    <div className="mt-3 flex flex-col gap-2 rounded-card border border-border bg-surface-softer px-3 py-2.5">
      <div className="flex flex-wrap items-center gap-2">
        {isDraftRun && canAdvertiseStart ? (
          <button
            type="button"
            onClick={onStart}
            disabled={isStarting || !canStart}
            title={canStart ? undefined : blockingReason || undefined}
            className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-not-allowed disabled:opacity-60"
          >
            {isStarting
              ? t("panels.teamsPanels.runs.starting")
              : t("panels.teamsPanels.runs.start")}
          </button>
        ) : isDraftRun ? (
          <span className="text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.startUnsupported")}
          </span>
        ) : null}
        <button
          type="button"
          onClick={onRefresh}
          disabled={isRefreshing}
          className="inline-flex min-h-11 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
        >
          <RefreshCcwIcon
            size={14}
            aria-hidden="true"
            className={cn(isRefreshing ? "animate-spin" : "")}
          />
          {t("panels.teamsPanels.runs.refresh")}
        </button>
        {legacyTeamId ? (
          <button
            type="button"
            onClick={() => onOpenLegacyTeam(legacyTeamId)}
            className="min-h-11 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
          >
            {t("panels.teamsPanels.runs.openLegacyTeam")}
          </button>
        ) : null}
      </div>
      {blockingReason ? (
        <p
          role="status"
          aria-live="polite"
          className="text-xs leading-5 text-muted-foreground"
        >
          {blockingReason}
        </p>
      ) : null}
      {livenessUnknown ? (
        <p className="rounded-control border border-accent-gold/25 bg-accent-gold/8 px-2.5 py-1.5 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.runs.workerSessionLivenessUnsupported")}
        </p>
      ) : null}
    </div>
  );
}

export type RunPreflightSummaryProps = {
  anchor: HTMLElement | null;
  isPreflightLoading: boolean;
  observedRun: RuntimeTeamRun;
  onCloseDetails: () => void;
  onRefreshPreflight: () => void;
  onShowDetails: (anchor: HTMLElement) => void;
  preflight: RuntimeTeamRunPreflightReport | null;
  preflightBlockers: RuntimeTeamRunPreflightFinding[];
  preflightError: string | null;
  preflightFindings: RuntimeTeamRunPreflightFinding[];
  preflightInfos: RuntimeTeamRunPreflightFinding[];
  preflightIsSupported: boolean;
  preflightWarnings: RuntimeTeamRunPreflightFinding[];
};

// 预检从"整块内联明细"改为"一行结论 + 详情弹层"：草稿 Run 的预检可能返回
// 十几条发现，全部内联会把版本/时间等事实表推到很远。默认只显示结论和计数，
// 逐条发现与修复建议放到锚定弹层里。
export function RunPreflightSummary({
  anchor,
  isPreflightLoading,
  observedRun,
  onCloseDetails,
  onRefreshPreflight,
  onShowDetails,
  preflight,
  preflightBlockers,
  preflightError,
  preflightFindings,
  preflightInfos,
  preflightIsSupported,
  preflightWarnings,
}: RunPreflightSummaryProps) {
  const { t } = useTranslation("workspace");
  const current =
    preflight &&
    preflight.run_id === observedRun.id &&
    preflight.version === observedRun.version
      ? preflight
      : null;
  const detailsOpen = anchor !== null;

  return (
    <section
      aria-labelledby="team-run-preflight-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h4
            id="team-run-preflight-title"
            className="text-sm font-semibold text-foreground"
          >
            {t("panels.teamsPanels.runs.preflightTitle")}
          </h4>
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.preflightBoundary")}
          </p>
        </div>
        {preflightIsSupported ? (
          <button
            type="button"
            onClick={onRefreshPreflight}
            disabled={isPreflightLoading}
            className="min-h-11 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
          >
            {isPreflightLoading
              ? t("panels.teamsPanels.runs.preflightChecking")
              : t("panels.teamsPanels.runs.retryPreflight")}
          </button>
        ) : null}
      </div>

      {!preflightIsSupported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.preflightUnsupported")}
        </p>
      ) : isPreflightLoading && !current ? (
        <p
          role="status"
          aria-live="polite"
          className="mt-3 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.preflightLoading")}
        </p>
      ) : current ? (
        <div className="mt-3 space-y-2">
          {preflightError ? (
            <div
              role="alert"
              className="rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.preflightError", {
                error: preflightError,
              })}
            </div>
          ) : null}
          {preflightError ? (
            <p
              role="status"
              aria-live="polite"
              className="rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.preflightLastKnownGood")}
            </p>
          ) : null}
          <div
            role="status"
            aria-live="polite"
            aria-atomic="true"
            className="flex flex-wrap items-center gap-2 text-sm"
          >
            <Badge>
              {current.ready
                ? t("panels.teamsPanels.runs.preflightReady")
                : t("panels.teamsPanels.runs.preflightBlocked")}
            </Badge>
            <span className="text-muted-foreground">
              {t("panels.teamsPanels.runs.preflightCounts", {
                blockers: current.blocker_count,
                warnings: current.warning_count,
                infos: current.info_count,
              })}
            </span>
            {preflightFindings.length > 0 ? (
              <button
                type="button"
                onClick={(event) => onShowDetails(event.currentTarget)}
                aria-haspopup="dialog"
                aria-expanded={detailsOpen}
                className="min-h-11 rounded-control border border-border px-2.5 py-1.5 text-xs font-medium text-foreground transition hover:border-border-strong hover:bg-surface-soft-hover"
              >
                {t("panels.teamsPanels.runs.preflightShowDetails", {
                  count: preflightFindings.length,
                })}
              </button>
            ) : null}
          </div>
          {preflightFindings.length === 0 ? (
            <p className="text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.preflightNoFindings")}
            </p>
          ) : preflightBlockers.length > 0 ? (
            <p className="text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.runs.preflightFirstBlocker", {
                message: preflightBlockers[0].message,
              })}
            </p>
          ) : null}
          <p className="text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.routePreviewCapability", {
              capability: current.route_preview_capability,
            })}
          </p>
          {current.route_previews && current.route_previews.length > 0 ? (
            <RunRoutePreviewList previews={current.route_previews} />
          ) : null}
        </div>
      ) : preflightError ? (
        <div
          role="alert"
          className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.preflightError", {
            error: preflightError,
          })}
        </div>
      ) : isPreflightLoading ? (
        <p
          role="status"
          aria-live="polite"
          className="mt-3 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.preflightLoading")}
        </p>
      ) : (
        <p
          role="status"
          className="mt-3 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.preflightStale")}
        </p>
      )}

      <PopoverPanel
        anchor={anchor}
        labelledBy="team-run-preflight-details-title"
        onClose={onCloseDetails}
        open={detailsOpen}
        side="bottom"
        width={420}
        maxHeight={460}
      >
        <div className="flex items-start justify-between gap-3 border-b border-border px-3.5 py-2.5">
          <div>
            <h5
              id="team-run-preflight-details-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.preflightDetailsTitle")}
            </h5>
            <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.runs.preflightDetailsHint", {
                capability: current?.route_preview_capability ?? "—",
              })}
            </p>
          </div>
          <button
            type="button"
            onClick={onCloseDetails}
            aria-label={t("panels.teamsPanels.runs.preflightDetailsClose")}
            className="shrink-0 rounded-control border border-border px-2 py-1 text-xs text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
          >
            ✕
          </button>
        </div>
        <div className="min-h-0 flex-1 space-y-3 overflow-y-auto px-3.5 py-3">
          {preflightBlockers.length > 0 ? (
            <RunPreflightFindingGroup
              findings={preflightBlockers}
              title={t("panels.teamsPanels.runs.preflightBlockers")}
            />
          ) : null}
          {preflightWarnings.length > 0 ? (
            <RunPreflightFindingGroup
              findings={preflightWarnings}
              title={t("panels.teamsPanels.runs.preflightWarnings")}
            />
          ) : null}
          {preflightInfos.length > 0 ? (
            <RunPreflightFindingGroup
              findings={preflightInfos}
              title={t("panels.teamsPanels.runs.preflightInfos")}
            />
          ) : null}
          {preflightFindings.length === 0 ? (
            <p className="text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.preflightNoFindings")}
            </p>
          ) : null}
        </div>
      </PopoverPanel>
    </section>
  );
}

export function RunFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 rounded-card border border-border bg-surface-softer px-3 py-2">
      <dt className="app-text-11 uppercase tracking-[0.12em] text-muted-foreground">
        {label}
      </dt>
      <dd className="mt-1 break-words text-sm text-foreground">{value}</dd>
    </div>
  );
}
