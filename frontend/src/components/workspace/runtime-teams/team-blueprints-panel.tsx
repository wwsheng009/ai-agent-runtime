import { PlusIcon, RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  archiveRuntimeTeamDefinition,
  createRuntimeTeamDefinition,
  getRuntimeTeamDefinition,
  getRuntimeTeamDefinitionVersion,
  listRuntimeTeamDefinitions,
  publishRuntimeTeamDefinition,
  updateRuntimeTeamDefinition,
  validateRuntimeTeamDefinition,
} from "@/api/runtime/teams";
import { isRuntimeApiErrorCode } from "@/api/runtime/shared";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamDefinitionCapabilities,
  RuntimeTeamDefinition,
  RuntimeTeamDefinitionVersion,
  RuntimeTeamProductConfig,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

import {
  createTeamBlueprintDraft,
  isLegacyTeamBlueprintConfig,
  type TeamBlueprintConfig,
  type TeamBlueprintValidationReport,
} from "./team-blueprint-editor-state";
import { TeamBlueprintsCatalog } from "./team-blueprints-catalog";
import { TeamBlueprintEditorDialogs } from "./team-blueprints-editor-dialogs";
import { TeamBlueprintDetailSummary } from "./team-blueprints-detail-summary";
import { TeamBlueprintsPublishNextStep } from "./team-blueprints-publish-next-step";
import {
  localizeTeamBlueprintError,
  teamDefinitionConflictCode,
} from "./team-blueprints-panel-utils";
import { useTeamBlueprintQuickCreate } from "./use-team-blueprint-quick-create";
import { useTeamBlueprintReferenceOptions } from "./use-team-blueprint-reference-options";

type EditorMode = "create" | "edit" | null;

/** Load a definition config as an editable draft, keeping legacy mapping consistent. */
function draftFromDefinition(definition: RuntimeTeamDefinition): TeamBlueprintConfig {
  return createTeamBlueprintDraft(
    definition.config as Partial<TeamBlueprintConfig>,
    { fallbackName: definition.name },
  );
}

