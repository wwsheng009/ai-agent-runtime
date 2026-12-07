// UX 改造 4.5 导流点 #3：模板发布成功后的「下一步」。
// 现状：发布成功后只显示一句「已发布为版本 N」，用户不知道下一步该做什么，
// 而模板 → 执行计划 → 运行 的链条在 UI 上是断的。这里在发布成功后直接给出
// 「用它编译执行计划」的动作，并把编译结果落到执行计划视图。
import { ArrowRightIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useSearchParams } from "react-router-dom";

import { notifyRuntimeTeamPlansChanged } from "@/lib/runtime-team-plans-sync";

import { TeamPlanCompileDialog } from "./team-plan-compile-dialog";

export function TeamBlueprintsPublishNextStep({
  definitionId,
  version,
}: {
  definitionId: string;
  version: number;
}) {
  const { t } = useTranslation("workspace");
  const [, setSearchParams] = useSearchParams();
  const [isDialogOpen, setIsDialogOpen] = useState(false);
  const [compiledPlanId, setCompiledPlanId] = useState<string | null>(null);

  const handleCompiled = (planId: string) => {
    setCompiledPlanId(planId);
    setIsDialogOpen(false);
    // 计划面板常驻挂载，切视图不会重新拉取目录，这里主动通知它刷新。
    notifyRuntimeTeamPlansChanged();
    setSearchParams(
      (current) => {
        const next = new URLSearchParams(current);
        next.set("team_view", "plans");
        next.delete("team_run_id");
        return next;
      },
      { replace: true },
    );
  };

  return (
    <div
      className="rounded-card border border-accent-teal/30 bg-accent-teal/8 px-3 py-2.5 text-xs leading-5 text-muted-foreground"
      role="status"
    >
      <div className="app-text-10 uppercase tracking-[0.16em]">
        {t("panels.teamsPanels.blueprints.publishNextEyebrow")}
      </div>
      <p className="mt-1 font-medium text-foreground">
        {t("panels.teamsPanels.blueprints.publishNextTitle", { version })}
      </p>
      <p className="mt-1">{t("panels.teamsPanels.blueprints.publishNextHint")}</p>
      {compiledPlanId ? (
        <p className="mt-1.5 text-accent-teal">
          {t("panels.teamsPanels.blueprints.publishNextCompiled", {
            plan: compiledPlanId,
          })}
        </p>
      ) : null}
      <button
        className="mt-2 inline-flex min-h-11 items-center gap-1.5 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-2.5 py-1.5 text-xs font-medium text-foreground transition hover:bg-accent-teal/20"
        type="button"
        onClick={() => setIsDialogOpen(true)}
      >
        <ArrowRightIcon aria-hidden="true" size={13} />
        {t("panels.teamsPanels.blueprints.publishNextAction")}
      </button>
      {isDialogOpen ? (
        <TeamPlanCompileDialog
          initialDefinitionId={definitionId}
          initialVersion={version}
          onClose={() => setIsDialogOpen(false)}
          onCompiled={handleCompiled}
        />
      ) : null}
    </div>
  );
}
