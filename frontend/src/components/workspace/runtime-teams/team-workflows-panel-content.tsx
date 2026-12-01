import { ChevronRightIcon, EyeIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamWorkflow,
  RuntimeTeamWorkflowVersion,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

export type TeamWorkflowDetails = {
  capabilities?: RuntimeTeamProductCapabilities;
  workflow: RuntimeTeamWorkflow;
  version: RuntimeTeamWorkflowVersion;
  versions: RuntimeTeamWorkflowVersion[];
};

function workflowStatusClass(status: RuntimeTeamWorkflow["status"]): string {
  if (status === "published") {
    return "border-accent-teal/25 bg-accent-teal/10 text-accent-teal";
  }
  if (status === "archived") {
    return "border-border bg-surface-soft text-muted-foreground";
  }
  return "border-accent-gold/25 bg-accent-gold/10 text-accent-orange";
}

function workflowStatusLabel(
  status: RuntimeTeamWorkflow["status"],
  translate: (key: string) => string,
): string {
  if (status === "draft" || status === "published" || status === "archived") {
    return translate(`panels.teamsPanels.workflows.status.${status}`);
  }
  return status;
}

export function WorkflowCatalog({
  error,
  isLoading,
  onSelect,
  selectedWorkflowId,
  workflows,
}: {
  error: string | null;
  isLoading: boolean;
  onSelect: (workflowId: string) => void;
  selectedWorkflowId: string | null;
  workflows: RuntimeTeamWorkflow[];
}) {
  const { t } = useTranslation("workspace");

  return (
    <aside className="space-y-3 rounded-panel-lg border border-border bg-surface-softer p-3">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-sm font-semibold text-foreground">
          {t("panels.teamsPanels.workflows.catalogTitle")}
        </h3>
        <Badge>{workflows.length}</Badge>
      </div>
      {isLoading ? (
        <p className="text-xs text-muted-foreground">
          {t("panels.teamsPanels.workflows.loading")}
        </p>
      ) : workflows.length === 0 && !error ? (
        <p className="rounded-card border border-dashed border-border px-3 py-3 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.workflows.empty")}
        </p>
      ) : (
        <div className="space-y-1.5">
          {workflows.map((workflow) => (
            <button
              key={workflow.id}
              type="button"
              aria-pressed={selectedWorkflowId === workflow.id}
              className={cn(
                "min-h-11 w-full rounded-card border px-3 py-2 text-left transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                selectedWorkflowId === workflow.id
                  ? "border-accent-primary-border bg-accent-primary-soft"
                  : "border-border bg-surface-soft hover:border-border-strong hover:bg-surface-soft-hover",
              )}
              onClick={() => onSelect(workflow.id)}
            >
              <span className="flex items-start justify-between gap-2">
                <span className="min-w-0">
                  <span className="block break-words text-sm font-medium text-foreground">
                    {workflow.name}
                  </span>
                  <span className="mt-0.5 block break-all text-[11px] text-muted-foreground">
                    {workflow.workflow_key}
                  </span>
                </span>
                <span
                  className={cn(
                    "shrink-0 rounded-full border px-1.5 py-0.5 text-[10px] uppercase tracking-[0.08em]",
                    workflowStatusClass(workflow.status),
                  )}
                >
                  {workflowStatusLabel(workflow.status, (key) =>
                    String(t(key as never)),
                  )}
                </span>
              </span>
              <span className="mt-2 block text-[11px] text-muted-foreground">
                {t("panels.teamsPanels.workflows.latestVersion", {
                  version: String(workflow.latest_version),
                })}
              </span>
            </button>
          ))}
        </div>
      )}
    </aside>
  );
}

