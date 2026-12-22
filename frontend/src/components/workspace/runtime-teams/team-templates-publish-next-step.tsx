// 模板发布成功后的状态提示。计划已直接落入 Run，不再有独立的 Plan 编译步骤。
import { useTranslation } from "react-i18next";

export function TeamTemplatesPublishNextStep({
  version,
}: {
  version: number;
}) {
  const { t } = useTranslation("workspace");

  return (
    <div
      className="rounded-card border border-accent-teal/30 bg-accent-teal/8 px-3 py-2.5 text-xs leading-5 text-muted-foreground"
      role="status"
    >
      <div className="app-text-10 uppercase tracking-[0.16em]">
        {t("panels.teamsPanels.templates.publishNextEyebrow")}
      </div>
      <p className="mt-1 font-medium text-foreground">
        {t("panels.teamsPanels.templates.publishNextTitle", { version })}
      </p>
      <p className="mt-1">{t("panels.teamsPanels.templates.publishNextHint")}</p>
    </div>
  );
}
