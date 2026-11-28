import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { PopoverPanel } from "@/components/ui/popover-panel";
import {
  isRuntimeTeamProductCapabilitySupported,
  previewRuntimeTeamPrompt,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamProductConfig,
  type RuntimeTeamRun,
  type RuntimeTeamRunPromptPreviewResponse,
} from "@/lib/runtime-api";

type PromptPreviewOption = {
  id: string;
  label: string;
};

type SnapshotRecord = Record<string, unknown>;

function asSnapshotRecord(value: unknown): SnapshotRecord | null {
  return typeof value === "object" && value !== null
    ? (value as SnapshotRecord)
    : null;
}

function readSnapshotString(
  record: SnapshotRecord,
  key: string,
): string | undefined {
  const value = record[key];
  return typeof value === "string" && value.trim() ? value.trim() : undefined;
}

function promptPreviewOption(
  value: unknown,
  labelKeys: string[],
): PromptPreviewOption | null {
  const record = asSnapshotRecord(value);
  const id = record ? readSnapshotString(record, "id") : undefined;
  if (!id) {
    return null;
  }
  const label =
    labelKeys
      .map((key) => (record ? readSnapshotString(record, key) : undefined))
      .find(Boolean) ?? id;
  return { id, label };
}

function getPromptPreviewOptions(config: RuntimeTeamProductConfig): {
  members: PromptPreviewOption[];
  tasks: PromptPreviewOption[];
} {
  const memberValues = [
    ...(Array.isArray(config.members) ? config.members : []),
    ...(Array.isArray(config.teammates) ? config.teammates : []),
  ];
  const taskValues = Array.isArray(config.tasks) ? config.tasks : [];
  const seenMembers = new Set<string>();
  const seenTasks = new Set<string>();
  const members = memberValues.flatMap((value) => {
    const option = promptPreviewOption(value, ["name", "role"]);
    if (!option || seenMembers.has(option.id)) {
      return [];
    }
    seenMembers.add(option.id);
    return [option];
  });
  const tasks = taskValues.flatMap((value) => {
    const option = promptPreviewOption(value, ["title", "task_subject"]);
    if (!option || seenTasks.has(option.id)) {
      return [];
    }
    seenTasks.add(option.id);
    return [option];
  });
  return { members, tasks };
}

function optionLabel(option: PromptPreviewOption): string {
  return option.label === option.id
    ? option.id
    : `${option.label} · ${option.id}`;
}

type RunPromptPreviewProps = {
  capabilities: RuntimeTeamProductCapabilities;
  observedRun: RuntimeTeamRun;
};

