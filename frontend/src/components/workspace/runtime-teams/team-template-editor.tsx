import {
  ArchiveIcon,
  CheckCircle2Icon,
  SaveIcon,
  UploadCloudIcon,
} from "lucide-react";
import { useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeRolePreset,
  RuntimeRoleSpec,
  RuntimeTeamTemplate,
} from "@/types/runtime";

import { TeamTemplateEditorFields, type TeamTemplateTranslate } from "./team-template-editor-fields";
import type { TeamTemplateMemberBindingOption } from "./team-template-editor-member-section";
import {
  templateFindingMessage,
  templateSeverityLabel,
} from "./team-template-finding-labels";
import {
  createTeamTemplateDraft,
  normalizeTeamTemplateConfig,
  type TeamTemplateCapabilities,
  type TeamTemplateConfig,
  type TeamTemplateConfigJsonField,
  type TeamTemplateEditorMode,
  type TeamTemplateJsonValue,
  type TeamTemplateValidationFinding,
  type TeamTemplateValidationReport,
} from "./team-template-editor-state";
import {
  getTeamTemplateFieldId,
  isTeamTemplateCapabilitySupported,
  isTeamTemplateCreateMode,
  isTeamTemplateReadOnlyMode,
  validateTeamTemplateConfig,
} from "./team-template-editor-validation";

const jsonFields: TeamTemplateConfigJsonField[] = [
  "workflow",
  "policy",
  "preferences",
  "skill_policy",
  "tool_policy",
  "output_contract",
];

export type TeamTemplateEditorProps = {
  capabilities: TeamTemplateCapabilities;
  config: TeamTemplateConfig;
  definition: RuntimeTeamTemplate | null;
  error: string | null;
  mode: TeamTemplateEditorMode;
  busy?: boolean;
  isBusy?: boolean;
  status?: string | null;
  statusMessage?: string | null;
  validationFindings?: readonly TeamTemplateValidationFinding[];
  validation?: TeamTemplateValidationReport | null;
  rolePresets?: readonly RuntimeRolePreset[];
  agentDefinitionNames?: readonly string[];
  memberBindings?: readonly TeamTemplateMemberBindingOption[];
  onCreateMemberBinding?: () => void | Promise<void>;
  onLoadAgentDefinition?: (name: string) => Promise<RuntimeRoleSpec | null>;
  publishReady?: boolean;
  version: { version: number } | number | null;
  /** Parent owns create/update API calls and expected_version compare-and-swap. */
  onChange: (config: TeamTemplateConfig) => void;
  onSave: (config: TeamTemplateConfig) => void;
  onValidate: () => void;
  /** Parent owns publish API calls and supplies the current expected_version. */
  onPublish: () => void;
  onArchive: () => void;
  onCancel: () => void;
  className?: string;
};

function jsonText(value: unknown): string {
  if (value === undefined) {
    return "";
  }
  try {
    return JSON.stringify(value, null, 2) ?? "";
  } catch {
    return "";
  }
}

function toJsonValue(value: unknown): TeamTemplateJsonValue {
  return value as TeamTemplateJsonValue;
}

function sameConfig(left: TeamTemplateConfig, right: TeamTemplateConfig): boolean {
  return JSON.stringify(normalizeTeamTemplateConfig(left)) ===
    JSON.stringify(normalizeTeamTemplateConfig(right));
}

function validationIssue(
  field: TeamTemplateConfigJsonField,
  message: string,
): TeamTemplateValidationFinding {
  return {
    path: field,
    code: "invalid_json",
    message,
    severity: "error",
  };
}

