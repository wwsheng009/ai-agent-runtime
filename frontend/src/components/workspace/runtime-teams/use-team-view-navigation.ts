// 团队面板的视图导航（UX 改造 Phase 2）：把每个面板「下一站去哪」的跳转集中到一处，
// 避免导流逻辑散落在各面板内部、也避免 runtime-teams.tsx 继续膨胀。
import { useCallback } from "react";
import { useSearchParams } from "react-router-dom";

import type { RuntimeTeamsView } from "./types";

export type TeamViewNavigation = {
  /** 切换团队子视图，保留其它查询参数。 */
  setActiveView: (view: RuntimeTeamsView) => void;
  openCreatedRun: (id: string) => void;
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

  // Web drafts have no chat origin. Change the list scope and selection in
  // the same navigation so refresh/back never loses the new draft.
  function openCreatedRun(id: string) {
    setSearchParams((current) => {
      const next = new URLSearchParams(current);
      next.set("team_view", "runs");
      next.set("team_scope", "workspace");
      next.set("team_run_id", id);
      return next;
    });
  }

  return { setActiveView, openCreatedRun };
}
