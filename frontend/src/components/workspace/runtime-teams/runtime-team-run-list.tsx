import { PlusIcon, RefreshCcwIcon } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";
import type { RuntimeTeamRun } from "@/lib/runtime-api";
import { useTranslation } from "react-i18next";

import { useRuntimeTeamStatusLabels } from "./use-runtime-team-status-labels";

type RuntimeTeamRunListProps = {
  error: string | null;
  isLoading: boolean;
  /** 空状态里的下一步动作；未提供时不渲染，保持纯展示。 */
  onCreateRun?: () => void;
  onRetry: () => void;
  onSelectRun: (runId: string) => void;
  runs: RuntimeTeamRun[];
  workspaceScope: boolean;
  onScopeChange?: (workspace: boolean) => void;
  selectedRunId: string;
};

export function RuntimeTeamRunList({
  error,
  isLoading,
  onCreateRun,
  onRetry,
  onSelectRun,
  runs,
  workspaceScope,
  onScopeChange,
  selectedRunId,
}: RuntimeTeamRunListProps) {
  const { t } = useTranslation("workspace");
  const { labelStatus, labelPhase, labelSummary } =
    useRuntimeTeamStatusLabels();

  return (
    <aside className="rounded-panel-lg border border-border bg-surface-softer p-2.5">
      <div className="mb-2.5 flex items-center justify-between gap-3 px-0.5">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {t("panels.teamsPanels.runs.title")}
          </div>
          <div className="mt-0.5 text-sm font-semibold text-foreground">
            {t("panels.teamsPanels.runs.selectRun")}
          </div>
        </div>
        <Badge>{runs.length}</Badge>
      </div>
      {onScopeChange ? (
        <select
          aria-label={t("panels.teamsPanels.runs.scope")}
          className="mb-2.5 min-h-11 w-full rounded-control border border-border bg-surface-solid px-2 text-sm text-foreground focus-visible:ring-2 focus-visible:ring-accent-teal"
          value={workspaceScope ? "workspace" : "session"}
          onChange={(event) => onScopeChange(event.target.value === "workspace")}
        >
          <option value="session">{t("panels.teamsPanels.runs.currentSession")}</option>
          <option value="workspace">{t("panels.teamsPanels.runs.workspace")}</option>
        </select>
      ) : null}

      {error ? (
        <div className="mb-2 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.runs.unavailable", { error })}
          <button
            type="button"
            onClick={onRetry}
            className="mt-2 inline-flex min-h-11 items-center gap-1.5 rounded-control border border-border px-2.5 py-1.5 text-xs font-medium text-foreground transition hover:border-border-strong hover:bg-surface-soft-hover"
          >
            <RefreshCcwIcon size={13} aria-hidden="true" />
            {t("panels.teamsPanels.runs.retry")}
          </button>
        </div>
      ) : null}

      {isLoading && runs.length === 0 ? (
        <div className="rounded-card border border-dashed border-border px-3 py-3 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.loading")}
        </div>
      ) : runs.length > 0 ? (
        <div className="space-y-1.5 xl:max-h-[calc(100vh-18rem)] xl:overflow-y-auto xl:pr-1">
          {runs.map((run) => {
            const isActive = run.id === selectedRunId;
            return (
              <button
                key={run.id}
                type="button"
                onClick={() => onSelectRun(run.id)}
                aria-current={isActive ? "true" : undefined}
                className={cn(
                  "w-full rounded-card border px-3 py-2.5 text-left transition",
                  isActive
                    ? "border-accent-teal/30 bg-accent-teal/10 shadow-[0_0_0_1px_rgba(143,208,198,0.12)]"
                    : "border-border bg-surface-soft hover:border-border-strong hover:bg-surface-soft-hover",
                )}
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="truncate text-sm font-semibold text-foreground">
                      {run.goal || t("panels.teamsPanels.runs.untitled")}
                    </div>
                    <div className="mt-1 truncate font-mono text-[11px] text-muted-foreground">
                      {run.id}
                    </div>
                  </div>
                  <span className="shrink-0 app-text-11 uppercase tracking-[0.12em] text-muted-foreground">
                    {labelStatus(run.status)}
                  </span>
                </div>
                <div className="mt-2 flex flex-wrap gap-1.5 app-text-11 uppercase tracking-[0.12em] text-muted-foreground">
                  <span>{labelPhase(run.phase)}</span>
                  <span>
                    {t("panels.teamsPanels.runs.summaryShort", {
                      state: labelSummary(run.summary_state),
                    })}
                  </span>
                </div>
              </button>
            );
          })}
        </div>
      ) : !isLoading ? (
        <div className="rounded-card border border-dashed border-border px-3 py-3 text-sm leading-6 text-muted-foreground">
          <p>{t("panels.teamsPanels.runs.empty")}</p>
          {onCreateRun ? (
            <button
              className="mt-2 inline-flex min-h-11 items-center gap-1.5 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-2.5 py-1.5 text-xs font-medium text-foreground transition hover:bg-accent-teal/20"
              type="button"
              onClick={onCreateRun}
            >
              <PlusIcon aria-hidden="true" size={13} />
              {t("panels.teamsPanels.runs.emptyAction")}
            </button>
          ) : null}
        </div>
      ) : null}
    </aside>
  );
}
