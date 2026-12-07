// 团队面板的视图导航（UX 改造 Phase 2）：把每个面板「下一站去哪」的跳转集中到一处，
// 避免导流逻辑散落在各面板内部、也避免 runtime-teams.tsx 继续膨胀。
import { useCallback } from "react";
import { useSearchParams } from "react-router-dom";

import type { RuntimeTeamsView } from "./types";

export type TeamViewNavigation = {
  /** 切换团队子视图，保留其它查询参数。 */
  setActiveView: (view: RuntimeTeamsView) => void;
  /** 执行计划 → 新建运行：运行视图会自动展开建团队面板并预绑定该计划。 */
  openRunFromPlan: (planId: string, revision: number | null) => void;
  /** 清掉「从计划新建运行」的预绑定参数。 */
  clearPlanLink: () => void;
};

export function useTeamViewNavigation(): TeamViewNavigation {
  const [, setSearchParams] = useSearchParams();

  const setActiveView = useCallback(
    (view: RuntimeTeamsView) => {
      setSearchParams((current) => {
        const next = new URLSearchParams(current);
        next.set("team_view", view);
        return next;
      });
    },
    [setSearchParams],
  );

  const openRunFromPlan = useCallback(
    (planId: string, revision: number | null) => {
      const wanted = planId.trim();
      if (!wanted) {
        return;
      }
      setSearchParams((current) => {
        const next = new URLSearchParams(current);
        next.set("team_view", "runs");
        next.set("team_plan_id", wanted);
        if (revision && revision > 0) {
          next.set("team_plan_revision", String(revision));
        } else {
          next.delete("team_plan_revision");
        }
        // 从计划跳过来时不该同时激活某个旧运行，否则用户会以为已经跑过。
        next.delete("team_run_id");
        return next;
      });
    },
    [setSearchParams],
  );

  const clearPlanLink = useCallback(() => {
    setSearchParams(
      (current) => {
        const next = new URLSearchParams(current);
        next.delete("team_plan_id");
        next.delete("team_plan_revision");
        return next;
      },
      { replace: true },
    );
  }, [setSearchParams]);

  return { setActiveView, openRunFromPlan, clearPlanLink };
}
