import { XIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { cn } from "@/lib/utils";

// 表单域弹层外壳：Team 侧所有「写操作表单」（Blueprint / Profile / Workflow /
// Studio）统一走这里，页面本身只保留只读概览与入口按钮。
// 刻意不使用 createPortal：保持弹层仍在父级 DOM 内，便于既有测试与容器查询。

const sizeClassNames = {
  narrow: "max-w-xl",
  default: "max-w-3xl",
  wide: "max-w-5xl",
  full: "max-w-7xl",
} as const;

export type TeamFormDialogSize = keyof typeof sizeClassNames;

type TeamFormDialogProps = {
  /** 无障碍名称：标题存在时指向标题元素，否则直接作为 aria-label。 */
  label: string;
  titleId?: string;
  /** 传入标题则渲染标准头部；省略时由子内容自带头部，这里只保留关闭按钮。 */
  title?: string;
  eyebrow?: string;
  hint?: string;
  size?: TeamFormDialogSize;
  footer?: ReactNode;
  onClose: () => void;
  children: ReactNode;
};

export function TeamFormDialog({
  label,
  titleId,
  title,
  eyebrow,
  hint,
  size = "default",
  footer,
  onClose,
  children,
}: TeamFormDialogProps) {
  const { t } = useTranslation("workspace");
  useDialogLifecycle(true, onClose);
  const closeLabel = String(t("panels.teamsPanels.formDialog.close"));

  return (
    <DialogOverlay className="z-[120]" onDismiss={onClose}>
      <DialogPanel
        aria-label={title ? undefined : label}
        aria-labelledby={title ? titleId : undefined}
        aria-modal="true"
        className={cn("max-h-[calc(100vh-2rem)]", sizeClassNames[size])}
        elevation="lg"
        role="dialog"
      >
        {title ? (
          <div className="flex items-start justify-between gap-3 border-b border-border px-4 py-3">
            <div className="min-w-0">
              {eyebrow ? (
                <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
                  {eyebrow}
                </div>
              ) : null}
              <h2
                className="mt-1 text-base font-semibold text-foreground"
                id={titleId}
              >
                {title}
              </h2>
              {hint ? (
                <p className="mt-1 max-w-2xl text-xs leading-5 text-muted-foreground">
                  {hint}
                </p>
              ) : null}
            </div>
            <CloseButton label={closeLabel} onClose={onClose} />
          </div>
        ) : (
          <div className="flex justify-end px-3 pt-2">
            <CloseButton label={closeLabel} onClose={onClose} />
          </div>
        )}

        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3">{children}</div>

        {footer ? (
          <div className="border-t border-border px-4 py-3">{footer}</div>
        ) : null}
      </DialogPanel>
    </DialogOverlay>
  );
}

function CloseButton({
  label,
  onClose,
}: {
  label: string;
  onClose: () => void;
}) {
  return (
    <button
      aria-label={label}
      className="min-h-11 min-w-11 shrink-0 rounded-control border border-border text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
      type="button"
      onClick={onClose}
    >
      <XIcon aria-hidden="true" className="mx-auto" size={16} />
    </button>
  );
}
