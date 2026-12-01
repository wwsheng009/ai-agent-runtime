import { PlusIcon, RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  archiveRuntimeTeamDefinition,
  createRuntimeTeamDefinition,
  getRuntimeTeamDefinition,
  getRuntimeTeamDefinitionVersion,
  listRuntimeTeamDefinitions,
  listRuntimeTeamProfiles,
  listRuntimeTeamWorkflows,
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

import { TeamBlueprintEditor } from "./team-blueprint-editor";
import {
  createTeamBlueprintDraft,
  type TeamBlueprintConfig,
  type TeamBlueprintReferenceOption,
  type TeamBlueprintValidationReport,
} from "./team-blueprint-editor-state";
import { TeamBlueprintsCatalog } from "./team-blueprints-catalog";
import { TeamBlueprintDetailHeader } from "./team-blueprints-detail-header";
import {
  buildTeamBlueprintProfileOptions,
  buildTeamBlueprintWorkflowOptions,
  getTeamBlueprintErrorMessage,
  teamDefinitionConflictCode,
} from "./team-blueprints-panel-utils";

type EditorMode = "create" | "edit" | null;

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
  const [profileOptions, setProfileOptions] = useState<TeamBlueprintReferenceOption[] | undefined>();
  const [workflowOptions, setWorkflowOptions] = useState<TeamBlueprintReferenceOption[] | undefined>();
  const [referenceError, setReferenceError] = useState<string | null>(null);
  const [mode, setMode] = useState<EditorMode>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isLoadingDetails, setIsLoadingDetails] = useState(false);
  const [isBusy, setIsBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [isStale, setIsStale] = useState(false);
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
        setError(getTeamBlueprintErrorMessage(loadError, translate("panels.teamsPanels.blueprints.loadFailed")));
      }
    } finally {
      if (!controller.signal.aborted && sequence.current === current) {
        setIsLoading(false);
        setIsRefreshing(false);
      }
    }
  }, [translate]);

  useEffect(() => {
    void refreshCatalog();
    const controller = new AbortController();
    void Promise.all([
      listRuntimeTeamProfiles({ signal: controller.signal }),
      listRuntimeTeamWorkflows({ signal: controller.signal }),
    ]).then(([profilesResponse, workflowsResponse]) => {
      if (controller.signal.aborted) return;
      setProfileOptions(buildTeamBlueprintProfileOptions(
        profilesResponse.profiles ?? [],
        (profilesResponse.built_in_profiles ?? []).map((profile) => ({
          version: profile.version,
          config: { profile_key: profile.config.profile_key, name: profile.config.name },
        })),
      ));
      setWorkflowOptions(buildTeamBlueprintWorkflowOptions(workflowsResponse.workflows ?? []));
      setReferenceError(null);
    }).catch((referenceLoadError) => {
      if (!controller.signal.aborted) {
        setReferenceError(getTeamBlueprintErrorMessage(referenceLoadError, translate("panels.teamsPanels.blueprints.referenceCatalogFailed")));
      }
    });
    return () => {
      controller.abort();
      catalogController.current?.abort();
      detailsController.current?.abort();
      sequence.current += 1;
    };
  }, [refreshCatalog, translate]);

  useEffect(() => {
    if (!selectedId || mode !== "edit") return;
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
      setConfig(createTeamBlueprintDraft(response.definition.config as Partial<TeamBlueprintConfig>));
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
            setError(getTeamBlueprintErrorMessage(versionError, translate("panels.teamsPanels.blueprints.loadVersionFailed")));
          }
        }
      }
    }).catch((loadError) => {
      if (!controller.signal.aborted && selectedIdRef.current === selectedId) {
        setError(getTeamBlueprintErrorMessage(loadError, translate("panels.teamsPanels.blueprints.loadDetailsFailed")));
      }
    }).finally(() => {
      if (!controller.signal.aborted && selectedIdRef.current === selectedId) setIsLoadingDetails(false);
    });
    return () => controller.abort();
  }, [mode, selectedId, translate]);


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

  function selectDefinition(id: string) {
    if (id === selectedId && mode === "edit") return;
    setSelectedId(id);
    setDefinition(null);
    setRevision(null);
    setValidation(null);
    setError(null);
    setStatus(null);
    setIsStale(false);
    setMode("edit");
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
      setConfig(createTeamBlueprintDraft(response.definition.config as Partial<TeamBlueprintConfig>));
      setValidation(null);
      setIsStale(false);
      setStatus(translate("panels.teamsPanels.blueprints.reloaded"));
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
    } catch (reloadError) {
      setError(getTeamBlueprintErrorMessage(reloadError, translate("panels.teamsPanels.blueprints.loadDetailsFailed")));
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
      setConfig(createTeamBlueprintDraft(response.definition.config as Partial<TeamBlueprintConfig>));
      setValidation(null);
      setRevision(null);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      setMode("edit");
      setStatus(translate("panels.teamsPanels.blueprints.saveSucceeded"));
      await refreshCatalog();
    } catch (saveError) {
      setError(getTeamBlueprintErrorMessage(saveError, translate("panels.teamsPanels.blueprints.saveFailed")));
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
      setError(getTeamBlueprintErrorMessage(validationError, translate("panels.teamsPanels.blueprints.validateFailed")));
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
      setConfig(createTeamBlueprintDraft(response.definition.config as Partial<TeamBlueprintConfig>));
      setRevision(response.revision);
      setValidation(null);
      setCapabilities((current) => ({ ...current, ...(response.capabilities ?? {}) }));
      setStatus(translate("panels.teamsPanels.blueprints.publishSucceeded").replace(
        "{{version}}",
        String(response.version),
      ));
      await refreshCatalog();
    } catch (publishError) {
      setError(getTeamBlueprintErrorMessage(publishError, translate("panels.teamsPanels.blueprints.publishFailed")));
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
      setError(getTeamBlueprintErrorMessage(archiveError, translate("panels.teamsPanels.blueprints.archiveFailed")));
    } finally {
      setIsBusy(false);
    }
  }

  const canCreate = capabilities.definition_create === "supported";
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

      {error && (mode === null || (!definition && !isLoadingDetails)) ? (
        <div className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground" role="alert">
          {error}
        </div>
      ) : null}
      {referenceError ? (
        <p className="rounded-card border border-border bg-surface-softer px-3 py-2 text-xs leading-5 text-muted-foreground" role="status">
          {referenceError}
        </p>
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
          {mode === "create" ? (
            <TeamBlueprintEditor
              capabilities={capabilities}
              config={config}
              definition={null}
              error={error}
              mode="create"
              busy={isBusy}
              status={status}
              validationFindings={[]}
              version={null}
              profileOptions={profileOptions}
              workflowOptions={workflowOptions}
              onChange={(next) => {
                setConfig(next);
                setValidation(null);
                setStatus(null);
              }}
              onSave={(next) => void handleSave(next)}
              onValidate={() => void handleValidate()}
              onPublish={() => void handlePublish()}
              onArchive={() => void handleArchive()}
              onCancel={cancelEditor}
            />
          ) : mode === "edit" && isLoadingDetails ? (
            <p className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 text-sm text-muted-foreground" role="status">
              {translate("panels.teamsPanels.blueprints.loadingDetails")}
            </p>
          ) : mode === "edit" && definition ? (
            <>
              <TeamBlueprintDetailHeader
                definition={definition}
                error={error}
                isBusy={isBusy}
                isStale={isStale}
                revision={revision}
                translate={translate}
                onReloadLatest={() => void reloadLatest()}
              />
              <TeamBlueprintEditor
                capabilities={capabilities}
                config={config}
                definition={definition}
                error={null}
                mode={editorMode}
                busy={isBusy}
                status={status}
                validation={validation}
                validationFindings={validation?.findings ?? []}
                version={revision ?? definition.version}
                profileOptions={profileOptions}
                workflowOptions={workflowOptions}
                publishReady={publishReady}
                onChange={(next) => {
                  setConfig(next);
                  setValidation(null);
                  setStatus(null);
                }}
                onSave={(next) => void handleSave(next)}
                onValidate={() => void handleValidate()}
                onPublish={() => void handlePublish()}
                onArchive={() => void handleArchive()}
                onCancel={cancelEditor}
              />
            </>
          ) : mode === "edit" ? (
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
    </section>
  );
}