export function TeamTemplateEditor({
  capabilities,
  config,
  definition,
  error,
  mode,
  busy,
  isBusy: isBusyProp,
  status,
  statusMessage,
  validationFindings,
  validation,
  rolePresets,
  agentDefinitionNames,
  memberBindings,
  onCreateMemberBinding,
  onLoadAgentDefinition,
  publishReady = true,
  version,
  onChange,
  onSave,
  onValidate,
  onPublish,
  onArchive,
  onCancel,
  className,
}: TeamTemplateEditorProps) {
  const { t } = useTranslation("workspace");
  const translate: TeamTemplateTranslate = (key, fallback) =>
    String(t(key as never, { defaultValue: fallback } as never));
  const draft = useMemo(() => createTeamTemplateDraft(config), [config]);
  const isBusy = busy ?? isBusyProp ?? false;
  const serverFindings = validationFindings ?? validation?.findings ?? [];
  const resolvedStatus = status ?? statusMessage ?? null;
  const [showLocalValidation, setShowLocalValidation] = useState(false);
  const [saveAnnouncement, setSaveAnnouncement] = useState<string | null>(null);
  const errorSummaryRef = useRef<HTMLDivElement | null>(null);

  const sourceJsonDrafts = Object.fromEntries(
    jsonFields.map((field) => [field, jsonText(draft[field])]),
  ) as Record<TeamTemplateConfigJsonField, string>;
  const jsonSourceSignature = JSON.stringify(sourceJsonDrafts);
  const [jsonState, setJsonState] = useState<{
    signature: string;
    drafts: Record<TeamTemplateConfigJsonField, string>;
    errors: Partial<Record<TeamTemplateConfigJsonField, string>>;
  }>(() => ({
    signature: jsonSourceSignature,
    drafts: sourceJsonDrafts,
    errors: {},
  }));
  const isJsonStateCurrent = jsonState.signature === jsonSourceSignature;
  const jsonDrafts = isJsonStateCurrent
    ? jsonState.drafts
    : sourceJsonDrafts;
  const jsonErrors = useMemo(
    () => (isJsonStateCurrent ? jsonState.errors : {}),
    [isJsonStateCurrent, jsonState.errors],
  );

  const jsonFindings = useMemo(
    () =>
      jsonFields.flatMap((field) =>
        jsonErrors[field] ? [validationIssue(field, jsonErrors[field] as string)] : [],
      ),
    [jsonErrors],
  );
  const localFindings = useMemo(
    () =>
      showLocalValidation
        ? [...validateTeamTemplateConfig(normalizeTeamTemplateConfig(draft)), ...jsonFindings]
        : [],
    [draft, jsonFindings, showLocalValidation],
  );
  const visibleFindings = [...localFindings, ...serverFindings];
  const isNew = isTeamTemplateCreateMode(mode);
  const isReadOnly = isTeamTemplateReadOnlyMode(mode);
  const isDefinitionFieldsReadOnly =
    isReadOnly || (!isNew && definition?.status !== "draft");
  const isArchived = definition?.status === "archived";
  const isDisabled = isBusy || isDefinitionFieldsReadOnly || isArchived;
  const storedConfig = definition?.config;
  const isSynchronized = Boolean(
    definition &&
      storedConfig &&
      typeof storedConfig === "object" &&
      sameConfig(
        draft,
        createTeamTemplateDraft(storedConfig as Partial<TeamTemplateConfig>),
      ),
  );
  const canSave = isTeamTemplateCapabilitySupported(
    capabilities,
    isNew ? "template_create" : "template_update",
  );
  const canValidate = Boolean(
      !isNew &&
      definition?.id &&
      !isDefinitionFieldsReadOnly &&
      !isArchived &&
      isSynchronized &&
      isTeamTemplateCapabilitySupported(capabilities, "template_validate"),
  );
  const canPublish = Boolean(
    !isNew &&
      definition?.id &&
      definition.status === "draft" &&
      !isDefinitionFieldsReadOnly &&
      isSynchronized &&
      publishReady &&
      isTeamTemplateCapabilitySupported(capabilities, "template_publish"),
  );
  const canArchive = Boolean(
    definition?.id &&
      definition.status !== "archived" &&
      isTeamTemplateCapabilitySupported(capabilities, "template_archive"),
  );
  const definitionVersion =
    typeof version === "number" ? version : version?.version ?? definition?.version ?? 0;
  const statusLabel = translate(
    `panels.teamsPanels.templates.status.${definition?.status ?? "draft"}`,
    definition?.status ?? "draft",
  );
  const title = draft.name.trim()
    ? draft.name
    : translate(
        isNew
          ? "panels.teamsPanels.templates.editor.newTitle"
          : "panels.teamsPanels.templates.editor.title",
        isNew ? "New Team Template" : "Team Template",
      );

  function validateForAction(): TeamTemplateConfig | null {
    setShowLocalValidation(true);
    const normalized = normalizeTeamTemplateConfig(draft);
    const configFindings = validateTeamTemplateConfig(normalized);
    const issues = [...configFindings, ...jsonFindings];
    if (issues.length > 0) {
      setSaveAnnouncement(null);
      requestAnimationFrame(() => errorSummaryRef.current?.focus());
      return null;
    }
    return normalized;
  }

  function handleSave() {
    const next = validateForAction();
    if (next) {
      setSaveAnnouncement(null);
      onSave(next);
    }
  }

  function handleValidate() {
    if (!canValidate || !validateForAction()) {
      return;
    }
    onValidate();
  }

  function handlePublish() {
    if (!canPublish || !validateForAction()) {
      return;
    }
    onPublish();
  }

  function handleJsonChange(field: TeamTemplateConfigJsonField, value: string) {
    const baseDrafts = isJsonStateCurrent ? jsonState.drafts : sourceJsonDrafts;
    const baseErrors = isJsonStateCurrent ? jsonState.errors : {};
    const nextErrors: Partial<Record<TeamTemplateConfigJsonField, string>> = {
      ...baseErrors,
    };
    if (value.trim() === "") {
      const next = { ...draft };
      delete next[field];
      onChange(next);
      delete nextErrors[field];
    } else {
      try {
        const parsed = JSON.parse(value) as unknown;
        onChange({ ...draft, [field]: toJsonValue(parsed) });
        delete nextErrors[field];
      } catch {
        nextErrors[field] = translate(
          "panels.teamsPanels.templates.validation.invalidJson",
          "Enter valid JSON before saving.",
        );
      }
    }
    setJsonState({
      signature: jsonSourceSignature,
      drafts: { ...baseDrafts, [field]: value },
      errors: nextErrors,
    });
  }

  const localErrorSummary = localFindings[0];
  const displayError = error;
  const renderFindings = visibleFindings.length > 0;

  return (
    <div className={className ?? "space-y-3"}>
      <header className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {translate("panels.teamsPanels.templates.editor.eyebrow", "Team Template v1")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h2 className="text-base font-semibold text-foreground">{title}</h2>
            <Badge className="normal-case">{statusLabel}</Badge>
            <Badge className="normal-case">
              {translate("panels.teamsPanels.templates.editor.version", "version {{version}}")
                .replace("{{version}}", String(definitionVersion))}
            </Badge>
            {definition && !isSynchronized ? (
              <Badge className="normal-case text-accent-orange">
                {translate(
                  "panels.teamsPanels.templates.editor.unsaved",
                  "unsaved changes",
                )}
              </Badge>
            ) : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {translate(
              "panels.teamsPanels.templates.editor.description",
              "Edit a reusable Team Template. Role references resolve when the draft is published; embedded workflow config is validated and frozen with the template.",
            )}
          </p>
        </div>
        <div className="flex shrink-0 flex-wrap gap-2">
          <Button disabled={isBusy} size="sm" variant="ghost" onClick={onCancel}>
            {translate("panels.teamsPanels.templates.actions.cancel", "Cancel")}
          </Button>
        </div>
      </header>

      {displayError ? (
        <div
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="alert"
        >
          {displayError}
        </div>
      ) : null}
      {resolvedStatus ? (
        <div
          className="rounded-card border border-accent-teal/25 bg-accent-teal/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="status"
        >
          {resolvedStatus}
        </div>
      ) : null}

      {renderFindings ? (
        <div
          ref={localErrorSummary ? errorSummaryRef : undefined}
          className="rounded-card border border-border bg-surface-softer px-3 py-2.5"
          role="region"
          aria-label={translate(
            "panels.teamsPanels.templates.validation.title",
            "Validation findings",
          )}
          tabIndex={localErrorSummary ? -1 : undefined}
        >
          <div className="mb-2 flex items-center gap-2 text-sm font-semibold text-foreground">
            <CheckCircle2Icon aria-hidden="true" size={15} />
            {translate(
              "panels.teamsPanels.templates.validation.title",
              "Validation findings",
            )}
          </div>
          <ul className="space-y-2">
            {visibleFindings.map((finding, index) => (
              <li
                key={`${finding.path}:${finding.code}:${finding.severity}:${index}`}
                className="flex flex-wrap items-start gap-x-2 gap-y-1 text-xs leading-5 text-muted-foreground"
              >
                <Badge
                  className={
                    finding.severity === "error" || finding.severity === "blocker"
                      ? "normal-case text-accent-orange"
                      : "normal-case"
                  }
                >
                  {templateSeverityLabel(finding.severity, translate)}
                </Badge>
                <a
                  className="font-mono text-foreground underline underline-offset-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  href={`#${getTeamTemplateFieldId(finding.path)}`}
                >
                  {finding.path}
                </a>
                <code className="font-mono">{finding.code}</code>
                <span className="min-w-0 flex-1">{templateFindingMessage(finding, translate)}</span>
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {localErrorSummary ? (
        <div className="sr-only" aria-live="assertive">
          {localErrorSummary.message}
        </div>
      ) : null}
      {saveAnnouncement ? (
        <div role="status" className="sr-only" aria-live="polite">
          {saveAnnouncement}
        </div>
      ) : null}

      <TeamTemplateEditorFields
        config={draft}
        disabled={isDisabled}
        findings={visibleFindings}
        jsonDrafts={jsonDrafts}
        jsonErrors={jsonErrors}
        onChange={(next) => {
          setSaveAnnouncement(null);
          onChange(next);
        }}
        onJsonChange={handleJsonChange}
        rolePresets={rolePresets}
        agentDefinitionNames={agentDefinitionNames}
        memberBindings={memberBindings}
        onCreateMemberBinding={onCreateMemberBinding}
        onLoadAgentDefinition={onLoadAgentDefinition}
        translate={translate}
      />

      <footer className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-center sm:justify-between">
        <p className="max-w-3xl text-xs leading-5 text-muted-foreground">
          {translate(
            "panels.teamsPanels.templates.editor.immutability",
            "Publishing creates an immutable Team Template version; it never starts a Team Run. Version compare-and-swap remains with the parent.",
          )}
        </p>
        <div className="flex flex-wrap gap-2">
          {canValidate || (!isNew && !isReadOnly) ? (
            <Button
              disabled={isDisabled || !canValidate}
              size="sm"
              variant="secondary"
              onClick={handleValidate}
            >
              {translate("panels.teamsPanels.templates.actions.validate", "Validate")}
            </Button>
          ) : null}
          {canArchive ? (
            <Button disabled={isDisabled} size="sm" variant="ghost" onClick={onArchive}>
              <ArchiveIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.templates.actions.archive", "Archive")}
            </Button>
          ) : null}
          {!isNew && definition?.status === "draft" ? (
            <Button
              disabled={isDisabled || !canPublish}
              size="sm"
              variant="secondary"
              onClick={handlePublish}
            >
              <UploadCloudIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.templates.actions.publish", "Publish")}
            </Button>
          ) : null}
          {isReadOnly ? null : (
            <Button
              disabled={isDisabled || !canSave}
              size="sm"
              onClick={handleSave}
            >
              <SaveIcon aria-hidden="true" size={14} />
              {translate(
                isNew
                  ? "panels.teamsPanels.templates.actions.create"
                  : "panels.teamsPanels.templates.actions.save",
                isNew ? "Create team template" : "Save draft",
              )}
            </Button>
          )}
        </div>
      </footer>
      {!canSave && !isReadOnly ? (
        <p className="text-xs leading-5 text-muted-foreground" role="note">
          {translate(
            "panels.teamsPanels.templates.editor.saveUnsupported",
            "Saving is unavailable because the Runtime has not advertised the required template capability.",
          )}
        </p>
      ) : null}
      {!isNew && definition?.status !== "draft" && !isReadOnly ? (
        <p className="text-xs leading-5 text-muted-foreground" role="note">
          {translate(
            "panels.teamsPanels.templates.editor.publishDraftOnly",
            "Only draft team templates can be published.",
          )}
        </p>
      ) : null}
    </div>
  );
}
