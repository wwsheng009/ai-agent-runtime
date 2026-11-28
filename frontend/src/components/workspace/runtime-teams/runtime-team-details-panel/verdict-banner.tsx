import {
  AlertTriangleIcon,
  CheckCircle2Icon,
  LoaderCircleIcon,
} from "lucide-react";
import { useTranslation } from "react-i18next";

import {
  getSummaryCount,
  type TeamDetailsState,
  truncateIdentifier,
} from "@/components/workspace/runtime-teams/shared";
import { cn } from "@/lib/utils";
import type {
  RuntimeTeamRecord,
  RuntimeTeamSummaryEntry,
} from "@/types/runtime";

type RuntimeTeamVerdictBannerProps = {
  details: TeamDetailsState;
  isDetailsLoading: boolean;
  selectedSummary: RuntimeTeamSummaryEntry | undefined;
  selectedTeam: RuntimeTeamRecord;
};

type VerdictTone = "blocked" | "failed" | "running" | "done" | "unknown";

const toneClass: Record<VerdictTone, string> = {
  blocked: "border-accent-orange/28 bg-accent-orange/10",
  failed: "border-accent-orange/28 bg-accent-orange/10",
  running: "border-accent-teal/28 bg-accent-teal/10",
  done: "border-accent-gold/28 bg-accent-gold/10",
  unknown: "border-border bg-surface-soft",
};

function resolveTone(
  status: string,
  blockerCount: number,
  failedCount: number,
): VerdictTone {
  const normalized = status.trim().toLowerCase();
  if (normalized === "failed" || normalized === "canceled") {
    return "failed";
  }
  if (normalized === "done" || normalized === "completed") {
    return failedCount > 0 ? "failed" : "done";
  }
  if (blockerCount > 0) {
    return "blocked";
  }
  if (normalized === "active" || normalized === "running") {
    return "running";
  }
  return normalized ? "done" : "unknown";
}

/**
 * Single-glance conclusion for the selected team: what state it is in, why, and
 * what the reader should do next. It sits above every collapsible section so the
 * panel opens with an answer instead of a list of regions.
 */
export function RuntimeTeamVerdictBanner({
  details,
  isDetailsLoading,
  selectedSummary,
  selectedTeam,
}: RuntimeTeamVerdictBannerProps) {
  const { t } = useTranslation("workspace");
  const status = details.liveTeamStatus || selectedTeam.status || "";
  const blockerCount = details.preflight?.preflight.blocker_count ?? 0;
  const warningCount = details.preflight?.preflight.warning_count ?? 0;
  const failedCount = getSummaryCount(selectedSummary, "tasks", "failed");
  const doneCount = getSummaryCount(selectedSummary, "tasks", "done");
  const runningCount = getSummaryCount(selectedSummary, "tasks", "running");
  const readyCount = getSummaryCount(selectedSummary, "tasks", "ready");
  const totalTasks = selectedSummary?.tasks.total ?? details.tasks.length;
  const topBlocker = details.preflight?.preflight.findings?.find(
    (finding) => finding.severity === "blocker",
  );
  const tone = resolveTone(status, blockerCount, failedCount);

  const conclusion = (() => {
    switch (tone) {
      case "failed":
        return t("panels.teamsPanels.details.verdict.failed", {
          count: failedCount,
        });
      case "blocked":
        return t("panels.teamsPanels.details.verdict.blocked", {
          count: blockerCount,
        });
      case "running":
        return t("panels.teamsPanels.details.verdict.running", {
          count: runningCount,
        });
      case "done":
        return t("panels.teamsPanels.details.verdict.done", {
          count: doneCount,
        });
      default:
        return t("panels.teamsPanels.details.verdict.unknown");
    }
  })();

  const nextStep = (() => {
    if (topBlocker?.remediation) {
      return topBlocker.remediation;
    }
    if (tone === "failed") {
      return t("panels.teamsPanels.details.verdict.nextStepNewTeam");
    }
    if (tone === "blocked") {
      return t("panels.teamsPanels.details.verdict.nextStepFixBlocker");
    }
    if (tone === "running") {
      return t("panels.teamsPanels.details.verdict.nextStepWait");
    }
    return "";
  })();

  const ToneIcon =
    tone === "failed" || tone === "blocked"
      ? AlertTriangleIcon
      : tone === "running"
        ? LoaderCircleIcon
        : CheckCircle2Icon;

  return (
    <div
      className={cn("rounded-panel border px-3.5 py-3", toneClass[tone])}
      role="status"
    >
      <div className="flex flex-wrap items-center gap-2">
        <ToneIcon
          size={16}
          className={cn(
            "shrink-0 text-foreground/70",
            tone === "running" ? "animate-spin" : "",
          )}
          aria-hidden="true"
        />
        <span className="text-base font-semibold text-foreground">
          {conclusion}
        </span>
        <span className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
          {status || t("panels.teamsPanels.details.statusUnknown")}
        </span>
        <span className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
          {truncateIdentifier(selectedTeam.id, 22)}
        </span>
        {isDetailsLoading ? (
          <LoaderCircleIcon
            size={13}
            className="animate-spin text-muted-foreground"
          />
        ) : null}
      </div>

      <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
        <span>
          {t("panels.teamsPanels.details.verdict.taskBreakdown", {
            total: totalTasks,
            ready: readyCount,
            running: runningCount,
            done: doneCount,
            failed: failedCount,
          })}
        </span>
        {blockerCount > 0 || warningCount > 0 ? (
          <span>
            {t("panels.teamsPanels.details.verdict.preflightBreakdown", {
              blockers: blockerCount,
              warnings: warningCount,
            })}
          </span>
        ) : null}
      </div>

      {topBlocker ? (
        <div className="mt-2 rounded-card border border-border/70 bg-surface-solid/60 px-2.5 py-2">
          <code className="text-xs font-semibold text-foreground">
            {topBlocker.code}
          </code>
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {topBlocker.message}
          </p>
        </div>
      ) : null}

      {nextStep ? (
        <p className="mt-2 text-xs leading-5 text-foreground/80">{nextStep}</p>
      ) : null}
    </div>
  );
}
