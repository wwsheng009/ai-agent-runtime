import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  archiveRuntimeTeamTemplate,
  createRuntimeTeamTemplate,
  getRuntimeTeamTemplate,
  getRuntimeTeamTemplateVersion,
  listRuntimeTeamTemplates,
  publishRuntimeTeamTemplate,
  updateRuntimeTeamTemplate,
  validateRuntimeTeamTemplate,
} from "@/api/runtime/teams";
import { isRuntimeApiErrorCode } from "@/api/runtime/shared";
import type {
  RuntimeTeamTemplateCapabilities,
  RuntimeTeamTemplate,
  RuntimeTeamTemplateVersion,
  RuntimeTeamProductConfig,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

import {
  createTeamTemplateDraft,
  createTeamTemplateDraftFromDefinition,
  isLegacyTeamTemplateConfig,
  type TeamTemplateConfig,
  type TeamTemplateValidationReport,
} from "./team-template-editor-state";
import { TeamTemplatesCatalog } from "./team-templates-catalog";
import { TeamTemplateComposerDialog } from "./team-template-composer-dialog";
import { TeamTemplateEditorDialogs } from "./team-templates-editor-dialogs";
import { TeamTemplateDetailSummary } from "./team-templates-detail-summary";
import { TeamTemplatesPanelHeader } from "./team-templates-panel-header";
import { TeamTemplatesPublishNextStep } from "./team-templates-publish-next-step";
import {
  localizeTeamTemplateError,
  teamTemplateConflictCode,
} from "./team-templates-panel-utils";
import { useTeamTemplateReferenceOptions } from "./use-team-template-reference-options";

type EditorMode = "create" | "edit" | null;

export function TeamTemplatesPanel({ className }: { className?: string }) {
  const { t } = useTranslation("workspace");
  const translate = useCallback((key: string) => String(t(key as never)), [t]);
  const [definitions, setDefinitions] = useState<RuntimeTeamTemplate[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [definition, setDefinition] = useState<RuntimeTeamTemplate | null>(null);
  const [revision, setRevision] = useState<RuntimeTeamTemplateVersion | null>(null);
  const [config, setConfig] = useState<TeamTemplateConfig>(() => createTeamTemplateDraft());
  const [validation, setValidation] = useState<TeamTemplateValidationReport | null>(null);
  const [capabilities, setCapabilities] = useState<RuntimeTeamTemplateCapabilities>({});
  const [mode, setMode] = useState<EditorMode>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isLoadingDetails, setIsLoadingDetails] = useState(false);
  const [isBusy, setIsBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [isStale, setIsStale] = useState(false);
  const [isComposerOpen, setIsComposerOpen] = useState(false);
  const [composerDefinition, setComposerDefinition] =
    useState<RuntimeTeamTemplate | null>(null);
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
      const response = await listRuntimeTeamTemplates({ signal: controller.signal });
      if (controller.signal.aborted || sequence.current !== current) return;
      setDefinitions(response.templates ?? []);
      setCapabilities(response.capabilities ?? {});
      if (selectedIdRef.current && !response.templates.some((item) => item.id === selectedIdRef.current)) {
        setSelectedId(null);
        setDefinition(null);
        setMode(null);
      }
    } catch (loadError) {
      if (!controller.signal.aborted && sequence.current === current) {
        setError(localizeTeamTemplateError(loadError, translate("panels.teamsPanels.templates.loadFailed"), translate));
      }
    } finally {
      if (!controller.signal.aborted && sequence.current === current) {
        setIsLoading(false);
        setIsRefreshing(false);
      }
    }
  }, [translate]);

  const {
    loadReferences,
    memberBindings,
    rolePresets,
    agentDefinitionNames,
    loadAgentDefinition,
    referenceError,
  } = useTeamTemplateReferenceOptions(translate);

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
    void getRuntimeTeamTemplate(selectedId, { signal: controller.signal }).then(async (response) => {
      if (controller.signal.aborted || selectedIdRef.current !== selectedId) return;
      if (response.template.id !== selectedId) {
        throw new Error(translate("panels.teamsPanels.templates.invalidDetailsResponse"));
      }
      setDefinition(response.template);
      setConfig(
        createTeamTemplateDraftFromDefinition(response.template),
      );
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      if (response.template.published_version && response.capabilities?.template_version_read === "supported") {
        try {
          const versionResponse = await getRuntimeTeamTemplateVersion(
            selectedId,
            response.template.published_version,
            { signal: controller.signal },
          );
          if (!controller.signal.aborted && selectedIdRef.current === selectedId) {
            setRevision(versionResponse.revision);
            setCapabilities((current) => ({ ...current, ...(versionResponse.capabilities ?? {}) }));
          }
        } catch (versionError) {
          if (!controller.signal.aborted) {
            setError(localizeTeamTemplateError(versionError, translate("panels.teamsPanels.templates.loadVersionFailed"), translate));
          }
        }
      }
    }).catch((loadError) => {
      if (!controller.signal.aborted && selectedIdRef.current === selectedId) {
        setError(localizeTeamTemplateError(loadError, translate("panels.teamsPanels.templates.loadDetailsFailed"), translate));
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
    setConfig(createTeamTemplateDraft());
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
    setConfig(createTeamTemplateDraftFromDefinition(definition));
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

  function openComposer(target: RuntimeTeamTemplate | null) {
    setComposerDefinition(target);
    setIsComposerOpen(true);
  }

  function closeComposer() {
    setIsComposerOpen(false);
    setComposerDefinition(null);
  }

  function handleComposerApply(nextConfig: TeamTemplateConfig) {
    const target = composerDefinition;
    closeComposer();
    if (target) {
      if (!definition || definition.id !== target.id) return;
      setConfig(nextConfig);
      setValidation(null);
      setError(null);
      setIsStale(false);
      setStatus(translate("panels.teamsPanels.templates.composer.appliedNotice"));
      setMode("edit");
      return;
    }
    detailsController.current?.abort();
    setSelectedId(null);
    setDefinition(null);
    setRevision(null);
    setConfig(nextConfig);
    setValidation(null);
    setError(null);
    setIsStale(false);
    setStatus(translate("panels.teamsPanels.templates.composer.appliedNotice"));
    setMode("create");
  }

  async function reloadLatest() {
    if (!selectedId || isBusy) return;
    setIsBusy(true);
    setError(null);
    try {
      const response = await getRuntimeTeamTemplate(selectedId);
      if (response.template.id !== selectedId) {
        throw new Error(translate("panels.teamsPanels.templates.invalidDetailsResponse"));
      }
      setDefinition(response.template);
      setConfig(
        createTeamTemplateDraftFromDefinition(response.template),
      );
      setValidation(null);
      setIsStale(false);
      setStatus(translate("panels.teamsPanels.templates.reloaded"));
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
    } catch (reloadError) {
      setError(localizeTeamTemplateError(reloadError, translate("panels.teamsPanels.templates.loadDetailsFailed"), translate));
    } finally {
      setIsBusy(false);
    }
  }

  async function handleSave(nextConfig: TeamTemplateConfig) {
    if (isBusy) return;
    setIsBusy(true);
    setError(null);
    setStatus(null);
    setIsStale(false);
    const requestConfig = nextConfig as unknown as RuntimeTeamProductConfig;
    try {
      const response = mode === "create"
        ? await createRuntimeTeamTemplate({
            name: nextConfig.name.trim(),
            description: nextConfig.description,
            config: requestConfig,
          })
        : definition
          ? await updateRuntimeTeamTemplate(definition.id, {
              expected_version: definition.version,
              name: nextConfig.name.trim(),
              description: nextConfig.description,
              config: requestConfig,
            })
          : null;
      if (!response) throw new Error(translate("panels.teamsPanels.templates.noSelection"));
      setDefinition(response.template);
      setSelectedId(response.template.id);
      setConfig(
        createTeamTemplateDraftFromDefinition(response.template),
      );
      setValidation(null);
      setRevision(null);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      // 新建成功后回到只读概览（弹层关闭），编辑保存后保持在弹层内继续操作。
      setMode(mode === "create" ? null : "edit");
      setStatus(translate("panels.teamsPanels.templates.saveSucceeded"));
      await refreshCatalog();
    } catch (saveError) {
      setError(localizeTeamTemplateError(saveError, translate("panels.teamsPanels.templates.saveFailed"), translate));
      setIsStale(isRuntimeApiErrorCode(saveError, teamTemplateConflictCode));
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
      const response = await validateRuntimeTeamTemplate(definition.id, {
        expected_version: definition.version,
      });
      setValidation(response.validation);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      setStatus(translate(
        response.validation.valid
          ? "panels.teamsPanels.templates.validationSucceeded"
          : "panels.teamsPanels.templates.validationFailed",
      ));
    } catch (validationError) {
      setError(localizeTeamTemplateError(validationError, translate("panels.teamsPanels.templates.validateFailed"), translate));
      setIsStale(isRuntimeApiErrorCode(validationError, teamTemplateConflictCode));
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
      const response = await publishRuntimeTeamTemplate(definition.id, {
        expected_version: definition.version,
      });
      setDefinition(response.template);
      setConfig(
        createTeamTemplateDraftFromDefinition(response.template),
      );
      setRevision(response.revision);
      setValidation(null);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      setStatus(translate("panels.teamsPanels.templates.publishSucceeded").replace(
        "{{version}}",
        String(response.version),
      ));
      setPublishedNext({ id: response.template.id, version: response.version });
      await refreshCatalog();
    } catch (publishError) {
      setError(localizeTeamTemplateError(publishError, translate("panels.teamsPanels.templates.publishFailed"), translate));
      setIsStale(isRuntimeApiErrorCode(publishError, teamTemplateConflictCode));
    } finally {
      setIsBusy(false);
    }
  }

  async function handleArchive() {
    if (!definition || isBusy || capabilities.template_archive !== "supported") return;
    if (typeof window !== "undefined" && !window.confirm(translate("panels.teamsPanels.templates.archiveConfirm"))) return;
    setIsBusy(true);
    setError(null);
    setStatus(null);
    try {
      await archiveRuntimeTeamTemplate(definition.id);
      setDefinition({ ...definition, status: "archived" });
      setValidation(null);
      setStatus(translate("panels.teamsPanels.templates.archiveSucceeded"));
      await refreshCatalog();
    } catch (archiveError) {
      setError(localizeTeamTemplateError(archiveError, translate("panels.teamsPanels.templates.archiveFailed"), translate));
    } finally {
      setIsBusy(false);
    }
  }

  const canCreate = capabilities.template_create === "supported";
  const canEdit = capabilities.template_update === "supported";
  const canCompose = capabilities.template_compose === "supported";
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
      <TeamTemplatesPanelHeader
        canCompose={canCompose}
        canCreate={canCreate}
        isRefreshing={isRefreshing}
        translate={translate}
        onComposeNew={() => openComposer(null)}
        onCreate={beginCreate}
        onRefresh={() => void refreshCatalog()}
      />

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
        <TeamTemplatesPublishNextStep version={publishedNext.version} />
      ) : null}

      <div className="grid gap-3 xl:grid-cols-[minmax(16rem,0.75fr)_minmax(0,1.7fr)]">
        <TeamTemplatesCatalog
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
              {translate("panels.teamsPanels.templates.loadingDetails")}
            </p>
          ) : definition ? (
            <TeamTemplateDetailSummary
              canEdit={canEdit}
              canCompose={
                canEdit &&
                canCompose &&
                definition.status === "draft"
              }
              config={config}
              definition={definition}
              error={error}
              isBusy={isBusy}
              isLegacy={isLegacyTeamTemplateConfig(definition.config)}
              isStale={isStale}
              revision={revision}
              translate={translate}
              onCompose={() => openComposer(definition)}
              onEdit={openEditor}
              onReloadLatest={() => void reloadLatest()}
            />
          ) : selectedId ? (
            <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 text-sm text-muted-foreground">
              {error ?? translate("panels.teamsPanels.templates.loadDetailsFailed")}
            </div>
          ) : (
            <div className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-3.5 py-6 text-center">
              <h3 className="text-sm font-semibold text-foreground">
                {translate("panels.teamsPanels.templates.noSelection")}
              </h3>
              <p className="mx-auto mt-1 max-w-xl text-xs leading-5 text-muted-foreground">
                {translate("panels.teamsPanels.templates.noSelectionHint")}
              </p>
            </div>
          )}
        </div>
      </div>

      <TeamTemplateEditorDialogs
        capabilities={capabilities}
        config={config}
        definition={definition}
        editorMode={editorMode}
        error={error}
        isBusy={isBusy}
        mode={mode}
        rolePresets={rolePresets}
        agentDefinitionNames={agentDefinitionNames}
        memberBindings={memberBindings}
        onCreateMemberBinding={() => loadReferences()}
        onLoadAgentDefinition={loadAgentDefinition}
        publishReady={publishReady}
        revision={revision}
        status={status}
        translate={translate}
        validation={validation}
        onArchive={() => void handleArchive()}
        onChange={(next) => {
          setConfig(next);
          setValidation(null);
          setStatus(null);
        }}
        onCreateClose={cancelEditor}
        onEditClose={closeEditor}
        onPublish={() => void handlePublish()}
        onSave={(next) => void handleSave(next)}
        onValidate={() => void handleValidate()}
      />
      {isComposerOpen ? (
        <TeamTemplateComposerDialog
          definition={composerDefinition}
          onApply={handleComposerApply}
          onClose={closeComposer}
        />
      ) : null}
    </section>
  );
}
