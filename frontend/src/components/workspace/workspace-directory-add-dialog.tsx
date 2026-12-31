import { LoaderCircleIcon } from "lucide-react";
import { useState, type FormEvent } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useDialogFocus } from "@/hooks/workspace/use-dialog-focus";

type WorkspaceDirectoryAddDialogProps = {
  onClose: () => void;
  /** Backend addDirectory; failures surface as an inline form error. */
  onAdd: (path: string, name?: string) => Promise<unknown>;
  open: boolean;
};

export function WorkspaceDirectoryAddDialog({
  onClose,
  onAdd,
  open,
}: WorkspaceDirectoryAddDialogProps) {
  const { t } = useTranslation("workspace");
  const [path, setPath] = useState("");
  const [name, setName] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  function cancel() {
    if (submitting) return;
    setError(null);
    onClose();
  }

  useDialogLifecycle(open, cancel);
  const panelRef = useDialogFocus(open);

  if (!open || typeof document === "undefined") {
    return null;
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const trimmedPath = path.trim();
    if (!trimmedPath || submitting) {
      return;
    }

    setSubmitting(true);
    setError(null);
    try {
      await onAdd(trimmedPath, name.trim() || undefined);
      setPath("");
      setName("");
      onClose();
    } catch (submitError) {
      setError(
        submitError instanceof Error
          ? submitError.message
          : String(submitError),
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
        aria-label={t("sidebar.directories.addTitle")}
        className="max-h-full w-full max-w-md overflow-y-auto rounded-panel border border-border [background:var(--dialog-bg)] shadow-[0_12px_36px_rgba(0,0,0,0.22)]"
      >
        <form onSubmit={handleSubmit} className="px-4 py-4">
          <h2 className="text-lg font-semibold tracking-[-0.03em] text-foreground">
            {t("sidebar.directories.addTitle")}
          </h2>

          <label className="mt-4 block">
            <span className="app-text-11 uppercase tracking-[0.14em] text-muted-foreground">
              {t("sidebar.directories.pathLabel")}
            </span>
            <Input
              data-dialog-initial-focus
              required
              value={path}
              onChange={(event) => setPath(event.target.value)}
              placeholder={t("sidebar.directories.pathPlaceholder")}
              spellCheck={false}
              className="mt-1.5"
            />
          </label>

          <label className="mt-3 block">
            <span className="app-text-11 uppercase tracking-[0.14em] text-muted-foreground">
              {t("sidebar.directories.nameLabel")}
            </span>
            <Input
              value={name}
              onChange={(event) => setName(event.target.value)}
              placeholder={t("sidebar.directories.namePlaceholder")}
              className="mt-1.5"
            />
          </label>

          {error ? (
            <div className="mt-3 rounded-field border border-accent-orange/24 bg-accent-orange/10 px-3 py-2 text-sm leading-6 text-accent-orange">
              {error}
            </div>
          ) : null}

          <div className="mt-4 flex items-center justify-end gap-2">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={cancel}
              disabled={submitting}
            >
              {t("sidebar.directories.cancel")}
            </Button>
            <Button type="submit" size="sm" disabled={submitting || !path.trim()}>
              {submitting ? (
                <LoaderCircleIcon size={14} className="animate-spin" />
              ) : null}
              {t("sidebar.directories.add")}
            </Button>
          </div>
        </form>
      </div>
    </div>,
    document.body,
  );
}