export function RunPromptPreview({
  capabilities,
  observedRun,
}: RunPromptPreviewProps) {
  const { t } = useTranslation("workspace");
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const options = getPromptPreviewOptions(observedRun.config_snapshot);
  const [memberId, setMemberId] = useState(options.members[0]?.id ?? "");
  const [taskId, setTaskId] = useState(options.tasks[0]?.id ?? "");
  const [preview, setPreview] =
    useState<RuntimeTeamRunPromptPreviewResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const requestControllerRef = useRef<AbortController | null>(null);
  const isSupported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_prompt_preview",
  );
  const hasOptions = options.members.length > 0 && options.tasks.length > 0;
  const hasValidSelection =
    options.members.some((option) => option.id === memberId) &&
    options.tasks.some((option) => option.id === taskId);

  useEffect(() => {
    return () => {
      requestControllerRef.current?.abort();
      requestControllerRef.current = null;
    };
  }, []);

  const close = useCallback(() => {
    setAnchor(null);
  }, []);

  const handlePreview = async () => {
    if (
      !isSupported ||
      !hasValidSelection ||
      isLoading ||
      !memberId ||
      !taskId
    ) {
      return;
    }
    requestControllerRef.current?.abort();
    const controller = new AbortController();
    requestControllerRef.current = controller;
    setPreview(null);
    setError(null);
    setIsLoading(true);
    try {
      const response = await previewRuntimeTeamPrompt(
        observedRun.id,
        { member_id: memberId, task_id: taskId },
        { signal: controller.signal },
      );
      if (
        controller.signal.aborted ||
        requestControllerRef.current !== controller
      ) {
        return;
      }
      if (
        response.run_id !== observedRun.id ||
        response.version !== observedRun.version ||
        response.task_id !== taskId
      ) {
        setError(t("panels.teamsPanels.runs.promptPreviewInvalidResponse"));
        return;
      }
      setPreview(response);
    } catch (previewError) {
      if (
        controller.signal.aborted ||
        requestControllerRef.current !== controller
      ) {
        return;
      }
      setError(
        previewError instanceof Error
          ? previewError.message
          : t("panels.teamsPanels.runs.promptPreviewError"),
      );
    } finally {
      if (requestControllerRef.current === controller) {
        requestControllerRef.current = null;
        setIsLoading(false);
      }
    }
  };

  const clearResult = () => {
    setPreview(null);
    setError(null);
  };

  return (
    <section className="mt-4 rounded-card border border-border bg-surface-softer px-3 py-3">
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.promptPreviewEyebrow")}
          </div>
          <h4 className="mt-1 text-sm font-semibold text-foreground">
            {t("panels.teamsPanels.runs.promptPreviewTitle")}
          </h4>
          <p className="mt-1 max-w-3xl text-sm leading-6 text-muted-foreground">
            {t("panels.teamsPanels.runs.promptPreviewBoundary")}
          </p>
        </div>
        {isSupported && hasOptions ? (
          <button
            type="button"
            onClick={(event) =>
              setAnchor((current) =>
                current ? null : event.currentTarget,
              )
            }
            aria-haspopup="dialog"
            aria-expanded={Boolean(anchor)}
            className="min-h-11 shrink-0 rounded-control border border-border px-3 py-2 text-sm font-medium text-foreground transition hover:border-border-strong hover:bg-surface-soft-hover"
          >
            {anchor
              ? t("panels.teamsPanels.runs.promptPreviewClose")
              : t("panels.teamsPanels.runs.promptPreviewOpen")}
          </button>
        ) : null}
      </div>

      {!isSupported ? (
        <p
          role="status"
          aria-live="polite"
          className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.promptPreviewUnsupported")}
        </p>
      ) : !hasOptions ? (
        <p
          role="status"
          aria-live="polite"
          className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.promptPreviewEmpty")}
        </p>
      ) : null}

      <PopoverPanel
        anchor={anchor}
        labelledBy="team-run-prompt-preview-title"
        onClose={close}
        open={Boolean(anchor)}
        side="bottom"
        width={520}
        maxHeight={640}
      >
        <div className="flex items-start justify-between gap-3 border-b border-border px-3.5 py-2.5">
          <div>
            <h5
              id="team-run-prompt-preview-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.promptPreviewTitle")}
            </h5>
            <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.runs.promptPreviewSnapshotOnly")}
            </p>
          </div>
          <button
            type="button"
            onClick={close}
            aria-label={t("panels.teamsPanels.runs.promptPreviewClose")}
            className="shrink-0 rounded-control border border-border px-2 py-1 text-xs text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
          >
            ✕
          </button>
        </div>

        <div className="min-h-0 flex-1 space-y-3 overflow-y-auto px-3.5 py-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="grid gap-1.5 text-xs font-medium text-foreground">
              {t("panels.teamsPanels.runs.promptPreviewMember")}
              <select
                value={memberId}
                onChange={(event) => {
                  setMemberId(event.target.value);
                  clearResult();
                }}
                disabled={isLoading}
                className="min-h-10 rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm font-normal text-foreground outline-none focus:border-accent-teal disabled:cursor-not-allowed disabled:opacity-60"
              >
                {options.members.map((option) => (
                  <option key={option.id} value={option.id}>
                    {optionLabel(option)}
                  </option>
                ))}
              </select>
            </label>
            <label className="grid gap-1.5 text-xs font-medium text-foreground">
              {t("panels.teamsPanels.runs.promptPreviewTask")}
              <select
                value={taskId}
                onChange={(event) => {
                  setTaskId(event.target.value);
                  clearResult();
                }}
                disabled={isLoading}
                className="min-h-10 rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm font-normal text-foreground outline-none focus:border-accent-teal disabled:cursor-not-allowed disabled:opacity-60"
              >
                {options.tasks.map((option) => (
                  <option key={option.id} value={option.id}>
                    {optionLabel(option)}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <button
            type="button"
            onClick={() => void handlePreview()}
            disabled={!hasValidSelection || isLoading}
            className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-not-allowed disabled:opacity-60"
          >
            {isLoading
              ? t("panels.teamsPanels.runs.promptPreviewLoading")
              : t("panels.teamsPanels.runs.promptPreviewSubmit")}
          </button>

          {isLoading ? (
            <p
              role="status"
              aria-live="polite"
              className="text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.promptPreviewLoading")}
            </p>
          ) : null}
          {error ? (
            <p
              role="alert"
              className="rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.promptPreviewErrorWithReason", {
                error,
              })}
            </p>
          ) : null}
          {preview ? <PromptPreviewResult preview={preview} /> : null}
        </div>
      </PopoverPanel>
    </section>
  );
}

