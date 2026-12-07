// 运行状态/阶段的本地化映射：服务端返回的是 done/failed/terminal 这类枚举，
// 直接渲染会让中文界面里混着英文大写词，用户难以快速判断结果。
import { useCallback } from "react";
import { useTranslation } from "react-i18next";

const KNOWN_STATUS = new Set([
  "draft",
  "active",
  "done",
  "failed",
  "canceled",
  "cancelled",
  "terminal",
]);

const KNOWN_PHASE = new Set([
  "pending",
  "planning",
  "executing",
  "running",
  "terminal",
]);

const KNOWN_SUMMARY = new Set([
  "pending",
  "ready",
  "failed",
  "not_applicable",
]);

export function useRuntimeTeamStatusLabels() {
  const { t } = useTranslation("workspace");

  const labelStatus = useCallback(
    (raw: string) => {
      const key = raw.trim().toLowerCase();
      if (!key) {
        return t("panels.teamsPanels.details.statusUnknown");
      }
      if (KNOWN_STATUS.has(key)) {
        return t(`panels.teamsPanels.runs.statusLabels.${key}` as never);
      }
      return raw;
    },
    [t],
  );

  const labelPhase = useCallback(
    (raw: string) => {
      const key = raw.trim().toLowerCase();
      if (!key) {
        return "";
      }
      if (KNOWN_PHASE.has(key)) {
        return t(`panels.teamsPanels.runs.phaseLabels.${key}` as never);
      }
      return raw;
    },
    [t],
  );

  const labelSummary = useCallback(
    (raw: string) => {
      const key = raw.trim().toLowerCase();
      if (!key) {
        return t("panels.teamsPanels.runs.summaryStates.unknown");
      }
      if (KNOWN_SUMMARY.has(key)) {
        return t(`panels.teamsPanels.runs.summaryStates.${key}` as never);
      }
      return raw;
    },
    [t],
  );

  return { labelStatus, labelPhase, labelSummary };
}
