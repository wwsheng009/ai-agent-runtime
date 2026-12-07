import {
  ArchiveIcon,
  CopyIcon,
  SaveIcon,
  UploadCloudIcon,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamProfile,
  RuntimeTeamProfileVersion,
  RuntimeTeammateProfile,
} from "@/types/runtime";

import {
  createTeamProfileDraft,
  normalizeProfileConfig,
  profileKeyPattern,
} from "./team-profile-editor-state";
import { TeamProfileEditorSections } from "./team-profile-editor-sections";
import { TeamProfileAdvancedSections } from "./team-profile-editor-sections-advanced";

type ValidationField =
  | "context_budget"
  | "name"
  | "profile_key"
  | "tool_policy"
  | null;
const validationFieldTargetIds: Record<
  Exclude<ValidationField, null>,
  string
> = {
  context_budget: "team-profile-context-budget",
  name: "team-profile-name",
  profile_key: "team-profile-key",
  tool_policy: "team-profile-allowed-tools",
};

export type TeamProfileEditorProps = {
  error: string | null;
  isBusy: boolean;
  onArchive: () => void;
  onCancel: () => void;
  onClone: () => void;
  onPublish: () => void;
  onSave: (config: RuntimeTeammateProfile) => void;
  profile: RuntimeTeamProfile | null;
  statusMessage: string | null;
  version: RuntimeTeamProfileVersion | null;
};