export function TeamBlueprintsPanel({ className }: { className?: string }) {
  const { t } = useTranslation("workspace");
  const translate = useCallback((key: string) => String(t(key as never)), [t]);
  const [definitions, setDefinitions] = useState<RuntimeTeamDefinition[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [definition, setDefinition] = useState<RuntimeTeamDefinition | null>(null);
  const [revision, setRevision] = useState<RuntimeTeamDefinitionVersion | null>(null);
  const [config, setConfig] = useState<TeamBlueprintConfig>(() => createTeamBlueprintDraft());
  const [validation, setValidation] = useState<TeamBlueprintValidationReport | null>(null);
  const [capabilities, setCapabilities] = useState<RuntimeTeamDefinitionCapabilities>({});
  const [mode, setMode] = useState<EditorMode>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isLoadingDetails, setIsLoadingDetails] = useState(false);
  const [isBusy, setIsBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [isStale, setIsStale] = useState(false);
  /** 发布成功后的「下一步」上下文：只在当前模板上展示编译入口。 */
  const [publishedNext, setPublishedNext] = useState<{ id: string; version: number } | null>(null);
  const catalogController = useRef<AbortController | null>(null);
  const detailsController = useRef<AbortController | null>(null);
  const sequence = useRef(0);
  const selectedIdRef = useRef(selectedId);
  selectedIdRef.current = selectedId;

  const refreshCatalog = useCallback(async () => {
    catalogController.current?.abort();
    const controller = new AbortController();
    catalogController.current = controller;
    const current = sequence.current + 1;
    sequence.current = current;
    setIsRefreshing(true);
    setError(null);
    try {
      const response = await listRuntimeTeamDefinitions({ signal: controller.signal });
      if (controller.signal.aborted || sequence.current !== current) return;
      setDefinitions(response.definitions ?? []);
      setCapabilities(response.capabilities ?? {});
      if (selectedIdRef.current && !response.definitions.some((item) => item.id === selectedIdRef.current)) {
        setSelectedId(null);
        setDefinition(null);
        setMode(null);
      }
    } catch (loadError) {
      if (!controller.signal.aborted && sequence.current === current) {
        setError(localizeTeamBlueprintError(loadError, translate("panels.teamsPanels.blueprints.loadFailed"), translate));
      }
    } finally {
      if (!controller.signal.aborted && sequence.current === current) {
        setIsLoading(false);
        setIsRefreshing(false);
      }
    }
  }, [translate]);

  const { loadReferences, memberBindings, profileOptions, referenceError, workflowOptions } =
    useTeamBlueprintReferenceOptions(translate);
  const quickCreate = useTeamBlueprintQuickCreate({
    config,
    loadReferences: () => loadReferences(),
    onConfigChange: (next) => {
      setConfig(next);
      setValidation(null);
      setStatus(null);
    },
  });

  useEffect(() => {
    void refreshCatalog();
  }, [refreshCatalog]);

  useEffect(() => {
    if (!selectedId) return;
    detailsController.current?.abort();
    const controller = new AbortController();
    detailsController.current = controller;
    setDefinition(null);
    setRevision(null);
    setValidation(null);
    setIsLoadingDetails(true);
    setError(null);
    void getRuntimeTeamDefinition(selectedId, { signal: controller.signal }).then(async (response) => {
      if (controller.signal.aborted || selectedIdRef.current !== selectedId) return;
      if (response.definition.id !== selectedId) {
        throw new Error(translate("panels.teamsPanels.blueprints.invalidDetailsResponse"));
      }
      setDefinition(response.definition);
      setConfig(
        draftFromDefinition(response.definition),
      );
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      if (response.definition.published_version && response.capabilities?.definition_version_read === "supported") {
        try {
          const versionResponse = await getRuntimeTeamDefinitionVersion(
            selectedId,
            response.definition.published_version,
            { signal: controller.signal },
          );
          if (!controller.signal.aborted && selectedIdRef.current === selectedId) {
            setRevision(versionResponse.revision);
            setCapabilities((current) => ({ ...current, ...(versionResponse.capabilities ?? {}) }));
          }
        } catch (versionError) {
          if (!controller.signal.aborted) {
            setError(localizeTeamBlueprintError(versionError, translate("panels.teamsPanels.blueprints.loadVersionFailed"), translate));
          }
        }
      }
    }).catch((loadError) => {
      if (!controller.signal.aborted && selectedIdRef.current === selectedId) {
        setError(localizeTeamBlueprintError(loadError, translate("panels.teamsPanels.blueprints.loadDetailsFailed"), translate));
      }
    }).finally(() => {
      if (!controller.signal.aborted && selectedIdRef.current === selectedId) setIsLoadingDetails(false);
    });
    return () => controller.abort();
  }, [selectedId, translate]);


  function beginCreate() {
    detailsController.current?.abort();
    setSelectedId(null);
    setDefinition(null);
    setRevision(null);
    setConfig(createTeamBlueprintDraft());
    setValidation(null);
    setError(null);
    setStatus(null);
    setIsStale(false);
    setMode("create");
  }

  // 列表只负责「选中并展示只读概览」；进入编辑态是用户显式的第二步动作。
  function selectDefinition(id: string) {
    if (id === selectedId) return;
    detailsController.current?.abort();
    setSelectedId(id);
    setDefinition(null);
    setRevision(null);
    setValidation(null);
    setError(null);
    setStatus(null);
    setIsStale(false);
    setMode(null);
  }

  function openEditor() {
    if (!definition) return;
    setError(null);
    setStatus(null);
    setValidation(null);
    setConfig(draftFromDefinition(definition));
    setMode("edit");
  }

  function closeEditor() {
    setMode(null);
    setError(null);
    setStatus(null);
  }

  function cancelEditor() {
    detailsController.current?.abort();
    setSelectedId(null);
    setDefinition(null);
    setRevision(null);
    setValidation(null);
    setError(null);
    setStatus(null);
    setIsStale(false);
    setMode(null);
  }

  async function reloadLatest() {
    if (!selectedId || isBusy) return;
    setIsBusy(true);
    setError(null);
    try {
      const response = await getRuntimeTeamDefinition(selectedId);
      if (response.definition.id !== selectedId) {
        throw new Error(translate("panels.teamsPanels.blueprints.invalidDetailsResponse"));
      }
      setDefinition(response.definition);
      setConfig(
        draftFromDefinition(response.definition),
      );
      setValidation(null);
      setIsStale(false);
      setStatus(translate("panels.teamsPanels.blueprints.reloaded"));
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
    } catch (reloadError) {
      setError(localizeTeamBlueprintError(reloadError, translate("panels.teamsPanels.blueprints.loadDetailsFailed"), translate));
    } finally {
      setIsBusy(false);
    }
  }

  async function handleSave(nextConfig: TeamBlueprintConfig) {
    if (isBusy) return;
    setIsBusy(true);
    setError(null);
    setStatus(null);
    setIsStale(false);
    const requestConfig = nextConfig as unknown as RuntimeTeamProductConfig;
    try {
      const response = mode === "create"
        ? await createRuntimeTeamDefinition({
            name: nextConfig.name.trim(),
            description: nextConfig.description,
            config: requestConfig,
          })
        : definition
          ? await updateRuntimeTeamDefinition(definition.id, {
              expected_version: definition.version,
              name: nextConfig.name.trim(),
              description: nextConfig.description,
              config: requestConfig,
            })
          : null;
      if (!response) throw new Error(translate("panels.teamsPanels.blueprints.noSelection"));
      setDefinition(response.definition);
      setSelectedId(response.definition.id);
      setConfig(
        draftFromDefinition(response.definition),
      );
      setValidation(null);
      setRevision(null);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      // 新建成功后回到只读概览（弹层关闭），编辑保存后保持在弹层内继续操作。
      setMode(mode === "create" ? null : "edit");
      setStatus(translate("panels.teamsPanels.blueprints.saveSucceeded"));
      await refreshCatalog();
    } catch (saveError) {
      setError(localizeTeamBlueprintError(saveError, translate("panels.teamsPanels.blueprints.saveFailed"), translate));
      setIsStale(isRuntimeApiErrorCode(saveError, teamDefinitionConflictCode));
    } finally {
      setIsBusy(false);
    }
  }

  async function handleValidate() {
    if (!definition || isBusy) return;
    setIsBusy(true);
    setError(null);
    setStatus(null);
    try {
      const response = await validateRuntimeTeamDefinition(definition.id, {
        expected_version: definition.version,
      });
      setValidation(response.validation);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      setStatus(translate(
        response.validation.valid
          ? "panels.teamsPanels.blueprints.validationSucceeded"
          : "panels.teamsPanels.blueprints.validationFailed",
      ));
    } catch (validationError) {
      setError(localizeTeamBlueprintError(validationError, translate("panels.teamsPanels.blueprints.validateFailed"), translate));
      setIsStale(isRuntimeApiErrorCode(validationError, teamDefinitionConflictCode));
    } finally {
      setIsBusy(false);
    }
  }

  async function handlePublish() {
    if (
      !definition ||
      isBusy ||
      validation?.valid !== true ||
      validation.version !== definition.version
    ) return;
    setIsBusy(true);
    setError(null);
    setStatus(null);
    try {
      const response = await publishRuntimeTeamDefinition(definition.id, {
        expected_version: definition.version,
      });
      setDefinition(response.definition);
      setConfig(
        draftFromDefinition(response.definition),
      );
      setRevision(response.revision);
      setValidation(null);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      setStatus(translate("panels.teamsPanels.blueprints.publishSucceeded").replace(
        "{{version}}",
        String(response.version),
      ));
      setPublishedNext({ id: response.definition.id, version: response.version });
      await refreshCatalog();
    } catch (publishError) {
      setError(localizeTeamBlueprintError(publishError, translate("panels.teamsPanels.blueprints.publishFailed"), translate));
      setIsStale(isRuntimeApiErrorCode(publishError, teamDefinitionConflictCode));
    } finally {
      setIsBusy(false);
    }
  }

  async function handleArchive() {
    if (!definition || isBusy || capabilities.definition_archive !== "supported") return;
    if (typeof window !== "undefined" && !window.confirm(translate("panels.teamsPanels.blueprints.archiveConfirm"))) return;
    setIsBusy(true);
    setError(null);
    setStatus(null);
    try {
      await archiveRuntimeTeamDefinition(definition.id);
      setDefinition({ ...definition, status: "archived" });
      setValidation(null);
      setStatus(translate("panels.teamsPanels.blueprints.archiveSucceeded"));
      await refreshCatalog();
    } catch (archiveError) {
      setError(localizeTeamBlueprintError(archiveError, translate("panels.teamsPanels.blueprints.archiveFailed"), translate));
    } finally {
      setIsBusy(false);
    }
  }

  const canCreate = capabilities.definition_create === "supported";
  const canEdit = capabilities.definition_update === "supported";
  const editorMode = mode === "create"
    ? "create"
    : definition?.status === "draft"
      ? "edit"
      : "view";
  const publishReady = Boolean(
    definition && validation?.valid === true && validation.version === definition.version,
  );


  return (
    <section className={cn("space-y-3", className)}>
      <header className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {translate("panels.teamsPanels.blueprints.eyebrow")}
          </div>
          <h2 className="mt-1 text-base font-semibold text-foreground">
            {translate("panels.teamsPanels.blueprints.title")}
          </h2>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {translate("panels.teamsPanels.blueprints.description")}
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button
            aria-label={translate("panels.teamsPanels.blueprints.refresh")}
            className="min-h-11"
            disabled={isRefreshing}
            size="sm"
            variant="ghost"
            onClick={() => void refreshCatalog()}
          >
            <RefreshCcwIcon aria-hidden="true" className={cn(isRefreshing && "animate-spin")} size={14} />
            {translate("panels.teamsPanels.blueprints.refresh")}
          </Button>
          {canCreate ? (
            <Button className="min-h-11" size="sm" onClick={beginCreate}>
              <PlusIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.blueprints.actions.create")}
            </Button>
          ) : (
            <p className="max-w-xs self-center text-xs leading-5 text-muted-foreground" role="note">
              {translate("panels.teamsPanels.blueprints.createUnsupported")}
            </p>
          )}
        </div>
      </header>

      {error && !definition ? (
        <div className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground" role="alert">
          {error}
        </div>
      ) : null}
      {referenceError ? (
        <p className="rounded-card border border-border bg-surface-softer px-3 py-2 text-xs leading-5 text-muted-foreground" role="status">
          {referenceError}
        </p>
      ) : null}
      {publishedNext && definition && publishedNext.id === definition.id ? (
        <TeamBlueprintsPublishNextStep
          definitionId={publishedNext.id}
          version={publishedNext.version}
        />
      ) : null}

      <div className="grid gap-3 xl:grid-cols-[minmax(16rem,0.75fr)_minmax(0,1.7fr)]">
        <TeamBlueprintsCatalog
          definitions={definitions}
          error={error}
          isLoading={isLoading}
          selectedId={selectedId}
          onSelect={selectDefinition}
          translate={translate}
        />

        <div className="min-w-0 space-y-3">
          {selectedId && isLoadingDetails ? (
            <p className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 text-sm text-muted-foreground" role="status">
              {translate("panels.teamsPanels.blueprints.loadingDetails")}
            </p>
          ) : definition ? (
            <TeamBlueprintDetailSummary
              canEdit={canEdit}
              config={config}
              definition={definition}
              error={error}
              isBusy={isBusy}
              isLegacy={isLegacyTeamBlueprintConfig(definition.config)}
              isStale={isStale}
              revision={revision}
              translate={translate}
              onEdit={openEditor}
              onReloadLatest={() => void reloadLatest()}
            />
          ) : selectedId ? (
            <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 text-sm text-muted-foreground">
              {error ?? translate("panels.teamsPanels.blueprints.loadDetailsFailed")}
            </div>
          ) : (
            <div className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-3.5 py-6 text-center">
              <h3 className="text-sm font-semibold text-foreground">
                {translate("panels.teamsPanels.blueprints.noSelection")}
              </h3>
              <p className="mx-auto mt-1 max-w-xl text-xs leading-5 text-muted-foreground">
                {translate("panels.teamsPanels.blueprints.noSelectionHint")}
              </p>
            </div>
          )}
        </div>
      </div>

      <TeamBlueprintEditorDialogs
        capabilities={capabilities}
        config={config}
        definition={definition}
        editorMode={editorMode}
        error={error}
        isBusy={isBusy}
        mode={mode}
        profileOptions={profileOptions}
        memberBindings={memberBindings}
        onCreateMemberBinding={() => loadReferences()}
        publishReady={publishReady}
        revision={revision}
        status={status}
        translate={translate}
        validation={validation}
        workflowOptions={workflowOptions}
        onArchive={() => void handleArchive()}
        onChange={(next) => {
          setConfig(next);
          setValidation(null);
          setStatus(null);
        }}
        onCreateClose={cancelEditor}
        onCreateProfile={() => quickCreate.open("profile")}
        onCreateWorkflow={() => quickCreate.open("workflow")}
        onEditClose={closeEditor}
        onPublish={() => void handlePublish()}
        onSave={(next) => void handleSave(next)}
        onValidate={() => void handleValidate()}
      />
      {quickCreate.dialog}
    </section>
  );
}