export function WorkflowDetailsView({
  canArchive,
  canClone,
  canEdit,
  details,
  isArchiving,
  isLoadingVersion,
  onArchive,
  onClear,
  onClone,
  onEdit,
  onInspectVersion,
  selectedVersion,
  selectedVersionDetails,
  versionError,
}: {
  canArchive: boolean;
  canClone: boolean;
  canEdit: boolean;
  details: TeamWorkflowDetails;
  isArchiving: boolean;
  isLoadingVersion: boolean;
  onArchive: () => void;
  onClear: () => void;
  onClone: () => void;
  onEdit: () => void;
  onInspectVersion: (version: number) => void;
  selectedVersion: number | null;
  selectedVersionDetails: RuntimeTeamWorkflowVersion | null;
  versionError: string | null;
}) {
  const { t } = useTranslation("workspace");

  return (
    <div className="space-y-3">
      <section className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
          <div className="min-w-0">
            <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
              {t("panels.teamsPanels.workflows.detailEyebrow")}
            </div>
            <h3 className="mt-1 break-words text-base font-semibold text-foreground">
              {details.workflow.name}
            </h3>
            <p className="mt-1 break-all text-xs text-muted-foreground">
              {t("panels.teamsPanels.workflows.workflowId", {
                id: details.workflow.id,
              })}
            </p>
          </div>
          <Badge className={workflowStatusClass(details.workflow.status)}>
            {workflowStatusLabel(details.workflow.status, (key) =>
              String(t(key as never)),
            )}
          </Badge>
        </div>
        {details.workflow.description ? (
          <p className="mt-3 whitespace-pre-wrap text-sm leading-6 text-muted-foreground">
            {details.workflow.description}
          </p>
        ) : null}
        <div className="mt-3 grid gap-2 text-xs sm:grid-cols-2">
          <MetadataItem
            label={t("panels.teamsPanels.workflows.workflowKey")}
            value={details.workflow.workflow_key}
          />
          <MetadataItem
            label={t("panels.teamsPanels.workflows.latestVersionLabel")}
            value={String(details.workflow.latest_version)}
          />
          <MetadataItem
            label={t("panels.teamsPanels.workflows.publishedVersion")}
            value={
              details.workflow.published_version
                ? String(details.workflow.published_version)
                : t("panels.teamsPanels.workflows.none")
            }
          />
          <MetadataItem
            label={t("panels.teamsPanels.workflows.updatedAt")}
            value={details.workflow.updated_at}
          />
        </div>
        <p
          className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {t("panels.teamsPanels.workflows.readOnlyHint")}
        </p>
        <div className="mt-3 flex flex-wrap gap-2">
          {canEdit && details.workflow.status === "draft" ? (
            <Button className="min-h-11" size="sm" onClick={onEdit}>
              {t("panels.teamsPanels.workflows.editor.editAction")}
            </Button>
          ) : null}
          {canClone ? (
            <Button
              className="min-h-11"
              size="sm"
              variant="secondary"
              onClick={onClone}
            >
              {t("panels.teamsPanels.workflows.editor.cloneAction")}
            </Button>
          ) : null}
          {canArchive && details.workflow.status !== "archived" ? (
            <Button
              className="min-h-11"
              disabled={isArchiving}
              size="sm"
              variant="ghost"
              onClick={onArchive}
            >
              {t("panels.teamsPanels.workflows.editor.archiveAction")}
            </Button>
          ) : null}
          <Button
            className="min-h-11"
            size="sm"
            variant="ghost"
            onClick={onClear}
          >
            {t("panels.teamsPanels.workflows.clearSelection")}
          </Button>
        </div>
      </section>

      <section className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="mb-2 flex items-start justify-between gap-2">
          <div>
            <h3 className="text-sm font-semibold text-foreground">
              {t("panels.teamsPanels.workflows.versionsTitle")}
            </h3>
            <p className="mt-1 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.workflows.versionsHint")}
            </p>
          </div>
          <Badge>{details.versions.length}</Badge>
        </div>
        <div className="flex flex-wrap gap-1.5">
          {details.versions.map((version) => (
            <button
              key={version.id}
              type="button"
              aria-pressed={selectedVersion === version.version}
              aria-label={t("panels.teamsPanels.workflows.inspectVersion", {
                version: String(version.version),
              })}
              disabled={isLoadingVersion}
              className={cn(
                "inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                selectedVersion === version.version
                  ? "border-accent-primary-border bg-accent-primary-soft text-foreground"
                  : "border-border bg-surface-soft text-muted-foreground hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground",
                version.published &&
                  selectedVersion !== version.version &&
                  "border-accent-teal/25 text-accent-teal",
              )}
              onClick={() => onInspectVersion(version.version)}
            >
              {selectedVersion === version.version ? (
                <EyeIcon aria-hidden="true" size={13} />
              ) : (
                <ChevronRightIcon aria-hidden="true" size={13} />
              )}
              {t("panels.teamsPanels.workflows.versionBadge", {
                version: String(version.version),
              })}
              {version.published ? (
                <span className="text-[10px]">
                  {t("panels.teamsPanels.workflows.publishedBadge")}
                </span>
              ) : null}
            </button>
          ))}
        </div>

        {isLoadingVersion ? (
          <p className="mt-3 text-xs text-muted-foreground" role="status">
            {t("panels.teamsPanels.workflows.loadingVersion")}
          </p>
        ) : versionError ? (
          <div
            className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
            role="alert"
          >
            {versionError}
          </div>
        ) : selectedVersionDetails ? (
          <WorkflowVersionContent version={selectedVersionDetails} />
        ) : null}
      </section>
    </div>
  );
}

