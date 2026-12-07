import {
  ArchiveIcon,
  CheckCircle2Icon,
  SaveIcon,
  UploadCloudIcon,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";

import { TeamBlueprintEditorFields, type TeamBlueprintTranslate } from "./team-blueprint-editor-fields";
import {
  blueprintFindingMessage,
  blueprintSeverityLabel,
} from "./team-blueprint-finding-labels";
import {
  createTeamBlueprintDraft,
  normalizeTeamBlueprintConfig,
  type TeamBlueprintCapabilities,
  type TeamBlueprintConfig,
  type TeamBlueprintConfigJsonField,
  type TeamBlueprintDefinition,
  type TeamBlueprintEditorMode,
  type TeamBlueprintJsonValue,
  type TeamBlueprintReferenceOption,
  type TeamBlueprintValidationFinding,
  type TeamBlueprintValidationReport,
  type TeamBlueprintVersion,
} from "./team-blueprint-editor-state";
import {
  getTeamBlueprintFieldId,
  isTeamBlueprintCapabilitySupported,
  isTeamBlueprintCreateMode,
  isTeamBlueprintReadOnlyMode,
  validateTeamBlueprintConfig,
} from "./team-blueprint-editor-validation";

const jsonFields: TeamBlueprintConfigJsonField[] = [
  "policy",
  "preferences",
  "skill_policy",
  "tool_policy",
  "output_contract",
];

export type TeamBlueprintEditorProps = {
  capabilities: TeamBlueprintCapabilities;
  config: TeamBlueprintConfig;
  definition: TeamBlueprintDefinition | null;
  error: string | null;
  mode: TeamBlueprintEditorMode;
  busy?: boolean;
  isBusy?: boolean;
  status?: string | null;
  statusMessage?: string | null;
  validationFindings?: readonly TeamBlueprintValidationFinding[];
  validation?: TeamBlueprintValidationReport | null;
  profileOptions?: readonly TeamBlueprintReferenceOption[];
  memberBindings?: readonly {
    id: string;
    profile_key: string;
    user_id: string;
    display_name?: string;
    capacity: number;
    enabled: boolean;
  }[];
  onCreateMemberBinding?: () => void | Promise<void>;
  workflowOptions?: readonly TeamBlueprintReferenceOption[];
  onCreateProfile?: () => void;
  onCreateWorkflow?: () => void;
  publishReady?: boolean;
  version: TeamBlueprintVersion | number | null;
  /** Parent owns create/update API calls and expected_version compare-and-swap. */
  onChange: (config: TeamBlueprintConfig) => void;
  onSave: (config: TeamBlueprintConfig) => void;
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

function toJsonValue(value: unknown): TeamBlueprintJsonValue {
  return value as TeamBlueprintJsonValue;
}

function sameConfig(left: TeamBlueprintConfig, right: TeamBlueprintConfig): boolean {
  return JSON.stringify(normalizeTeamBlueprintConfig(left)) ===
    JSON.stringify(normalizeTeamBlueprintConfig(right));
}

function validationIssue(
  field: TeamBlueprintConfigJsonField,
  message: string,
): TeamBlueprintValidationFinding {
  return {
    path: field,
    code: "invalid_json",
    message,
    severity: "error",
  };
}

export function TeamBlueprintEditor({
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
  profileOptions,
  memberBindings,
  onCreateMemberBinding,
  workflowOptions,
  onCreateProfile,
  onCreateWorkflow,
  publishReady = true,
  version,
  onChange,
  onSave,
  onValidate,
  onPublish,
  onArchive,
  onCancel,
  className,
}: TeamBlueprintEditorProps) {
  const { t } = useTranslation("workspace");
  const translate: TeamBlueprintTranslate = (key, fallback) =>
    String(t(key as never, { defaultValue: fallback } as never));
  const draft = useMemo(() => createTeamBlueprintDraft(config), [config]);
  const isBusy = busy ?? isBusyProp ?? false;
  const serverFindings = validationFindings ?? validation?.findings ?? [];
  const resolvedStatus = status ?? statusMessage ?? null;
  const [showLocalValidation, setShowLocalValidation] = useState(false);
  const [saveAnnouncement, setSaveAnnouncement] = useState<string | null>(null);
  const [jsonErrors, setJsonErrors] = useState<
    Partial<Record<TeamBlueprintConfigJsonField, string>>
  >({});
  const errorSummaryRef = useRef<HTMLDivElement | null>(null);

  const sourceJsonDrafts = Object.fromEntries(
    jsonFields.map((field) => [field, jsonText(draft[field])]),
  ) as Record<TeamBlueprintConfigJsonField, string>;
  const jsonSourceSignature = JSON.stringify(sourceJsonDrafts);
  const [jsonDrafts, setJsonDrafts] = useState(sourceJsonDrafts);

  useEffect(() => {
    setJsonDrafts(JSON.parse(jsonSourceSignature) as Record<TeamBlueprintConfigJsonField, string>);
    setJsonErrors({});
  }, [jsonSourceSignature]);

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
        ? [...validateTeamBlueprintConfig(normalizeTeamBlueprintConfig(draft)), ...jsonFindings]
        : [],
    [draft, jsonFindings, showLocalValidation],
  );
  const visibleFindings = [...localFindings, ...serverFindings];
  const isNew = isTeamBlueprintCreateMode(mode);
  const isReadOnly = isTeamBlueprintReadOnlyMode(mode);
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
        createTeamBlueprintDraft(storedConfig as Partial<TeamBlueprintConfig>),
      ),
  );
  const canSave = isTeamBlueprintCapabilitySupported(
    capabilities,
    isNew ? "definition_create" : "definition_update",
  );
  const canValidate = Boolean(
      !isNew &&
      definition?.id &&
      !isDefinitionFieldsReadOnly &&
      !isArchived &&
      isSynchronized &&
      isTeamBlueprintCapabilitySupported(capabilities, "definition_validate"),
  );
  const canPublish = Boolean(
    !isNew &&
      definition?.id &&
      definition.status === "draft" &&
      !isDefinitionFieldsReadOnly &&
      isSynchronized &&
      publishReady &&
      isTeamBlueprintCapabilitySupported(capabilities, "definition_publish"),
  );
  const canArchive = Boolean(
    definition?.id &&
      definition.status !== "archived" &&
      isTeamBlueprintCapabilitySupported(capabilities, "definition_archive"),
  );
  const definitionVersion =
    typeof version === "number" ? version : version?.version ?? definition?.version ?? 0;
  const statusLabel = translate(
    `panels.teamsPanels.blueprints.status.${definition?.status ?? "draft"}`,
    definition?.status ?? "draft",
  );
  const title = draft.name.trim()
    ? draft.name
    : translate(
        isNew
          ? "panels.teamsPanels.blueprints.editor.newTitle"
          : "panels.teamsPanels.blueprints.editor.title",
        isNew ? "New Team Blueprint" : "Team Blueprint",
      );

  function validateForAction(): TeamBlueprintConfig | null {
    setShowLocalValidation(true);
    const normalized = normalizeTeamBlueprintConfig(draft);
    const configFindings = validateTeamBlueprintConfig(normalized);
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

  function handleJsonChange(field: TeamBlueprintConfigJsonField, value: string) {
    setJsonDrafts((current) => ({ ...current, [field]: value }));
    if (value.trim() === "") {
      const next = { ...draft };
      delete next[field];
      onChange(next);
      setJsonErrors((current) => ({ ...current, [field]: undefined }));
      return;
    }
    try {
      const parsed = JSON.parse(value) as unknown;
      onChange({ ...draft, [field]: toJsonValue(parsed) });
      setJsonErrors((current) => ({ ...current, [field]: undefined }));
    } catch {
      setJsonErrors((current) => ({
        ...current,
        [field]: translate(
          "panels.teamsPanels.blueprints.validation.invalidJson",
          "Enter valid JSON before saving.",
        ),
      }));
    }
  }

  const localErrorSummary = localFindings[0];
  const displayError = error;
  const renderFindings = visibleFindings.length > 0;

  return (
    <div className={className ?? "space-y-3"}>
      <header className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {translate("panels.teamsPanels.blueprints.editor.eyebrow", "Team Blueprint v1")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h2 className="text-base font-semibold text-foreground">{title}</h2>
            <Badge className="normal-case">{statusLabel}</Badge>
            <Badge className="normal-case">
              {translate("panels.teamsPanels.blueprints.editor.version", "version {{version}}")
                .replace("{{version}}", String(definitionVersion))}
            </Badge>
            {definition && !isSynchronized ? (
              <Badge className="normal-case text-accent-orange">
                {translate(
                  "panels.teamsPanels.blueprints.editor.unsaved",
                  "unsaved changes",
                )}
              </Badge>
            ) : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {translate(
              "panels.teamsPanels.blueprints.editor.description",
              "Edit a reusable Team Blueprint. Profile and Workflow references resolve when the draft is published.",
            )}
          </p>
        </div>
        <div className="flex shrink-0 flex-wrap gap-2">
          <Button disabled={isBusy} size="sm" variant="ghost" onClick={onCancel}>
            {translate("panels.teamsPanels.blueprints.actions.cancel", "Cancel")}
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
            "panels.teamsPanels.blueprints.validation.title",
            "Validation findings",
          )}
          tabIndex={localErrorSummary ? -1 : undefined}
        >
          <div className="mb-2 flex items-center gap-2 text-sm font-semibold text-foreground">
            <CheckCircle2Icon aria-hidden="true" size={15} />
            {translate(
              "panels.teamsPanels.blueprints.validation.title",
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
                  {blueprintSeverityLabel(finding.severity, translate)}
                </Badge>
                <a
                  className="font-mono text-foreground underline underline-offset-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  href={`#${getTeamBlueprintFieldId(finding.path)}`}
                >
                  {finding.path}
                </a>
                <code className="font-mono">{finding.code}</code>
                <span className="min-w-0 flex-1">{blueprintFindingMessage(finding, translate)}</span>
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

      <TeamBlueprintEditorFields
        config={draft}
        disabled={isDisabled}
        findings={visibleFindings}
        jsonDrafts={jsonDrafts}
        jsonErrors={jsonErrors}
        onChange={(next) => {
          setSaveAnnouncement(null);
          onChange(next);
        }}
        onCreateProfile={onCreateProfile}
        onCreateWorkflow={onCreateWorkflow}
        onJsonChange={handleJsonChange}
        profileOptions={profileOptions}
        memberBindings={memberBindings}
        onCreateMemberBinding={onCreateMemberBinding}
        translate={translate}
        workflowOptions={workflowOptions}
      />

      <footer className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-center sm:justify-between">
        <p className="max-w-3xl text-xs leading-5 text-muted-foreground">
          {translate(
            "panels.teamsPanels.blueprints.editor.immutability",
            "Publishing creates an immutable Blueprint version; it never starts a Team Run. Version compare-and-swap remains with the parent.",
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
              {translate("panels.teamsPanels.blueprints.actions.validate", "Validate")}
            </Button>
          ) : null}
          {canArchive ? (
            <Button disabled={isDisabled} size="sm" variant="ghost" onClick={onArchive}>
              <ArchiveIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.blueprints.actions.archive", "Archive")}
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
              {translate("panels.teamsPanels.blueprints.actions.publish", "Publish")}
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
                  ? "panels.teamsPanels.blueprints.actions.create"
                  : "panels.teamsPanels.blueprints.actions.save",
                isNew ? "Create Blueprint" : "Save draft",
              )}
            </Button>
          )}
        </div>
      </footer>
      {!canSave && !isReadOnly ? (
        <p className="text-xs leading-5 text-muted-foreground" role="note">
          {translate(
            "panels.teamsPanels.blueprints.editor.saveUnsupported",
            "Saving is unavailable because the Runtime has not advertised the required Definition capability.",
          )}
        </p>
      ) : null}
      {!isNew && definition?.status !== "draft" && !isReadOnly ? (
        <p className="text-xs leading-5 text-muted-foreground" role="note">
          {translate(
            "panels.teamsPanels.blueprints.editor.publishDraftOnly",
            "Only draft Definitions can be published.",
          )}
        </p>
      ) : null}
    </div>
  );
}
