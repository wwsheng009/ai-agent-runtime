// P2-3 / P2-5：发送按钮文案与禁用原因的纯结算。
//
// - 不再把内部模型概念「回合」暴露给用户；
// - disabled 时必须说明原因（空输入 / 附件未完成），避免灰按钮没有解释；
// - 响应中按钮切换为「停止响应」，不再附带提交快捷键提示。

import type { TFunction } from "i18next";

export type ComposerSubmitCopyInput = {
  hasSession: boolean;
  isNewThread: boolean;
  isResponding: boolean;
  draftEmpty: boolean;
  unsettledAttachmentCount: number;
  uploadingAttachmentCount: number;
  missingDirectory?: boolean;
  blockedReason?: "uncertain" | "creationUnknown" | "reselectImages";
};

type Translate = TFunction<"workspace">;

function disabledHint(input: ComposerSubmitCopyInput, t: Translate): string | null {
  // 恢复快照和失效目录只拦发送，不拦正在执行的回合停止。
  if (input.isResponding) return null;
  if (input.blockedReason) return t(`panels.messages.control.${input.blockedReason}`);
  if (input.missingDirectory) return t("composer.menu.workspaceMissing");
  const failedCount = input.unsettledAttachmentCount - input.uploadingAttachmentCount;
  if (failedCount > 0) {
    return t("composer.attachments.blockedUnsettled", { count: failedCount });
  }
  if (input.unsettledAttachmentCount > 0) return t("composer.submit.disabledAttachments");
  return input.draftEmpty ? t("composer.submit.disabledEmpty") : null;
}

export function resolveComposerSubmitCopy(
  input: ComposerSubmitCopyInput,
  t: Translate,
) {
  const label = input.isResponding
    ? t("composer.submit.stopResponse")
    : input.isNewThread
      ? t("composer.submit.startNewThread")
      : input.hasSession
        ? t("composer.submit.sendTurn")
        : t("composer.submit.startThread");

  const blockedHint = disabledHint(input, t);
  if (input.isResponding) return { label, title: label, blockedHint };
  if (blockedHint && (input.blockedReason || input.missingDirectory)) {
    return { label, title: blockedHint, blockedHint };
  }
  const title = `${label}${blockedHint ? ` · ${blockedHint}` : ""} (${t("composer.shortcuts")})`;
  return { label, title, blockedHint };
}
