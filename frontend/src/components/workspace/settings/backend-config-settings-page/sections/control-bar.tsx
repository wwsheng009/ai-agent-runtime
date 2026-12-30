// 由 components/workspace/settings/backend-config-settings-page.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { FileTextIcon, HardDriveDownloadIcon, LoaderCircleIcon, RefreshCcwIcon, RotateCcwIcon } from "lucide-react";
import { useLayoutEffect, useRef } from "react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { type ConfigEditorCore } from "../use-config-core";


export function ConfigEditorControlBar({ core }: { core: ConfigEditorCore }) {
  const {
    configUnavailable,
    enabledProviderCount,
    error,
    generatePreview,
    hasUnsavedChanges,
    isLoading,
    isModeSwitching,
    isPreviewFresh,
    isPreviewLoading,
    isRestarting,
    isSaving,
    loadError,
    mode,
    previewDiff,
    previewDocument,
    previewRequiresRestart,
    reloadDocument,
    restartService,
    saveDocument,
    savedRequiresRestart,
    serviceError,
    statusMessage,
    t,
    tCommon,
  } = core;
  const message = loadError ?? error;
  const alert = useRef<HTMLDivElement>(null);
  const busy = isLoading || core.isActionBusy;

  // 从长表单底部发起保存或切换视图时，失败不会切换分区，也就不会自动回到顶部。
  useLayoutEffect(() => {
    if (!message) return;
    alert.current?.focus({ preventScroll: true });
    alert.current?.scrollIntoView?.({ block: "nearest" });
  }, [message]);

  return (
    <div className="rounded-panel border border-border bg-surface-softer p-3">
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <Badge
            className={
              configUnavailable && !isLoading
                ? "border-analytics-danger-border bg-analytics-danger-soft text-analytics-danger"
                : undefined
            }
          >
            {isLoading
              ? t("editor.status.loading")
              : configUnavailable
                ? t("editor.status.loadFailed")
                : hasUnsavedChanges
                  ? t("editor.unsavedBadge")
                  : tCommon("states.synced")}
          </Badge>
          <Badge>
            {mode === "source" ? t("editor.sourceFocus") : t("editor.structuredFocus")}
          </Badge>
          {previewDocument ? (
            <Badge>
              {isPreviewFresh
                ? t("editor.preview.latestWithCount", {
                    count: previewDiff.length,
                  })
                : t("editor.preview.expired")}
            </Badge>
          ) : null}
          {previewRequiresRestart ? <Badge>{t("editor.preview.needsRestart")}</Badge> : null}
          {savedRequiresRestart && !hasUnsavedChanges ? (
            <Badge>{t("editor.preview.needsRestart")}</Badge>
          ) : null}
          {isModeSwitching ? <Badge>{t("editor.status.switchingMode")}</Badge> : null}
          {mode === "providers" ? (
            <Badge>
              {t("editor.counts.enabledProviders", {
                count: enabledProviderCount,
              })}
            </Badge>
          ) : null}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="ghost"
            size="sm"
            onClick={() => void reloadDocument()}
            disabled={busy}
          >
            {isLoading ? (
              <LoaderCircleIcon size={14} className="animate-spin" />
            ) : (
              <RefreshCcwIcon size={14} />
            )}
            {t("editor.controls.reload")}
          </Button>
          <Button
            variant="secondary"
            size="sm"
            onClick={() => void generatePreview()}
            disabled={configUnavailable || busy}
          >
            {isPreviewLoading ? (
              <LoaderCircleIcon size={14} className="animate-spin" />
            ) : (
              <FileTextIcon size={14} />
            )}
            {t("editor.controls.preview")}
          </Button>
          <Button
            size="sm"
            onClick={() => void saveDocument()}
            disabled={configUnavailable || busy}
          >
            {isSaving ? (
              <LoaderCircleIcon size={14} className="animate-spin" />
            ) : (
              <HardDriveDownloadIcon size={14} />
            )}
            {t("editor.controls.save")}
          </Button>
          <Button
            variant={
              savedRequiresRestart && !hasUnsavedChanges
                ? "primary"
                : "secondary"
            }
            size="sm"
            onClick={() => void restartService()}
            disabled={configUnavailable || busy}
          >
            {isRestarting ? (
              <LoaderCircleIcon size={14} className="animate-spin" />
            ) : (
              <RotateCcwIcon size={14} />
            )}
            {savedRequiresRestart && !hasUnsavedChanges
              ? t("editor.controls.restartWithEffect")
              : t("editor.controls.restart")}
          </Button>
        </div>
      </div>
      {statusMessage && !configUnavailable && !message && !serviceError ? (
        <div
          role="status"
          className="mt-2.5 rounded-[0.75rem] border border-analytics-success-border bg-analytics-success-soft px-3 py-2.5 text-sm text-analytics-success"
        >
          {statusMessage}
        </div>
      ) : null}
      {message ? (
        <div
          ref={alert}
          role="alert"
          tabIndex={-1}
          className="mt-2.5 scroll-my-3 rounded-[0.75rem] border border-analytics-danger-border bg-analytics-danger-soft px-3 py-2.5 text-sm text-analytics-danger [overflow-wrap:anywhere]"
        >
          {message}
        </div>
      ) : null}
      {serviceError ? (
        <div
          role="alert"
          className="mt-2.5 rounded-[0.75rem] border border-analytics-warning-border bg-analytics-warning-soft px-3 py-2.5 text-sm text-analytics-warning"
        >
          {serviceError}
        </div>
      ) : null}
    </div>
  );
}
