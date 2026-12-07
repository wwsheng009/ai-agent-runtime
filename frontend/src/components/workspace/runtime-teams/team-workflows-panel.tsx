import { ArchiveIcon, LoaderCircleIcon, RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  archiveRuntimeTeamWorkflow,
  getRuntimeTeamWorkflow,
  getRuntimeTeamWorkflowVersion,
  listRuntimeTeamWorkflowVersions,
  listRuntimeTeamWorkflows,
} from "@/api/runtime/teams";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamWorkflow,
  RuntimeTeamWorkflowVersion,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

import { TeamFormDialog } from "./team-form-dialog";
import {
  WorkflowCatalog,
  WorkflowDetailsView,
  type TeamWorkflowDetails,
} from "./team-workflows-panel-content";
import { TeamWorkflowEditorPanel } from "./team-workflow-editor-panel";

function getErrorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

export function TeamWorkflowsPanel({ className }: { className?: string }) {
  const { t } = useTranslation("workspace");
  const [workflows, setWorkflows] = useState<RuntimeTeamWorkflow[]>([]);
  const [selectedWorkflowId, setSelectedWorkflowId] = useState<string | null>(
    null,
  );
  const [details, setDetails] = useState<TeamWorkflowDetails | null>(null);
  const [selectedVersion, setSelectedVersion] = useState<number | null>(null);
  const [selectedVersionDetails, setSelectedVersionDetails] =
    useState<RuntimeTeamWorkflowVersion | null>(null);
  const [catalogCapabilities, setCatalogCapabilities] = useState<
    RuntimeTeamProductCapabilities | undefined
  >(undefined);
  const [editorMode, setEditorMode] = useState<
    "create" | "edit" | "clone" | null
  >(null);
  const [isLoading, setIsLoading] = useState(true);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isLoadingDetails, setIsLoadingDetails] = useState(false);
  const [isLoadingVersion, setIsLoadingVersion] = useState(false);
  const [isArchiving, setIsArchiving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [versionError, setVersionError] = useState<string | null>(null);
  const selectedWorkflowIdRef = useRef(selectedWorkflowId);
  const catalogSequence = useRef(0);
  const detailsSequence = useRef(0);
  const [detailsReloadToken, setDetailsReloadToken] = useState(0);
  const versionSequence = useRef(0);
  const catalogController = useRef<AbortController | null>(null);
  const versionController = useRef<AbortController | null>(null);
  selectedWorkflowIdRef.current = selectedWorkflowId;

  const refreshCatalog = useCallback(async () => {
    catalogController.current?.abort();
    const controller = new AbortController();
    catalogController.current = controller;
    const sequence = catalogSequence.current + 1;
    catalogSequence.current = sequence;
    setIsRefreshing(true);
    setError(null);
    try {
      const response = await listRuntimeTeamWorkflows({
        signal: controller.signal,
      });
      if (controller.signal.aborted || catalogSequence.current !== sequence) {
        return;
      }
      const nextWorkflows = response.workflows ?? [];
      setWorkflows(nextWorkflows);
      setCatalogCapabilities(response.capabilities);
      if (
        selectedWorkflowIdRef.current &&
        !nextWorkflows.some(
          (workflow) => workflow.id === selectedWorkflowIdRef.current,
        )
      ) {
        setSelectedWorkflowId(null);
      }
    } catch (loadError) {
      if (!controller.signal.aborted && catalogSequence.current === sequence) {
        setError(
          getErrorMessage(
            loadError,
            t("panels.teamsPanels.workflows.loadFailed"),
          ),
        );
      }
    } finally {
      if (!controller.signal.aborted && catalogSequence.current === sequence) {
        setIsLoading(false);
        setIsRefreshing(false);
      }
    }
  }, [t]);

  useEffect(() => {
    void refreshCatalog();
    return () => {
      catalogSequence.current += 1;
      catalogController.current?.abort();
    };
  }, [refreshCatalog]);

  useEffect(() => {
    if (!selectedWorkflowId) {
      detailsSequence.current += 1;
      versionSequence.current += 1;
      versionController.current?.abort();
      setDetails(null);
      setSelectedVersion(null);
      setSelectedVersionDetails(null);
      setIsLoadingDetails(false);
      setIsLoadingVersion(false);
      setVersionError(null);
      return;
    }

    const controller = new AbortController();
    const sequence = detailsSequence.current + 1;
    detailsSequence.current = sequence;
    setIsLoadingDetails(true);
    setError(null);
    setVersionError(null);
    setDetails(null);
    setSelectedVersion(null);
    setSelectedVersionDetails(null);
    versionController.current?.abort();

    void Promise.all([
      getRuntimeTeamWorkflow(selectedWorkflowId, {
        signal: controller.signal,
      }),
      listRuntimeTeamWorkflowVersions(selectedWorkflowId, {
        signal: controller.signal,
      }),
    ])
      .then(([workflowResponse, versionsResponse]) => {
        if (controller.signal.aborted || detailsSequence.current !== sequence) {
          return;
        }
        const workflow = workflowResponse.workflow;
        const version = workflowResponse.version;
        if (
          workflow.id !== selectedWorkflowId ||
          version.workflow_id !== selectedWorkflowId ||
          version.version !== workflow.latest_version
        ) {
          throw new Error(
            t("panels.teamsPanels.workflows.invalidDetailsResponse"),
          );
        }
        const versions = [...(versionsResponse.versions ?? [])].sort(
          (left, right) => right.version - left.version,
        );
        if (
          versionsResponse.workflow_id !== selectedWorkflowId ||
          !versions.some((entry) => entry.version === version.version)
        ) {
          throw new Error(
            t("panels.teamsPanels.workflows.invalidVersionsResponse"),
          );
        }
        setDetails({
          capabilities:
            workflowResponse.capabilities || versionsResponse.capabilities
              ? {
                  ...versionsResponse.capabilities,
                  ...workflowResponse.capabilities,
                }
              : undefined,
          workflow,
          version,
          versions,
        });
        setSelectedVersion(version.version);
        setSelectedVersionDetails(version);
      })
      .catch((loadError) => {
        if (
          !controller.signal.aborted &&
          detailsSequence.current === sequence
        ) {
          setError(
            getErrorMessage(
              loadError,
              t("panels.teamsPanels.workflows.loadDetailsFailed"),
            ),
          );
        }
      })
      .finally(() => {
        if (
          !controller.signal.aborted &&
          detailsSequence.current === sequence
        ) {
          setIsLoadingDetails(false);
        }
      });

    return () => {
      controller.abort();
      versionSequence.current += 1;
      versionController.current?.abort();
    };
  }, [detailsReloadToken, selectedWorkflowId, t]);

  function selectWorkflow(workflowId: string) {
    if (workflowId === selectedWorkflowId) {
      return;
    }
    detailsSequence.current += 1;
    versionSequence.current += 1;
    versionController.current?.abort();
    setEditorMode(null);
    setSelectedWorkflowId(workflowId);
    setDetails(null);
    setSelectedVersion(null);
    setSelectedVersionDetails(null);
    setVersionError(null);
    setError(null);
  }

  function clearSelection() {
    detailsSequence.current += 1;
    versionSequence.current += 1;
    versionController.current?.abort();
    setSelectedWorkflowId(null);
    setDetails(null);
    setSelectedVersion(null);
    setSelectedVersionDetails(null);
    setIsLoadingVersion(false);
    setVersionError(null);
    setEditorMode(null);
    setError(null);
  }

  function beginCreate() {
    detailsSequence.current += 1;
    versionSequence.current += 1;
    versionController.current?.abort();
    setSelectedWorkflowId(null);
    setDetails(null);
    setSelectedVersion(null);
    setSelectedVersionDetails(null);
    setVersionError(null);
    setError(null);
    setEditorMode("create");
  }

  function handleEditorChanged(workflowId: string | null) {
    setEditorMode(null);
    setError(null);
    setVersionError(null);
    if (workflowId) {
      setSelectedWorkflowId(workflowId);
      setDetailsReloadToken((token) => token + 1);
    }
    void refreshCatalog();
  }

  async function archiveSelectedWorkflow() {
    const workflow = workflows.find((entry) => entry.id === selectedWorkflowId);
    if (
      !workflow ||
      workflow.status === "archived" ||
      details?.capabilities?.workflow_archive !== "supported" ||
      isArchiving
    ) {
      return;
    }
    if (
      typeof window !== "undefined" &&
      !window.confirm(t("panels.teamsPanels.workflows.editor.archiveConfirm"))
    ) {
      return;
    }
    setIsArchiving(true);
    setError(null);
    try {
      await archiveRuntimeTeamWorkflow(workflow.id);
      clearSelection();
      await refreshCatalog();
    } catch (archiveError) {
      setError(
        getErrorMessage(
          archiveError,
          t("panels.teamsPanels.workflows.editor.archiveFailed"),
        ),
      );
    } finally {
      setIsArchiving(false);
    }
  }

  async function inspectVersion(versionNumber: number) {
    const workflowId = details?.workflow.id;
    if (!workflowId || !Number.isInteger(versionNumber) || versionNumber <= 0) {
      return;
    }
    if (versionNumber === details.version.version) {
      versionController.current?.abort();
      versionSequence.current += 1;
      setSelectedVersion(versionNumber);
      setSelectedVersionDetails(details.version);
      setIsLoadingVersion(false);
      setVersionError(null);
      return;
    }

    versionController.current?.abort();
    const controller = new AbortController();
    versionController.current = controller;
    const sequence = versionSequence.current + 1;
    versionSequence.current = sequence;
    setSelectedVersion(versionNumber);
    setSelectedVersionDetails(null);
    setIsLoadingVersion(true);
    setVersionError(null);
    try {
      const response = await getRuntimeTeamWorkflowVersion(
        workflowId,
        versionNumber,
        { signal: controller.signal },
      );
      if (controller.signal.aborted || versionSequence.current !== sequence) {
        return;
      }
      if (
        response.version.workflow_id !== workflowId ||
        response.version.version !== versionNumber
      ) {
        throw new Error(
          t("panels.teamsPanels.workflows.invalidVersionResponse"),
        );
      }
      setSelectedVersionDetails(response.version);
    } catch (loadError) {
      if (!controller.signal.aborted && versionSequence.current === sequence) {
        setVersionError(
          getErrorMessage(
            loadError,
            t("panels.teamsPanels.workflows.loadVersionFailed"),
          ),
        );
      }
    } finally {
      if (!controller.signal.aborted && versionSequence.current === sequence) {
        setIsLoadingVersion(false);
      }
    }
  }

  const selectedWorkflow = workflows.find(
    (workflow) => workflow.id === selectedWorkflowId,
  );
  const canCreateWorkflow =
    catalogCapabilities?.workflow_create === "supported";

  return (
    <section className={cn("space-y-3", className)}>
      <div className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {t("panels.teamsPanels.workflows.eyebrow")}
          </div>
          <h2 className="mt-1 text-base font-semibold text-foreground">
            {t("panels.teamsPanels.workflows.title")}
          </h2>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.workflows.description")}
          </p>
        </div>
        <Button
          aria-label={t("panels.teamsPanels.workflows.refresh")}
          className="min-h-11 min-w-11"
          disabled={isRefreshing}
          size="sm"
          variant="ghost"
          onClick={() => void refreshCatalog()}
        >
          <RefreshCcwIcon
            aria-hidden="true"
            className={cn(isRefreshing && "animate-spin")}
            size={14}
          />
          <span className="sr-only sm:not-sr-only">
            {t("panels.teamsPanels.workflows.refresh")}
          </span>
        </Button>
        {canCreateWorkflow ? (
          <Button
            className="min-h-11"
            size="sm"
            variant="secondary"
            onClick={beginCreate}
          >
            {t("panels.teamsPanels.workflows.editor.createAction")}
          </Button>
        ) : null}
      </div>

      {error ? (
        <div
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="alert"
        >
          {error}
        </div>
      ) : null}

      <div className="grid gap-3 xl:grid-cols-[minmax(15rem,0.38fr)_minmax(0,1fr)]">
        <WorkflowCatalog
          error={error}
          isLoading={isLoading}
          onSelect={selectWorkflow}
          selectedWorkflowId={selectedWorkflowId}
          workflows={workflows}
        />
        <div className="min-w-0">
          {isLoadingDetails ? (
            <div
              className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-4 text-sm text-muted-foreground"
              role="status"
            >
              <LoaderCircleIcon
                aria-hidden="true"
                className="mr-2 inline animate-spin"
                size={14}
              />
              {t("panels.teamsPanels.workflows.loadingDetails")}
            </div>
          ) : details && selectedWorkflow ? (
            <WorkflowDetailsView
              canArchive={
                details.capabilities?.workflow_archive === "supported"
              }
              canClone={details.capabilities?.workflow_clone === "supported"}
              canEdit={details.capabilities?.workflow_update === "supported"}
              details={details}
              isArchiving={isArchiving}
              isLoadingVersion={isLoadingVersion}
              onArchive={() => void archiveSelectedWorkflow()}
              onClear={clearSelection}
              onClone={() => setEditorMode("clone")}
              onEdit={() => setEditorMode("edit")}
              onInspectVersion={(version) => void inspectVersion(version)}
              selectedVersion={selectedVersion}
              selectedVersionDetails={selectedVersionDetails}
              versionError={versionError}
            />
          ) : selectedWorkflowId && error ? (
            <div
              className="rounded-panel-lg border border-accent-gold/25 bg-accent-gold/8 px-3.5 py-4 text-sm leading-6 text-muted-foreground"
              role="alert"
            >
              {error}
            </div>
          ) : (
            <div className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-3.5 py-8 text-center">
              <ArchiveIcon
                aria-hidden="true"
                className="mx-auto text-muted-foreground"
                size={20}
              />
              <p className="mt-2 text-sm font-medium text-foreground">
                {t("panels.teamsPanels.workflows.noSelection")}
              </p>
              <p className="mx-auto mt-1 max-w-md text-xs leading-5 text-muted-foreground">
                {t("panels.teamsPanels.workflows.noSelectionHint")}
              </p>
            </div>
          )}
        </div>
      </div>

      {editorMode ? (
        <TeamFormDialog
          label={t(
            editorMode === "create"
              ? "panels.teamsPanels.workflows.editor.createAction"
              : editorMode === "clone"
                ? "panels.teamsPanels.workflows.editor.cloneAction"
                : "panels.teamsPanels.workflows.editor.editAction",
          )}
          size="wide"
          onClose={() => setEditorMode(null)}
        >
          <TeamWorkflowEditorPanel
            capabilities={
              editorMode === "create" ? catalogCapabilities : details?.capabilities
            }
            mode={editorMode}
            onCancel={() => setEditorMode(null)}
            onChanged={handleEditorChanged}
            version={
              editorMode === "clone"
                ? (selectedVersionDetails ?? details?.version ?? null)
                : (details?.version ?? null)
            }
            workflow={editorMode === "create" ? null : (selectedWorkflow ?? null)}
          />
        </TeamFormDialog>
      ) : null}
    </section>
  );
}
