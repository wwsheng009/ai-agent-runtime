import {
  ChevronRightIcon,
  EyeIcon,
  LoaderCircleIcon,
} from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamPlan,
  RuntimeTeamPlanRevision,
  RuntimeTeamProductCapabilities,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

export type TeamPlanDetails = {
  capabilities?: RuntimeTeamProductCapabilities;
  plan: RuntimeTeamPlan;
  revision: RuntimeTeamPlanRevision | null;
  revisions: RuntimeTeamPlanRevision[];
};

function planStatusClass(status: RuntimeTeamPlan["status"]): string {
  if (status === "compiled") {
    return "border-accent-teal/25 bg-accent-teal/10 text-accent-teal";
  }
  return "border-accent-gold/25 bg-accent-gold/10 text-accent-orange";
}

export function PlanDetailsView({
  details,
  graph,
  isLoadingRevision,
  onClear,
  onCreateRun,
  onInspectRevision,
  revisionError,
  selectedRevision,
}: {
  details: TeamPlanDetails;
  graph: RuntimeTeamPlanRevision | null;
  isLoadingRevision: boolean;
  onClear: () => void;
  /** 跨面板导流：用当前计划（含当前修订）新建一次运行。 */
  onCreateRun?: (plan: RuntimeTeamPlan, revision: number | null) => void;
  onInspectRevision: (revision: number) => void;
  revisionError: string | null;
  selectedRevision: number | null;
}) {
  const { t } = useTranslation("workspace");
  const gateRuntime = details.capabilities?.gate_runtime;

  return (
    <div className="space-y-3">
      <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
          <div className="min-w-0">
            <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
              {t("panels.teamsPanels.plans.detailEyebrow")}
            </div>
            <h3 className="mt-1 break-words text-base font-semibold text-foreground">
              {details.plan.goal}
            </h3>
            <p className="mt-1 break-all text-xs text-muted-foreground">
              {t("panels.teamsPanels.plans.planId", { id: details.plan.id })}
            </p>
          </div>
          <Badge className={planStatusClass(details.plan.status)}>
            {details.plan.status}
          </Badge>
        </div>
        <div className="mt-3 grid gap-2 text-xs sm:grid-cols-2">
          <MetadataItem
            label={t("panels.teamsPanels.plans.sourceBlueprint")}
            value={`${details.plan.blueprint_definition_id} · v${details.plan.blueprint_version}`}
          />
          <MetadataItem
            label={t("panels.teamsPanels.plans.latestRevisionLabel")}
            value={String(details.plan.latest_revision)}
          />
          <MetadataItem
            label={t("panels.teamsPanels.plans.createdAt")}
            value={details.plan.created_at}
          />
          <MetadataItem
            label={t("panels.teamsPanels.plans.updatedAt")}
            value={details.plan.updated_at}
          />
        </div>
        <p className="mt-3 rounded-card border border-accent-primary-border/50 bg-accent-primary-soft/30 px-3 py-2 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.plans.immutableHint")}
        </p>
        <div className="mt-3 flex flex-wrap items-center gap-1.5">
          {onCreateRun && details.plan.status === "compiled" ? (
            <Button
              className="min-h-11"
              size="sm"
              variant="primary"
              onClick={() => onCreateRun(details.plan, selectedRevision)}
            >
              {t("panels.teamsPanels.plans.createRunFromPlan")}
            </Button>
          ) : null}
          <Button
            className="min-h-11"
            size="sm"
            variant="ghost"
            onClick={onClear}
          >
            {t("panels.teamsPanels.plans.clearSelection")}
          </Button>
        </div>
      </div>

      <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="mb-2 flex items-start justify-between gap-2">
          <div>
            <h3 className="text-sm font-semibold text-foreground">
              {t("panels.teamsPanels.plans.revisionsTitle")}
            </h3>
            <p className="mt-1 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.plans.revisionsHint")}
            </p>
          </div>
          <Badge>{details.revisions.length}</Badge>
        </div>
        <div className="flex flex-wrap gap-1.5">
          {details.revisions.map((revision) => (
            <button
              key={revision.id}
              type="button"
              aria-pressed={selectedRevision === revision.revision}
              aria-label={t("panels.teamsPanels.plans.inspectRevision", {
                revision: String(revision.revision),
              })}
              disabled={isLoadingRevision}
              className={cn(
                "inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                selectedRevision === revision.revision
                  ? "border-accent-primary-border bg-accent-primary-soft text-foreground"
                  : "border-border bg-surface-soft text-muted-foreground hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground",
              )}
              onClick={() => onInspectRevision(revision.revision)}
            >
              {selectedRevision === revision.revision ? (
                <EyeIcon aria-hidden="true" size={13} />
              ) : (
                <ChevronRightIcon aria-hidden="true" size={13} />
              )}
              {t("panels.teamsPanels.plans.revisionBadge", {
                revision: String(revision.revision),
              })}
            </button>
          ))}
        </div>

        {isLoadingRevision ? (
          <div className="mt-3 flex items-center gap-2 text-xs text-muted-foreground">
            <LoaderCircleIcon
              aria-hidden="true"
              className="animate-spin"
              size={14}
            />
            {t("panels.teamsPanels.plans.loadingRevision")}
          </div>
        ) : revisionError ? (
          <div
            className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
            role="alert"
          >
            {revisionError}
          </div>
        ) : graph ? (
          <PlanGraphView
            gateRuntime={gateRuntime}
            revision={graph}
          />
        ) : null}
      </div>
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

