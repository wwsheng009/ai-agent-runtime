// Phase 3-3：把并列视图收敛成「定义能力 → 生成计划 → 创建并运行」三段主线。
// 旧版团队视图与批量派单已删除，主线只剩定义、计划、运行。
import { useTranslation } from "react-i18next";

import { cn } from "@/lib/utils";

import { type RuntimeTeamsView } from "./types";

type StageDefinition = {
  key: "define" | "plan" | "run";
  views: RuntimeTeamsView[];
  defaultView: RuntimeTeamsView;
  labelKey: string;
  hintKey: string;
  nextView: RuntimeTeamsView | null;
};

const stageDefinitions: StageDefinition[] = [
  {
    key: "define",
    views: ["profiles", "workflows", "blueprints"],
    defaultView: "blueprints",
    labelKey: "panels.teamsPanels.summary.stages.define",
    hintKey: "panels.teamsPanels.summary.stages.defineHint",
    nextView: "plans",
  },
  {
    key: "plan",
    views: ["plans"],
    defaultView: "plans",
    labelKey: "panels.teamsPanels.summary.stages.plan",
    hintKey: "panels.teamsPanels.summary.stages.planHint",
    nextView: "runs",
  },
  {
    key: "run",
    views: ["runs"],
    defaultView: "runs",
    labelKey: "panels.teamsPanels.summary.stages.run",
    hintKey: "panels.teamsPanels.summary.stages.runHint",
    nextView: null,
  },
];

const viewLabelKeys: Record<RuntimeTeamsView, string> = {
  runs: "panels.teamsPanels.summary.runsTab",
  profiles: "panels.teamsPanels.summary.profilesTab",
  plans: "panels.teamsPanels.summary.plansTab",
  workflows: "panels.teamsPanels.summary.workflowsTab",
  blueprints: "panels.teamsPanels.summary.blueprintsTab",
};

function findStage(view: RuntimeTeamsView) {
  return stageDefinitions.find((stage) => stage.views.includes(view)) ?? null;
}

type TeamStageNavProps = {
  activeView: RuntimeTeamsView;
  setActiveView: (view: RuntimeTeamsView) => void;
};

export function TeamStageNav({ activeView, setActiveView }: TeamStageNavProps) {
  const { t } = useTranslation("workspace");
  // 视图/阶段标签来自运行时数据表，键名无法在编译期收窄，这里放宽 t 的签名。
  const tLoose = t as unknown as (
    key: string,
    values?: Record<string, unknown>,
  ) => string;
  const activeStage = findStage(activeView);

  return (
    <div
      className="flex flex-col gap-2"
      role="group"
      aria-label={tLoose("panels.teamsPanels.summary.navigationLabel")}
    >
      <div className="flex flex-wrap items-stretch gap-2">
        {stageDefinitions.map((stage, index) => {
          const isActive = activeStage?.key === stage.key;
          const isDone =
            activeStage !== null &&
            stageDefinitions.findIndex((item) => item.key === activeStage.key) > index;
          return (
            <button
              key={stage.key}
              type="button"
              aria-pressed={isActive}
              onClick={() => setActiveView(stage.defaultView)}
              className={cn(
                "group flex min-w-[9.5rem] flex-1 flex-col gap-0.5 rounded-control border px-3 py-2 text-left transition",
                isActive
                  ? "border-accent-primary-border bg-accent-primary-soft text-foreground"
                  : isDone
                    ? "border-accent-teal/25 bg-surface-soft text-foreground/90 hover:border-accent-teal/40"
                    : "border-border bg-surface-soft text-muted-foreground hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground",
              )}
            >
              <span className="text-base font-medium tracking-[0.02em]">
                {tLoose(stage.labelKey)}
              </span>
              <span className="text-xs leading-5 text-muted-foreground">
                {tLoose(stage.hintKey)}
              </span>
            </button>
          );
        })}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        {(activeStage?.views ?? []).map((view) => {
          const isActive = activeView === view;
          return (
            <button
              key={view}
              type="button"
              aria-pressed={isActive}
              onClick={() => setActiveView(view)}
              className={cn(
                "rounded-control border px-2.5 py-1 text-sm transition",
                isActive
                  ? "border-accent-secondary-border bg-accent-secondary-soft text-accent-secondary"
                  : "border-border bg-surface-soft text-muted-foreground hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground",
              )}
            >
              {tLoose(viewLabelKeys[view])}
            </button>
          );
        })}

        {activeStage?.nextView ? (
          <button
            type="button"
            onClick={() => setActiveView(activeStage.nextView as RuntimeTeamsView)}
            className="ml-auto rounded-control border border-accent-teal/30 bg-accent-teal/10 px-2.5 py-1 text-sm text-accent-teal transition hover:bg-accent-teal/16"
          >
            {tLoose("panels.teamsPanels.summary.stages.nextStep", {
              label: tLoose(viewLabelKeys[activeStage.nextView]),
            })}
          </button>
        ) : null}

      </div>
    </div>
  );
}
