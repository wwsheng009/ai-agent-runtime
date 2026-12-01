import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  archiveRuntimeTeamWorkflow,
  cloneRuntimeTeamWorkflow,
  createRuntimeTeamWorkflow,
  publishRuntimeTeamWorkflow,
  updateRuntimeTeamWorkflow,
} from "@/api/runtime/teams";
import { isRuntimeApiErrorCode } from "@/api/runtime/shared";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamWorkflow,
  RuntimeTeamWorkflowConfig,
  RuntimeTeamWorkflowVersion,
} from "@/types/runtime";

import { TeamWorkflowEditorFields } from "./team-workflow-editor-fields";
import {
  createTeamWorkflowDraft,
  getWorkflowFieldId,
  validateTeamWorkflowConfig,
  type WorkflowValidationIssue,
} from "./team-workflow-editor-state";

type WorkflowEditorMode = "create" | "edit" | "clone";

function getErrorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

function cloneDraft(
  version: RuntimeTeamWorkflowVersion | null,
  workflow: RuntimeTeamWorkflow | null,
): RuntimeTeamWorkflowConfig {
  const config = createTeamWorkflowDraft(version?.config);
  if (!workflow) {
    return config;
  }
  const suffix = "-copy";
  const baseKey = workflow.workflow_key.slice(0, 64 - suffix.length);
  return {
    ...config,
    workflow_key: `${baseKey}${suffix}`,
    name: `${workflow.name} copy`.slice(0, 128),
  };
}

