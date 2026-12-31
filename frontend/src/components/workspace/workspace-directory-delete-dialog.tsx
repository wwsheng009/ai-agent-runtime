import { LoaderCircleIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useDialogFocus } from "@/hooks/workspace/use-dialog-focus";

type WorkspaceDirectoryDeleteDialogProps = {
  directory: {
    id: string;
    label: string;
    fullPath: string;
  } | null;
  onClose: () => void;
  /** Registry-only removal; bound sessions and server files are untouched. */
  onConfirm: (directoryId: string) => Promise<unknown>;
  open: boolean;
  sessionCount: number;
};

export function WorkspaceDirectoryDeleteDialog({
  directory,
  onClose,
  onConfirm,
  open,
  sessionCount,
}: WorkspaceDirectoryDeleteDialogProps) {
  const { t } = useTranslation("workspace");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  function cancel() {
    if (submitting) return;
    setError(null);
    onClose();
  }

  useDialogLifecycle(open, cancel);
  const panelRef = useDialogFocus(open);

  if (!open || !directory || typeof document === "undefined") {
    return null;
  }

  async function handleConfirm() {
    if (!directory || submitting) {
      return;
    }
    setSubmitting(true);
    setError(null);
    try {
      await onConfirm(directory.id);
      onClose();
    } catch (confirmError) {
      setError(
        confirmError instanceof Error
          ? confirmError.message
          : String(confirmError),
      );
    } finally {
      setSubmitting(false);
    }
  }

  return createPortal(
    <div
      className="fixed inset-0 z-[121] flex items-center justify-center bg-dialog-backdrop px-3 py-4 backdrop-blur-sm"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) {
          event.preventDefault();
          cancel();
        }
      }}
    >
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label={t("sidebar.directories.deleteTitle")}
        className="max-h-full w-full max-w-md overflow-y-auto rounded-panel border border-border [background:var(--dialog-bg)] shadow-[0_12px_36px_rgba(0,0,0,0.22)]"
      >
        <div className="px-4 py-4">
          <h2 className="text-lg font-semibold tracking-[-0.03em] text-foreground">
            {t("sidebar.directories.deleteTitle")}
          </h2>
          <p className="mt-2 text-sm font-medium text-foreground">
            {directory.label}
          </p>
          <p className="truncate text-xs leading-5 text-muted-foreground" title={directory.fullPath}>
            {directory.fullPath}
          </p>
          <p className="mt-3 rounded-field border border-border bg-surface-softer px-3 py-2 text-sm leading-6 text-muted-foreground">
            {t("sidebar.directories.deleteConfirm", { count: sessionCount })}
          </p>
          <p className="mt-2 inline-flex items-center gap-1.5 text-xs leading-5 text-muted-foreground">
            <TriangleAlertIcon size={13} className="text-accent-gold" />
            {t("sidebar.directories.deleteHint")}
          </p>

          {error ? (
            <div className="mt-3 rounded-field border border-accent-orange/24 bg-accent-orange/10 px-3 py-2 text-sm leading-6 text-accent-orange">
              {error}
            </div>
          ) : null}

          <div className="mt-4 flex items-center justify-end gap-2">
            <Button
              data-dialog-close
              variant="ghost"
              size="sm"
              onClick={cancel}
              disabled={submitting}
            >
              {t("sidebar.directories.cancel")}
            </Button>
            <Button
              variant="destructive"
              size="sm"
              onClick={handleConfirm}
              disabled={submitting}
            >
              {submitting ? (
                <LoaderCircleIcon size={14} className="animate-spin" />
              ) : null}
              {t("sidebar.directories.deleteConfirmButton")}
            </Button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}