export function TeamProfileEditor({
  error,
  isBusy,
  onArchive,
  onCancel,
  onClone,
  onPublish,
  onSave,
  profile,
  statusMessage,
  version,
}: TeamProfileEditorProps) {
  const { t } = useTranslation("workspace");
  const translate = (key: string) => String(t(key as never));
  const [draft, setDraft] = useState(() =>
    createTeamProfileDraft(version?.config),
  );
  const [localError, setLocalError] = useState<string | null>(null);
  const [validationField, setValidationField] =
    useState<ValidationField>(null);
  const localErrorSummaryRef = useRef<HTMLDivElement | null>(null);
  const isNew = profile === null;
  const isArchived = profile?.status === "archived";
  const validationErrors = {
    context_budget:
      validationField === "context_budget" ? localError ?? undefined : undefined,
    name: validationField === "name" ? localError ?? undefined : undefined,
    profile_key:
      validationField === "profile_key" ? localError ?? undefined : undefined,
    tool_policy:
      validationField === "tool_policy" ? localError ?? undefined : undefined,
  };
  const isDisabled = isArchived || isBusy;
  const versionConfig = version?.config;

  useEffect(() => {
    setDraft(createTeamProfileDraft(versionConfig));
    setLocalError(null);
    setValidationField(null);
  }, [profile?.id, version?.version, versionConfig]);

  useEffect(() => {
    if (localError) {
      localErrorSummaryRef.current?.focus();
    }
  }, [localError]);

  const setValue = <K extends keyof RuntimeTeammateProfile>(
    key: K,
    value: RuntimeTeammateProfile[K],
  ) => {
    setDraft((current) => ({ ...current, [key]: value }));
    setLocalError(null);
    setValidationField(null);
  };

  const changes = useMemo(() => {
    if (!version) {
      return 0;
    }
    return JSON.stringify(normalizeProfileConfig(draft)) ===
      JSON.stringify(normalizeProfileConfig(createTeamProfileDraft(version.config)))
      ? 0
      : 1;
  }, [draft, version]);

  function validate(): RuntimeTeammateProfile | null {
    const next = normalizeProfileConfig(draft);
    const reject = (
      field: Exclude<ValidationField, null>,
      messageKey: string,
    ): null => {
      setValidationField(field);
      setLocalError(translate(messageKey));
      return null;
    };

    if (
      !next.profile_key ||
      next.profile_key.length > 64 ||
      !profileKeyPattern.test(next.profile_key)
    ) {
      return reject(
        "profile_key",
        "panels.teamsPanels.profiles.validation.profileKey",
      );
    }
    if (!next.name) {
      return reject(
        "name",
        "panels.teamsPanels.profiles.validation.name",
      );
    }
    const deny = new Set(
      next.tool_policy?.denylist?.map((item) => item.toLowerCase()),
    );
    if (
      next.tool_policy?.allowlist?.some((item) => deny.has(item.toLowerCase()))
    ) {
      return reject(
        "tool_policy",
        "panels.teamsPanels.profiles.validation.toolOverlap",
      );
    }
    const budget = next.context_policy?.max_context_budget;
    if (
      budget !== undefined &&
      (!Number.isInteger(budget) || budget < 1 || budget > 1_000_000)
    ) {
      return reject(
        "context_budget",
        "panels.teamsPanels.profiles.validation.contextBudget",
      );
    }
    setLocalError(null);
    setValidationField(null);
    return next;
  }

  function save() {
    const next = validate();
    if (next) {
      onSave(next);
    }
  }

  const displayError = localError ?? error;
  const status = profile?.status ?? "draft";
  const statusLabel = String(
    t(
      status === "published"
        ? "panels.teamsPanels.profiles.status.published"
        : status === "archived"
          ? "panels.teamsPanels.profiles.status.archived"
          : "panels.teamsPanels.profiles.status.draft",
    ),
  );

  return (
    <div className="space-y-3">
      <div className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {translate("panels.teamsPanels.profiles.editor.eyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h2 className="text-base font-semibold text-foreground">
              {draft.name || translate("panels.teamsPanels.profiles.editor.newTitle")}
            </h2>
            <Badge className="normal-case">{statusLabel}</Badge>
            <Badge className="normal-case">
              {t("panels.teamsPanels.profiles.editor.version", {
                version: String(version?.version ?? 0),
              })}
            </Badge>
            {changes > 0 ? (
              <Badge className="normal-case text-accent-orange">
                {translate("panels.teamsPanels.profiles.editor.unsaved")}
              </Badge>
            ) : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {translate("panels.teamsPanels.profiles.editor.description")}
          </p>
        </div>
        <div className="flex shrink-0 flex-wrap gap-2">
          {!isNew ? (
            <Button disabled={isBusy} size="sm" variant="secondary" onClick={onClone}>
              <CopyIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.profiles.actions.clone")}
            </Button>
          ) : null}
          <Button disabled={isBusy} size="sm" variant="ghost" onClick={onCancel}>
            {translate("panels.teamsPanels.profiles.actions.cancel")}
          </Button>
        </div>
      </div>

      {displayError ? (
        <div
          ref={localError ? localErrorSummaryRef : undefined}
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="alert"
          tabIndex={localError ? -1 : undefined}
        >
          {localError && validationField ? (
            <a
              className="underline underline-offset-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              href={`#${validationFieldTargetIds[validationField]}`}
            >
              {displayError}
            </a>
          ) : (
            displayError
          )}
        </div>
      ) : null}
      {statusMessage ? (
        <div className="rounded-card border border-accent-teal/25 bg-accent-teal/8 px-3 py-2 text-sm leading-6 text-muted-foreground" role="status">
          {statusMessage}
        </div>
      ) : null}

      <div className="space-y-3">
        <TeamProfileEditorSections
          draft={draft}
          isDisabled={isDisabled}
          isNew={isNew}
          setValue={setValue}
          t={translate}
          validationErrors={validationErrors}
        />
        <TeamProfileAdvancedSections
          draft={draft}
          isDisabled={isDisabled}
          isNew={isNew}
          setValue={setValue}
          t={translate}
          validationErrors={validationErrors}
        />
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="text-xs leading-5 text-muted-foreground">
          {translate("panels.teamsPanels.profiles.editor.immutability")}
        </div>
        <div className="flex flex-wrap gap-2">
          {!isNew && !isArchived ? (
            <Button disabled={isBusy} size="sm" variant="ghost" onClick={onArchive}>
              <ArchiveIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.profiles.actions.archive")}
            </Button>
          ) : null}
          {!isNew && status !== "published" && !isArchived ? (
            <Button disabled={isBusy} size="sm" variant="secondary" onClick={onPublish}>
              <UploadCloudIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.profiles.actions.publish")}
            </Button>
          ) : null}
          <Button disabled={isBusy || isArchived} size="sm" onClick={save}>
            <SaveIcon aria-hidden="true" size={14} />
            {translate(
              isNew
                ? "panels.teamsPanels.profiles.actions.create"
                : "panels.teamsPanels.profiles.actions.save",
            )}
          </Button>
        </div>
      </div>
    </div>
  );
}
