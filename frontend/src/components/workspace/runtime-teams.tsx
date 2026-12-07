// Team 面板入口：team_runs 是唯一对外运行模型。
// 定义/计划/工作流/蓝图是配置视图；旧版团队详情与快速派单入口已删除。

import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useSearchParams } from "react-router-dom";

import { cn } from "@/lib/utils";

import { RuntimeTeamRunsView } from "./runtime-teams/runtime-team-runs-view";
import { TeamBlueprintsPanel } from "./runtime-teams/team-blueprints-panel";
import { TeamPlansPanel } from "./runtime-teams/team-plans-panel";
import { TeamProfilesPanel } from "./runtime-teams/team-profiles-panel";
import { TeamWorkflowsPanel } from "./runtime-teams/team-workflows-panel";
import { TeamsSummarySection } from "./runtime-teams/summary-section";
import {
  resolveRuntimeTeamsView,
  shouldPersistDefaultRuntimeTeamsView,
  type RuntimeTeamsProps,
} from "./runtime-teams/types";
import { useTeamRuns } from "./runtime-teams/use-team-runs";
import { useTeamViewNavigation } from "./runtime-teams/use-team-view-navigation";

export function RuntimeTeams({
  className,
  error,
  isRefreshing,
  onRefresh,
  showHeader = true,
  sourceSessionId,
}: RuntimeTeamsProps) {
  const { t } = useTranslation("workspace");
  const [searchParams, setSearchParams] = useSearchParams();
  const requestedView = searchParams.get("team_view");
  const activeView = resolveRuntimeTeamsView(requestedView);
  const { setActiveView, openRunFromPlan } = useTeamViewNavigation();
  const {
    capabilities: teamRunCapabilities,
    error: teamRunsError,
    isLoading: isTeamRunsLoading,
    refresh: refreshTeamRuns,
    runs: teamRuns,
    updateRun: handleRunUpdated,
  } = useTeamRuns(sourceSessionId);

  const activeRunCount = teamRuns.filter(
    (run) => run.status.trim().toLowerCase() === "active",
  ).length;

  useEffect(() => {
    if (!shouldPersistDefaultRuntimeTeamsView(requestedView)) {
      return;
    }
    setSearchParams(
      (current) => {
        const next = new URLSearchParams(current);
        next.set("team_view", "runs");
        return next;
      },
      { replace: true },
    );
  }, [requestedView, setSearchParams]);

  function handleRefresh() {
    onRefresh?.();
    void refreshTeamRuns();
  }

  return (
    <section className={cn(showHeader ? "mt-4" : "mt-0", className)}>
      {showHeader ? (
        <div className="mb-2 flex items-center justify-between">
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {t("panels.teamsDispatch.summary.header")}
          </div>
        </div>
      ) : null}

      <TeamsSummarySection
        activeRunCount={activeRunCount}
        activeView={activeView}
        capabilities={teamRunCapabilities}
        error={error}
        isRefreshing={isRefreshing}
        onRefresh={handleRefresh}
        runCount={teamRuns.length}
        setActiveView={setActiveView}
      />

      {activeView === "blueprints" ? (
        <TeamBlueprintsPanel />
      ) : activeView === "workflows" ? (
        <TeamWorkflowsPanel />
      ) : activeView === "plans" ? (
        <TeamPlansPanel onCreateRunFromPlan={openRunFromPlan} />
      ) : activeView === "profiles" ? (
        <TeamProfilesPanel />
      ) : (
        <RuntimeTeamRunsView
          capabilities={teamRunCapabilities}
          error={teamRunsError}
          isLoading={isTeamRunsLoading}
          onRetry={() => void refreshTeamRuns()}
          onRunUpdated={handleRunUpdated}
          runs={teamRuns}
          sourceSessionId={sourceSessionId}
        />
      )}
    </section>
  );
}