function WorkflowVersionContent({
  version,
}: {
  version: RuntimeTeamWorkflowVersion;
}) {
  const { t } = useTranslation("workspace");
  const { config } = version;

  return (
    <div className="mt-3 space-y-3">
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
        <Badge className="normal-case">
          {t("panels.teamsPanels.workflows.versionBadge", {
            version: String(version.version),
          })}
        </Badge>
        {version.published ? (
          <Badge className="border-accent-teal/25 bg-accent-teal/10 text-accent-teal">
            {t("panels.teamsPanels.workflows.publishedBadge")}
          </Badge>
        ) : null}
        <span className="break-all">
          {t("panels.teamsPanels.workflows.versionId", { id: version.id })}
        </span>
      </div>
      <div className="grid gap-2 text-xs sm:grid-cols-2">
        <MetadataItem
          label={t("panels.teamsPanels.workflows.contentHash")}
          value={version.content_hash}
        />
        <MetadataItem
          label={t("panels.teamsPanels.workflows.createdBy")}
          value={version.created_by}
        />
        <MetadataItem
          label={t("panels.teamsPanels.workflows.createdAt")}
          value={version.created_at}
        />
        <MetadataItem
          label={t("panels.teamsPanels.workflows.configSchema")}
          value={`v${config.schema_version}`}
        />
        <MetadataItem
          label={t("panels.teamsPanels.workflows.maxFixCycles")}
          value={String(config.limits.max_fix_cycles)}
        />
        <MetadataItem
          label={t("panels.teamsPanels.workflows.maxDynamicTasks")}
          value={String(config.limits.max_dynamic_tasks)}
        />
      </div>
      <section
        aria-label={t("panels.teamsPanels.workflows.phasesTitle")}
        className="rounded-card border border-border bg-surface-soft p-3"
      >
        <div className="flex items-center justify-between gap-2">
          <h4 className="text-sm font-semibold text-foreground">
            {t("panels.teamsPanels.workflows.phasesTitle")}
          </h4>
          <Badge>{config.phases.length}</Badge>
        </div>
        <p className="mt-1 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.workflows.phasesHint")}
        </p>
        {config.phases.length === 0 ? (
          <p className="mt-3 rounded-card border border-dashed border-border px-3 py-3 text-xs text-muted-foreground">
            {t("panels.teamsPanels.workflows.noPhases")}
          </p>
        ) : (
          <ol className="mt-3 space-y-2">
            {config.phases.map((phase) => (
              <li
                key={phase.phase_key}
                className="rounded-card border border-border bg-surface-softer px-3 py-2.5"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="font-medium text-foreground">
                    {phase.name}
                  </div>
                  <code className="break-all text-[11px] text-muted-foreground">
                    {phase.phase_key}
                  </code>
                </div>
                <ul className="mt-2 space-y-1.5">
                  {phase.task_templates.map((task) => (
                    <li
                      key={task.task_key}
                      className="rounded-control border border-border bg-surface-soft px-2.5 py-2"
                    >
                      <div className="flex flex-wrap items-center gap-2">
                        <code className="break-all text-xs font-semibold text-foreground">
                          {task.task_key}
                        </code>
                        <Badge className="normal-case">{task.role}</Badge>
                        <Badge className="normal-case">
                          {task.required
                            ? t("panels.teamsPanels.workflows.required")
                            : t("panels.teamsPanels.workflows.optional")}
                        </Badge>
                      </div>
                      <p className="mt-1 text-sm leading-5 text-foreground">
                        {task.goal_template}
                      </p>
                      <div className="mt-2 grid gap-2 text-xs sm:grid-cols-2">
                        <GraphValue
                          label={t("panels.teamsPanels.workflows.dependencies")}
                          value={formatValues(
                            task.depends_on,
                            t("panels.teamsPanels.workflows.none"),
                          )}
                        />
                        <GraphValue
                          label={t("panels.teamsPanels.workflows.deliverables")}
                          value={formatValues(
                            task.deliverables,
                            t("panels.teamsPanels.workflows.none"),
                          )}
                        />
                      </div>
                    </li>
                  ))}
                </ul>
                {phase.gate ? (
                  <div className="mt-2 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-2.5 py-2 text-xs">
                    <div className="font-medium text-foreground">
                      {t("panels.teamsPanels.workflows.gate")}:{" "}
                      {phase.gate.gate_key}
                    </div>
                    <div className="mt-1 text-muted-foreground">
                      {phase.gate.condition} · {phase.gate.on_fail}
                    </div>
                  </div>
                ) : null}
              </li>
            ))}
          </ol>
        )}
      </section>
    </div>
  );
}

function MetadataItem({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 rounded-card border border-border bg-surface-soft px-2.5 py-2">
      <div className="text-[10px] uppercase tracking-[0.08em] text-muted-foreground">
        {label}
      </div>
      <div className="mt-1 break-all text-foreground">{value}</div>
    </div>
  );
}

function GraphValue({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 rounded-control border border-border px-2.5 py-2">
      <div className="text-[10px] uppercase tracking-[0.08em] text-muted-foreground">
        {label}
      </div>
      <div className="mt-1 break-words text-muted-foreground">{value}</div>
    </div>
  );
}

function formatValues(values: string[] | undefined, none: string): string {
  return values?.length ? values.join(", ") : none;
}