function PlanGraphView({
  gateRuntime,
  revision,
}: {
  gateRuntime: string | undefined;
  revision: RuntimeTeamPlanRevision;
}) {
  const { t } = useTranslation("workspace");
  const config = revision.config;

  return (
    <div className="mt-3 space-y-3">
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
        <Badge className="normal-case">
          {t("panels.teamsPanels.plans.revisionBadge", {
            revision: String(revision.revision),
          })}
        </Badge>
        <span>
          {t("panels.teamsPanels.plans.revisionId", { id: revision.id })}
        </span>
        <span aria-hidden="true">·</span>
        <span className="break-all">
          {t("panels.teamsPanels.plans.contentHash", {
            hash: revision.content_hash,
          })}
        </span>
      </div>
      <div className="grid gap-2 text-xs sm:grid-cols-2">
        <MetadataItem
          label={t("panels.teamsPanels.plans.sourceBlueprintRevision")}
          value={`${revision.blueprint_revision_id} · v${revision.blueprint_version}`}
        />
        <MetadataItem
          label={t("panels.teamsPanels.plans.createdBy")}
          value={revision.created_by}
        />
        <MetadataItem
          label={t("panels.teamsPanels.plans.createdAt")}
          value={revision.created_at}
        />
        <MetadataItem
          label={t("panels.teamsPanels.plans.configSchema")}
          value={`v${config.schema_version}`}
        />
      </div>

      {gateRuntime === "unsupported" ? (
        <div
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {t("panels.teamsPanels.plans.gateRuntimeUnsupported")}
        </div>
      ) : null}

      <section
        aria-label={t("panels.teamsPanels.plans.taskGraphTitle")}
        className="rounded-card border border-border bg-surface-soft p-3"
      >
        <div className="flex items-center justify-between gap-2">
          <h4 className="text-sm font-semibold text-foreground">
            {t("panels.teamsPanels.plans.taskGraphTitle")}
          </h4>
          <Badge>{config.tasks.length}</Badge>
        </div>
        <p className="mt-1 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.plans.taskGraphHint")}
        </p>
        {config.tasks.length === 0 ? (
          <p className="mt-3 rounded-card border border-dashed border-border px-3 py-3 text-xs text-muted-foreground">
            {t("panels.teamsPanels.plans.noTasks")}
          </p>
        ) : (
          <ol className="mt-3 grid gap-2">
            {config.tasks.map((task) => (
              <li
                key={task.id}
                className="rounded-card border border-border bg-surface-softer px-3 py-2.5"
              >
                <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <code className="break-all text-xs font-semibold text-foreground">
                        {task.id}
                      </code>
                      <Badge className="normal-case">{task.phase_name}</Badge>
                    </div>
                    <p className="mt-1 text-sm leading-5 text-foreground">
                      {task.goal}
                    </p>
                  </div>
                  <div className="shrink-0 text-xs text-muted-foreground">
                    {task.role} · {task.assignee} ·{" "}
                    {t("panels.teamsPanels.plans.priority", {
                      priority: String(task.priority),
                    })}
                  </div>
                </div>
                <div className="mt-2 grid gap-2 text-xs sm:grid-cols-2">
                  <GraphValue
                    label={t("panels.teamsPanels.plans.dependencies")}
                    value={
                      task.depends_on?.length
                        ? task.depends_on.join(", ")
                        : t("panels.teamsPanels.plans.none")
                    }
                  />
                  <GraphValue
                    label={t("panels.teamsPanels.plans.deliverables")}
                    value={
                      task.deliverables?.length
                        ? task.deliverables.join(", ")
                        : t("panels.teamsPanels.plans.none")
                    }
                  />
                  <GraphValue
                    label={t("panels.teamsPanels.plans.acceptance")}
                    value={
                      task.acceptance_condition ||
                      t("panels.teamsPanels.plans.none")
                    }
                  />
                  <GraphValue
                    label={t("panels.teamsPanels.plans.paths")}
                    value={formatTaskPaths(task)}
                  />
                </div>
              </li>
            ))}
          </ol>
        )}
      </section>

      <div className="grid gap-3 lg:grid-cols-2">
        <section className="rounded-card border border-border bg-surface-soft p-3">
          <div className="flex items-center justify-between gap-2">
            <h4 className="text-sm font-semibold text-foreground">
              {t("panels.teamsPanels.plans.roleAssignmentsTitle")}
            </h4>
            <Badge>{config.role_assignments.length}</Badge>
          </div>
          {config.role_assignments.length === 0 ? (
            <p className="mt-2 text-xs text-muted-foreground">
              {t("panels.teamsPanels.plans.noAssignments")}
            </p>
          ) : (
            <ul className="mt-2 space-y-1.5 text-xs">
              {config.role_assignments.map((assignment) => (
                <li
                  key={`${assignment.role}:${assignment.member_key}`}
                  className="flex flex-wrap justify-between gap-2 rounded-control border border-border px-2.5 py-2"
                >
                  <span className="text-foreground">
                    {assignment.role} → {assignment.member_key}
                  </span>
                  <span className="text-muted-foreground">
                    {t("panels.teamsPanels.plans.capacity", {
                      capacity: String(assignment.capacity),
                    })}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </section>

        <section className="rounded-card border border-border bg-surface-soft p-3">
          <div className="flex items-center justify-between gap-2">
            <h4 className="text-sm font-semibold text-foreground">
              {t("panels.teamsPanels.plans.gatesTitle")}
            </h4>
            <Badge>{config.gates?.length ?? 0}</Badge>
          </div>
          {config.gates?.length ? (
            <ul className="mt-2 space-y-1.5 text-xs">
              {config.gates.map((gate) => (
                <li
                  key={`${gate.phase_key}:${gate.gate_key}`}
                  className="rounded-control border border-border px-2.5 py-2"
                >
                  <div className="font-medium text-foreground">
                    {gate.phase_key} · {gate.gate_key}
                  </div>
                  <div className="mt-1 text-muted-foreground">
                    {gate.condition} · {gate.on_fail}
                  </div>
                </li>
              ))}
            </ul>
          ) : (
            <p className="mt-2 text-xs text-muted-foreground">
              {t("panels.teamsPanels.plans.noGates")}
            </p>
          )}
        </section>
      </div>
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

function formatTaskPaths(
  task: RuntimeTeamPlanRevision["config"]["tasks"][number],
): string {
  const read = task.read_paths?.length
    ? `read: ${task.read_paths.join(", ")}`
    : "";
  const write = task.write_paths?.length
    ? `write: ${task.write_paths.join(", ")}`
    : "";
  return [read, write].filter(Boolean).join(" · ") || "—";
}
