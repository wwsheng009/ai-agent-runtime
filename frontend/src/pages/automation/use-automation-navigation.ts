import { useCallback, useMemo } from "react";
import { useSearchParams } from "react-router-dom";

import type { RuntimeScheduleTask } from "@/types/runtime";

import { AUTOMATION_RUNS_ALL_TASKS } from "./runs-panel";
import type { AutomationView } from "./types";

export type AutomationLocation = {
  search: string;
  replaceSearch: (search: string) => void;
};

export function useAutomationNavigation(tasks: RuntimeScheduleTask[], location?: AutomationLocation) {
  const [routeParams, setSearchParams] = useSearchParams();
  const search = location?.search;
  const searchParams = useMemo(
    () => search === undefined ? routeParams : new URLSearchParams(search),
    [routeParams, search],
  );
  const requestedView = searchParams.get("view");
  const view: AutomationView =
    requestedView === "runs" || requestedView === "templates"
      ? requestedView
      : "list";
  const requestedTaskId =
    view === "runs" ? searchParams.get("runsTaskId")?.trim() : undefined;

  // 首次加载时目录为空。只把已匹配的任务传给运行面板，避免它回写“全部任务”覆盖深链。
  const runsTaskId =
    requestedTaskId && tasks.some((task) => task.id === requestedTaskId)
      ? requestedTaskId
      : AUTOMATION_RUNS_ALL_TASKS;

  const openView = useCallback(
    (nextView: AutomationView, taskId = AUTOMATION_RUNS_ALL_TASKS) => {
      const next = new URLSearchParams(searchParams);
      if (nextView === "list") next.delete("view");
      else next.set("view", nextView);

      if (nextView === "runs" && taskId !== AUTOMATION_RUNS_ALL_TASKS) {
        next.set("runsTaskId", taskId);
      } else {
        next.delete("runsTaskId");
      }

      if (next.toString() !== searchParams.toString()) {
        if (location) return location.replaceSearch(next.toString());
        setSearchParams(next, {
          replace: nextView === view && taskId === runsTaskId,
        });
      }
    },
    [location, runsTaskId, searchParams, setSearchParams, view],
  );

  const selectRunsTask = useCallback(
    (taskId: string) => openView("runs", taskId),
    [openView],
  );

  return { view, runsTaskId, openView, selectRunsTask };
}
