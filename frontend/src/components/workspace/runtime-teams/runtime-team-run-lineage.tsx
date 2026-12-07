// UX 改造 P0-2/P1：Run 详情页的来源面包屑。
// 现状是全仓只有一处真实跨面板跳转，用户在 Run 详情里看不到「这个运行来自哪个
// 模板/哪个计划」，也无法回退到上游去改。这里用一行面包屑把
// 模板 → 计划 → 运行 的血缘关系显示出来，并允许点击回到上游视图。
import { ChevronRightIcon } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useSearchParams } from "react-router-dom";

import type { RuntimeTeamRun } from "@/lib/runtime-api";
import { truncateIdentifier } from "./runtime-team-run-format";

type LineageCrumb = {
  id: string;
  label: string;
  /** 目标视图；缺省表示当前节点（不可点）。 */
  view?: "plans" | "blueprints";
};

export function RuntimeTeamRunLineage({ run }: { run: RuntimeTeamRun }) {
  const { t } = useTranslation("workspace");
  const [, setSearchParams] = useSearchParams();

  const crumbs: LineageCrumb[] = [];
  // 真实的 Run DTO 只保证 definition_id / definition_version（模板来源），
  // blueprint_* 只在 Plan 编译出来的 Run 上才有。这里按优先级兜底，
  // 否则绝大多数 Run 都拿不到上游链接，面包屑等于不存在。
  const blueprintId = run.blueprint_definition_id ?? run.definition_id;
  const blueprintVersion = run.blueprint_version ?? run.definition_version;
  if (blueprintId) {
    crumbs.push({
      id: `blueprint:${blueprintId}`,
      label: t("panels.teamsPanels.runs.lineageBlueprint", {
        id: truncateIdentifier(blueprintId, 16),
        version:
          blueprintVersion !== undefined ? String(blueprintVersion) : "—",
      }),
      view: "blueprints",
    });
  }
  if (run.plan_id) {
    crumbs.push({
      id: `plan:${run.plan_id}`,
      label: t("panels.teamsPanels.runs.lineagePlan", {
        id: truncateIdentifier(run.plan_id, 16),
        revision:
          run.plan_revision !== undefined ? String(run.plan_revision) : "—",
      }),
      view: "plans",
    });
  }
  crumbs.push({
    id: `run:${run.id}`,
    label: t("panels.teamsPanels.runs.lineageRun", {
      id: truncateIdentifier(run.id, 16),
    }),
  });

  if (crumbs.length <= 1) {
    return null;
  }

  const openView = (view: LineageCrumb["view"]) => {
    if (!view) {
      return;
    }
    setSearchParams((current) => {
      const next = new URLSearchParams(current);
      next.set("team_view", view);
      next.delete("team_run_id");
      return next;
    });
  };

  return (
    <nav
      aria-label={t("panels.teamsPanels.runs.lineageLabel")}
      className="mb-2 flex flex-wrap items-center gap-1 text-[11px] leading-5 text-muted-foreground"
    >
      {crumbs.map((crumb, index) => {
        const isLast = index === crumbs.length - 1;
        return (
          <span className="flex min-w-0 items-center gap-1" key={crumb.id}>
            {index > 0 ? (
              <ChevronRightIcon
                aria-hidden="true"
                className="shrink-0 opacity-60"
                size={11}
              />
            ) : null}
            {crumb.view && !isLast ? (
              <button
                className="max-w-[18rem] truncate rounded-control px-1 underline-offset-2 hover:text-foreground hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                type="button"
                onClick={() => openView(crumb.view)}
              >
                {crumb.label}
              </button>
            ) : (
              <span
                aria-current={isLast ? "page" : undefined}
                className={
                  isLast
                    ? "max-w-[18rem] truncate font-medium text-foreground"
                    : "max-w-[18rem] truncate"
                }
              >
                {crumb.label}
              </span>
            )}
          </span>
        );
      })}
    </nav>
  );
}