export function TeamWorkflowEditorPanel({
  capabilities,
  mode,
  onCancel,
  onChanged,
  version,
  workflow,
}: {
  capabilities?: RuntimeTeamProductCapabilities;
  mode: WorkflowEditorMode;
  onCancel: () => void;
  onChanged: (workflowId: string | null) => void;
  version: RuntimeTeamWorkflowVersion | null;
  workflow: RuntimeTeamWorkflow | null;
}) {
  const { t } = useTranslation("workspace");
  const translate = (key: string): string => String(t(key as never));
  const base = "panels.teamsPanels.workflows.editor";
  const [config, setConfig] = useState<RuntimeTeamWorkflowConfig>(() =>
    mode === "clone"
      ? cloneDraft(version, workflow)
      : createTeamWorkflowDraft(version?.config),
  );
  const [issues, setIssues] = useState<WorkflowValidationIssue[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [isStale, setIsStale] = useState(false);
  const [isBusy, setIsBusy] = useState(false);

  useEffect(() => {
    setConfig(
      mode === "clone"
        ? cloneDraft(version, workflow)
        : createTeamWorkflowDraft(version?.config),
    );
    setIssues([]);
    setError(null);
    setIsStale(false);
    // The selected resource IDs are the reset boundary. Parent polling may
    // recreate the payload objects without changing the resource being edited.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mode, version?.id, workflow?.id]);

  const isDraft = !workflow || workflow.status === "draft";
  const canCreate = capabilities?.workflow_create === "supported";
  const canUpdate = capabilities?.workflow_update === "supported";
  const canPublish = capabilities?.workflow_publish === "supported";
  const canArchive = capabilities?.workflow_archive === "supported";
  const canClone = capabilities?.workflow_clone === "supported";
  const formDisabled = isBusy || (mode === "edit" && !isDraft);

  function setValidationIssues(nextConfig: RuntimeTeamWorkflowConfig): boolean {
    const result = validateTeamWorkflowConfig(nextConfig);
    setConfig(result.config);
    setIssues(result.issues);
    if (result.issues.length > 0) {
      const first = result.issues[0];
      window.requestAnimationFrame(() => {
        document.getElementById(getWorkflowFieldId(first.path))?.focus();
      });
      return false;
    }
    return true;
  }

  async function runMutation(
    mutation: () => Promise<string | null>,
    fallback: string,
  ) {
    setError(null);
    setIsStale(false);
    setIsBusy(true);
    try {
      const workflowId = await mutation();
      onChanged(workflowId);
    } catch (mutationError) {
      setError(getErrorMessage(mutationError, fallback));
      setIsStale(
        isRuntimeApiErrorCode(mutationError, "TEAM_WORKFLOW_VERSION_CONFLICT"),
      );
    } finally {
      setIsBusy(false);
    }
  }

  function save() {
    if (!setValidationIssues(config)) {
      return;
    }
    const normalized = validateTeamWorkflowConfig(config).config;
    if (mode === "create") {
      void runMutation(
        async () => {
          const response = await createRuntimeTeamWorkflow({
            config: normalized,
          });
          return response.workflow.id;
        },
        translate(`${base}.createFailed`),
      );
      return;
    }
    if (!workflow || !canUpdate || !isDraft) {
      return;
    }
    void runMutation(
      async () => {
        const response = await updateRuntimeTeamWorkflow(workflow.id, {
          expected_version: workflow.latest_version,
          config: normalized,
        });
        return response.workflow.id;
      },
      translate(`${base}.updateFailed`),
    );
  }

  function publish() {
    if (!workflow || !canPublish || !isDraft) {
      return;
    }
    void runMutation(
      async () => {
        const response = await publishRuntimeTeamWorkflow(workflow.id, {
          expected_version: workflow.latest_version,
          version: workflow.latest_version,
        });
        return response.workflow.id;
      },
      translate(`${base}.publishFailed`),
    );
  }

  function archive() {
    if (!workflow || !canArchive || workflow.status === "archived") {
      return;
    }
    if (
      typeof window !== "undefined" &&
      !window.confirm(translate(`${base}.archiveConfirm`))
    ) {
      return;
    }
    void runMutation(
      async () => {
        await archiveRuntimeTeamWorkflow(workflow.id);
        return workflow.id;
      },
      translate(`${base}.archiveFailed`),
    );
  }

  function clone() {
    if (!workflow || !canClone || !setValidationIssues(config)) {
      return;
    }
    const normalized = validateTeamWorkflowConfig(config).config;
    void runMutation(
      async () => {
        const response = await cloneRuntimeTeamWorkflow(workflow.id, {
          workflow_key: normalized.workflow_key,
          name: normalized.name,
          description: normalized.description,
          source_version: version?.version,
        });
        return response.workflow.id;
      },
      translate(`${base}.cloneFailed`),
    );
  }

  const title =
    mode === "create"
      ? translate(`${base}.createTitle`)
      : mode === "clone"
        ? translate(`${base}.cloneTitle`)
        : translate(`${base}.editTitle`);
  const description =
    mode === "create"
      ? translate(`${base}.createDescription`)
      : mode === "clone"
        ? translate(`${base}.cloneDescription`)
        : translate(`${base}.editDescription`);

  return (
    <section
      aria-labelledby="team-workflow-editor-title"
      className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {translate(`${base}.eyebrow`)}
          </div>
          <h3
            className="mt-1 text-base font-semibold text-foreground"
            id="team-workflow-editor-title"
          >
            {title}
          </h3>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {description}
          </p>
        </div>
        <Button disabled={isBusy} size="sm" variant="ghost" onClick={onCancel}>
          {translate(`${base}.cancel`)}
        </Button>
      </div>

      {mode === "edit" && !isDraft ? (
        <p
          className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {translate(`${base}.draftOnlyHint`)}
        </p>
      ) : null}
      {!canUpdate && mode === "edit" ? (
        <p
          className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {translate(`${base}.updateUnsupported`)}
        </p>
      ) : null}
      {!canCreate && mode === "create" ? (
        <p
          className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {translate(`${base}.createUnsupported`)}
        </p>
      ) : null}
      {issues.length > 0 ? (
        <p
          className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="alert"
        >
          {translate(`${base}.validation.${issues[0].code}`)}
        </p>
      ) : null}
      {error ? (
        <div
          className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="alert"
        >
          <p>{error}</p>
          {isStale ? (
            <Button
              className="mt-2 min-h-11"
              disabled={isBusy}
              size="sm"
              variant="secondary"
              onClick={() => onChanged(workflow?.id ?? null)}
            >
              {translate(`${base}.reloadLatest`)}
            </Button>
          ) : null}
        </div>
      ) : null}

      <fieldset className="mt-4" disabled={formDisabled}>
        <TeamWorkflowEditorFields
          config={config}
          disabled={formDisabled}
          issues={issues}
          metadataOnly={mode === "clone"}
          onChange={(nextConfig) => {
            setConfig(nextConfig);
            setIssues([]);
            setError(null);
            setIsStale(false);
          }}
          workflowKeyReadOnly={mode === "edit"}
        />
      </fieldset>

      <div className="mt-4 flex flex-wrap items-center gap-2 border-t border-border pt-3">
        {mode === "clone" ? (
          <Button disabled={isBusy || !canClone} onClick={clone}>
            {isBusy
              ? translate(`${base}.working`)
              : translate(`${base}.cloneAction`)}
          </Button>
        ) : (
          <Button
            disabled={
              isBusy ||
              (mode === "create" && !canCreate) ||
              (mode === "edit" && (!canUpdate || !isDraft))
            }
            onClick={save}
          >
            {isBusy
              ? translate(`${base}.working`)
              : mode === "create"
                ? translate(`${base}.createAction`)
                : translate(`${base}.saveAction`)}
          </Button>
        )}
        {mode === "edit" && workflow && isDraft ? (
          <Button
            disabled={isBusy || !canPublish}
            variant="secondary"
            onClick={publish}
          >
            {translate(`${base}.publishAction`)}
          </Button>
        ) : null}
        {mode === "edit" && workflow && workflow.status !== "archived" ? (
          <Button
            disabled={isBusy || !canArchive}
            variant="ghost"
            onClick={archive}
          >
            {translate(`${base}.archiveAction`)}
          </Button>
        ) : null}
      </div>
    </section>
  );
}