function PromptPreviewResult({
  preview,
}: {
  preview: RuntimeTeamRunPromptPreviewResponse;
}) {
  const { t } = useTranslation("workspace");
  const sections = preview.manifest.sections ?? [];
  const unavailable = preview.manifest.unavailable_sections ?? [];
  const truncation = preview.manifest.truncation ?? [];

  return (
    <div className="space-y-3 border-t border-border pt-3">
      <div className="flex flex-wrap items-center gap-2">
        <Badge>{t("panels.teamsPanels.runs.promptPreviewReady")}</Badge>
        <span className="text-xs text-muted-foreground">
          {t("panels.teamsPanels.runs.promptPreviewMeta", {
            version: preview.version,
            task: preview.task_id,
            tokens: preview.manifest.total_estimated_tokens,
          })}
        </span>
      </div>

      <div>
        <h6 className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
          {t("panels.teamsPanels.runs.promptPreviewEffectivePrompt")}
        </h6>
        <pre className="mt-2 max-h-72 overflow-auto whitespace-pre-wrap break-words rounded-control border border-border bg-surface-solid px-3 py-2.5 font-mono text-xs leading-5 text-foreground">
          {preview.effective_prompt || "—"}
        </pre>
      </div>

      <div>
        <h6 className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
          {t("panels.teamsPanels.runs.promptPreviewSections")}
        </h6>
        <ul className="mt-2 space-y-2">
          {sections.map((section) => (
            <li
              key={section.key}
              className="rounded-control border border-border bg-surface-solid px-3 py-2 text-xs leading-5"
            >
              <div className="flex flex-wrap items-baseline justify-between gap-x-2">
                <span className="font-medium text-foreground">
                  {section.key}
                </span>
                <span className="text-muted-foreground">
                  {section.included
                    ? t("panels.teamsPanels.runs.promptPreviewIncluded")
                    : t("panels.teamsPanels.runs.promptPreviewOmitted")}
                  {section.truncated
                    ? ` · ${t("panels.teamsPanels.runs.promptPreviewTruncated")}`
                    : ""}
                </span>
              </div>
              <div className="mt-1 text-muted-foreground">
                {t("panels.teamsPanels.runs.promptPreviewSectionMeta", {
                  chars: section.chars,
                  tokens: section.estimated_tokens,
                })}
              </div>
            </li>
          ))}
        </ul>
      </div>

      {unavailable.length > 0 ? (
        <div>
          <h6 className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
            {t("panels.teamsPanels.runs.promptPreviewUnavailable")}
          </h6>
          <ul className="mt-2 space-y-1 text-xs leading-5 text-muted-foreground">
            {unavailable.map((section) => (
              <li key={section.key}>
                {t("panels.teamsPanels.runs.promptPreviewUnavailableItem", {
                  key: section.key,
                  reason: section.reason,
                })}
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {truncation.length > 0 ? (
        <div>
          <h6 className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
            {t("panels.teamsPanels.runs.promptPreviewTruncation")}
          </h6>
          <ul className="mt-2 list-disc space-y-1 pl-4 text-xs leading-5 text-muted-foreground">
            {truncation.map((item) => (
              <li key={item}>{item}</li>
            ))}
          </ul>
        </div>
      ) : null}

      <p className="text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.runs.promptPreviewProfileVersion", {
          value: preview.manifest.profile_version_pinned
            ? t("panels.teamsPanels.runs.promptPreviewYes")
            : t("panels.teamsPanels.runs.promptPreviewNo"),
        })}
      </p>
    </div>
  );
}
