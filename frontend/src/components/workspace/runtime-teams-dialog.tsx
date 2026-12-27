import { XIcon } from "lucide-react";
import { lazy, Suspense, useId } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useDialogFocus } from "@/hooks/workspace/use-dialog-focus";

const RuntimeTeams = lazy(() =>
  import("@/components/workspace/runtime-teams").then((module) => ({
    default: module.RuntimeTeams,
  })),
);

type RuntimeTeamsDialogProps = {
  error: string | null;
  isLoading: boolean;
  isRefreshing?: boolean;
  onClose: () => void;
  onRefresh?: () => void;
  open: boolean;
  sourceSessionId?: string;
};

export function RuntimeTeamsDialog({
  error,
  isLoading,
  isRefreshing,
  onClose,
  onRefresh,
  open,
  sourceSessionId,
}: RuntimeTeamsDialogProps) {
  const { t } = useTranslation("workspace");
  const titleId = useId();

  // 复用统一弹层生命周期：滚动锁 + 只在最上层响应 Esc。
  // 之前这里内联了一份无条件 onClose 的 Esc 监听，会导致
  // 在“团队详情 → 编辑 Team Template”双层弹层里一次 Esc 把整叠都关掉。
  useDialogLifecycle(open, onClose);
  const panelRef = useDialogFocus(open);

  if (!open) {
    return null;
  }

  if (typeof document === "undefined") {
    return null;
  }

  return createPortal(
    <div
      className="fixed inset-0 z-[120] flex items-center justify-center bg-dialog-backdrop px-3 py-4 backdrop-blur-sm"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) {
          onClose();
        }
      }}
    >
      <div
        ref={panelRef}
        aria-labelledby={titleId}
        aria-modal="true"
        className="flex max-h-[calc(100vh-1.5rem)] w-full max-w-7xl flex-col overflow-hidden rounded-panel border border-border [background:var(--dialog-bg)] shadow-[0_12px_36px_rgba(0,0,0,0.22)]"
        role="dialog"
        tabIndex={-1}
      >
        <div className="flex items-start justify-between gap-3 border-b border-border px-3.5 py-3 sm:px-4">
          <div>
            <div className="app-text-11 uppercase tracking-[0.16em] text-accent-secondary">
              {t("panels.teamsDispatch.dialog.eyebrow")}
            </div>
            <h2
              className="mt-1 text-lg font-semibold tracking-[-0.03em] text-foreground"
              id={titleId}
            >
              {t("panels.teamsDispatch.dialog.title")}
            </h2>
          </div>
          <Button
            variant="ghost"
            size="icon"
            data-dialog-close
            onClick={onClose}
            aria-label={t("panels.teamsDispatch.dialog.closeAriaLabel")}
          >
            <XIcon aria-hidden="true" size={16} />
          </Button>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-3.5 py-3.5 sm:px-4">
          <Suspense fallback={<RuntimeTeamsDialogContentFallback />}>
            <RuntimeTeams
              className="mt-0"
              error={error}
              isLoading={isLoading}
              isRefreshing={isRefreshing}
              onRefresh={onRefresh}
              showHeader={false}
              sourceSessionId={sourceSessionId}
            />
          </Suspense>
        </div>
      </div>
    </div>,
    document.body,
  );
}

function RuntimeTeamsDialogContentFallback() {
  const { t } = useTranslation("workspace");

  return (
    <div className="rounded-panel border border-border bg-surface-softer px-3.5 py-2.5 text-sm text-muted-foreground">
      {t("panels.teamsDispatch.dialog.loading")}
    </div>
  );
}
