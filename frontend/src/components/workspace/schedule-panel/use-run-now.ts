// 「立即执行」（run now）的提交回调与结果提示。
//
// 单独成 hook 的理由：
//  1. panel.tsx 有 500 非空行的硬约束（P0-2），即时执行属于可独立拆出的关注点；
//  2. 错误码 → 文案必须是**显式白名单**：i18n 的 missing-key handler 在键缺失
//     时会原样返回 key 文本（且忽略 defaultValue），历史上曾把
//     `panels.schedule.runNowErrorCode.request_failed` 直接显示给用户。

import { useCallback } from "react";
import { useTranslation } from "react-i18next";

import type { ScheduleTasksController } from "@/hooks/workspace/use-schedule-tasks";
import type { RuntimeScheduleTask } from "@/types/runtime";

/** 后端「立即执行」确实会返回、且已经翻译好的稳定错误码。 */
const runNowErrorKeys: Record<string, string> = {
  schedule_invalid_state: "panels.schedule.runNowErrorCode.schedule_invalid_state",
  headless_executor_unavailable:
    "panels.schedule.runNowErrorCode.headless_executor_unavailable",
  schedule_not_found: "panels.schedule.runNowErrorCode.schedule_not_found",
  session_required: "panels.schedule.runNowErrorCode.session_required",
};

export type RunNowHookInput = {
  runNowTask: ScheduleTasksController["runNowTask"];
  /** 面板已有的「错误码 → 通用文案」兜底（未知码时使用）。 */
  outcomeMessage: (outcome: { code?: string; message: string }) => string;
  setNotice: (notice: string | null) => void;
};

/**
 * 生成任务行「立即执行」按钮的回调。
 *
 * 成功提示必须说明「已受理」，而不是「已执行完成」：执行在后台异步进行，
 * 结果落在运行日志；也不能暗示排期被推进（下次运行时间不变）。
 */
export function useRunNow({
  runNowTask,
  outcomeMessage,
  setNotice,
}: RunNowHookInput) {
  const { t } = useTranslation("workspace");
  return useCallback(
    async (task: RuntimeScheduleTask) => {
      const outcome = await runNowTask(task.id);
      if (outcome.ok) {
        setNotice(t("panels.schedule.runNowStarted"));
        return;
      }
      // 已知码 → 已翻译文案；未知码（例如网络层 request_failed）→ 通用兜底。
      const key = outcome.code ? runNowErrorKeys[outcome.code] : undefined;
      const message = key
        ? (t(key as never) as string)
        : outcomeMessage(outcome);
      setNotice(t("panels.schedule.runNowFailed", { message }));
    },
    [outcomeMessage, runNowTask, setNotice, t],
  );
}