// 由 components/workspace/runtime-teams.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { ChevronDownIcon, RefreshCcwIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import {
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
} from "@/lib/runtime-api";
import { cn } from "@/lib/utils";
import { useTranslation } from "react-i18next";

import { type RuntimeTeamsView } from "./types";
import { TeamStageNav } from "./team-stage-nav";

type TeamsSummarySectionProps = {
  activeRunCount: number;
  activeView: RuntimeTeamsView;
  capabilities: RuntimeTeamProductCapabilities;
  error: string | null;
  isRefreshing?: boolean;
  onRefresh?: () => void;
  runCount: number;
  setActiveView: (view: RuntimeTeamsView) => void;
};

export function TeamsSummarySection({
  activeRunCount,
  activeView,
  capabilities,
  error,
  isRefreshing,
  onRefresh,
  runCount,
  setActiveView,
}: TeamsSummarySectionProps) {
  const { t } = useTranslation("workspace");
  const studioDraftCapability = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_draft_create",
  )
    ? "supported"
    : capabilities.run_draft_create === "unsupported"
      ? "unsupported"
      : "unknown";

  return (
    <>
      <div className="mb-3 flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 xl:flex-row xl:items-center xl:justify-between">
        <div className="flex flex-wrap gap-2">
          <Badge>
            {t("panels.teamsPanels.summary.runsBadge", { count: runCount })}
          </Badge>
          {activeRunCount > 0 ? (
            <Badge>
              {t("panels.teamsPanels.summary.activeRunsBadge", {
                count: activeRunCount,
              })}
            </Badge>
          ) : null}
        </div>

        <div className="flex flex-wrap items-start gap-2">
          <div className="min-w-0 flex-1">
            <TeamStageNav activeView={activeView} setActiveView={setActiveView} />
          </div>
          {onRefresh ? (
            <button
              type="button"
              onClick={onRefresh}
              className="mt-0.5 inline-flex size-8 shrink-0 items-center justify-center self-start rounded-control border border-border bg-surface-soft text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
              aria-label={t("sidebar.refreshRuntimeTeams")}
            >
              <RefreshCcwIcon
                size={14}
                className={cn(isRefreshing ? "animate-spin" : "")}
              />
            </button>
          ) : null}
        </div>
      </div>

      {error ? (
        <div className="rounded-panel border border-accent-gold/18 bg-accent-gold/8 px-3.5 py-3 text-sm leading-6 text-muted-foreground">
          {error}
        </div>
      ) : null}

      {/*
        Boundary/disclaimer copy used to sit full-width on the first screen and
        competed with the actual team content. It is reference material, so it
        is collapsed by default instead of being deleted.
      */}
      <details className="group mb-3 rounded-panel border border-border bg-surface-soft px-3.5 py-2 text-sm leading-6 text-muted-foreground">
        <summary className="flex cursor-pointer list-none items-center gap-1.5 text-xs text-muted-foreground/80 hover:text-foreground">
          <ChevronDownIcon
            size={13}
            className="transition-transform duration-200 group-open:rotate-0 -rotate-90"
          />
          {t("panels.teamsPanels.details.collapsibleHint")}
        </summary>
        <div className="mt-2" role="note">
          <p>{t("panels.teamsPanels.summary.modeBoundary")}</p>
          <p className="mt-1 text-xs text-muted-foreground/80">
            {studioDraftCapability === "supported"
              ? t("panels.teamsPanels.summary.studioDraftSupported")
              : studioDraftCapability === "unsupported"
                ? t("panels.teamsPanels.summary.studioDraftUnsupported")
                : t("panels.teamsPanels.summary.studioDraftUnknown")}
          </p>
        </div>
      </details>

    </>
  );
}
