import { XIcon } from "lucide-react";
import { type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useDialogFocus } from "@/hooks/workspace/use-dialog-focus";
import { cn } from "@/lib/utils";

type ConfigDomainDialogProps = {
  /** 内容区附加类（如 p-0：调用方自管全宽 sticky 头部的内衬）。 */
  bodyClassName?: string;
  children: ReactNode;
  description?: string;
  footer?: ReactNode;
  onClose: () => void;
  open: boolean;
  title: string;
  widthClassName?: string;
};

export function ConfigDomainDialog({
  bodyClassName,
  children,
  description,
  footer,
  onClose,
  open,
  title,
  widthClassName = "max-w-5xl",
}: ConfigDomainDialogProps) {
  const { t } = useTranslation("runtimeConfig");
  useDialogLifecycle(open, onClose);
  const panelRef = useDialogFocus(open);

  if (!open || typeof document === "undefined") {
    return null;
  }

  return createPortal(
    <DialogOverlay className="z-[140]" onDismiss={onClose}>
      <DialogPanel
        aria-label={title}
        aria-modal="true"
        className={widthClassName}
        elevation="lg"
        ref={panelRef}
        role="dialog"
      >
        <div className="flex items-start justify-between gap-4 border-b border-border px-3 py-3 sm:px-4">
          <div>
            <div className="app-text-11 uppercase tracking-[0.14em] text-accent-secondary">
              {t("editor.configDialog.eyebrow")}
            </div>
            <h2 className="mt-1 text-base font-semibold tracking-[-0.02em] text-foreground">
              {title}
            </h2>
            {description ? (
              <p className="mt-1 max-w-3xl text-sm leading-6 text-muted-foreground">
                {description}
              </p>
            ) : null}
          </div>
          <Button
            data-dialog-close
            variant="ghost"
            size="icon"
            onClick={onClose}
            aria-label={t("editor.configDialog.close", { title })}
          >
            <XIcon size={16} />
          </Button>
        </div>

        <div
          className={cn(
            "min-h-0 flex-1 overflow-y-auto px-3 py-3 sm:px-4",
            bodyClassName,
          )}
        >
          {children}
        </div>

        {footer ? (
          <div className="border-t border-border px-3 py-3 sm:px-4">{footer}</div>
        ) : null}
      </DialogPanel>
    </DialogOverlay>,
    document.body,
  );
}
