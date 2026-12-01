import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import type {
  RuntimeTeamPlanConfig,
  RuntimeTeamRunPlanEdit,
} from "@/lib/runtime-api";
import { cn } from "@/lib/utils";

const maxVisiblePlanTasks = 20;

export function PlanFacts({
  plan,
  planEdit,
  t,
}: {
  plan: RuntimeTeamPlanConfig;
  planEdit: RuntimeTeamRunPlanEdit | null;
  t: TFunction<"workspace">;
}) {
  return (
    <div className="mt-3 space-y-2">
      <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-4">
        <PlanFact
          label={t("panels.teamsPanels.runs.planTaskCount")}
          value={String(plan.tasks?.length ?? 0)}
        />
        <PlanFact
          label={t("panels.teamsPanels.runs.planGateCount")}
          value={String(plan.gates?.length ?? 0)}
        />
        <PlanFact
          label={t("panels.teamsPanels.runs.planRoleCount")}
          value={String(plan.role_assignments?.length ?? 0)}
        />
        <PlanFact
          label={t("panels.teamsPanels.runs.planFixLimit")}
          value={String(plan.limits?.max_fix_cycles ?? 0)}
        />
      </div>
      <p className="text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.runs.planSource", {
          source: planEdit?.source ?? "bound_revision",
          hash: planEdit?.content_hash ?? "—",
        })}
      </p>
    </div>
  );
}

function PlanFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 rounded-control border border-border bg-surface-solid px-2.5 py-2">
      <dt className="app-text-10 uppercase tracking-[0.1em] text-muted-foreground">
        {label}
      </dt>
      <dd className="mt-0.5 break-words text-xs text-foreground">{value}</dd>
    </div>
  );
}

export function PlanGraph({
  plan,
  t,
}: {
  plan: RuntimeTeamPlanConfig;
  t: TFunction<"workspace">;
}) {
  const tasks = plan.tasks ?? [];
  const gates = plan.gates ?? [];
  const visibleTasks = tasks.slice(0, maxVisiblePlanTasks);
  return (
    <div className="mt-3 space-y-3">
      <div>
        <h5 className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
          {t("panels.teamsPanels.runs.planTasksTitle")}
        </h5>
        {visibleTasks.length === 0 ? (
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.planTasksEmpty")}
          </p>
        ) : (
          <ul className="mt-2 space-y-1.5">
            {visibleTasks.map((task) => (
              <li
                key={task.id}
                className="rounded-control border border-border bg-surface-solid px-2.5 py-2 text-xs leading-5 text-foreground"
              >
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="font-mono text-[11px] text-muted-foreground">
                    {task.id}
                  </span>
                  <Badge>{task.phase_key}</Badge>
                  {task.kind === "review_gate" ? (
                    <Badge>{t("panels.teamsPanels.runs.planReviewTask")}</Badge>
                  ) : null}
                </div>
                <div className="mt-1 break-words">
                  {task.goal || task.task_key}
                </div>
                <div className="mt-0.5 break-words text-muted-foreground">
                  {t("panels.teamsPanels.runs.planTaskAssignment", {
                    role: task.role || "—",
                    assignee: task.assignee || "—",
                  })}
                </div>
                {task.depends_on && task.depends_on.length > 0 ? (
                  <div className="mt-0.5 break-words text-muted-foreground">
                    {t("panels.teamsPanels.runs.planTaskDependencies", {
                      dependencies: task.depends_on.join(", "),
                    })}
                  </div>
                ) : null}
              </li>
            ))}
          </ul>
        )}
        {tasks.length > visibleTasks.length ? (
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.planTasksTruncated", {
              shown: visibleTasks.length,
              total: tasks.length,
            })}
          </p>
        ) : null}
      </div>
      <div>
        <h5 className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
          {t("panels.teamsPanels.runs.planGatesTitle")}
        </h5>
        {gates.length === 0 ? (
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.planGatesEmpty")}
          </p>
        ) : (
          <ul className="mt-2 space-y-1.5">
            {gates.map((gate) => (
              <li
                key={`${gate.phase_key}-${gate.gate_key}`}
                className="rounded-control border border-border bg-surface-solid px-2.5 py-2 text-xs leading-5 text-foreground"
              >
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="font-mono text-[11px]">{gate.gate_key}</span>
                  <Badge>{gate.phase_key}</Badge>
                  {gate.reviewer_role ? (
                    <Badge>{gate.reviewer_role}</Badge>
                  ) : null}
                </div>
                <div className="mt-1 break-words text-muted-foreground">
                  {gate.condition} · {gate.on_fail}
                </div>
                {gate.review_task_id ? (
                  <div className="mt-0.5 break-words font-mono text-[10px] text-muted-foreground">
                    {gate.review_task_id}
                  </div>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </div>
    </div>
  );
}

export function PlanEditor({
  editText,
  isSaving,
  onChange,
  onSave,
  saveError,
  t,
}: {
  editText: string;
  isSaving: boolean;
  onChange: (value: string) => void;
  onSave: () => void;
  saveError: string | null;
  t: TFunction<"workspace">;
}) {
  return (
    <div className="mt-3 space-y-2">
      <p className="text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.runs.planEditorBoundary")}
      </p>
      <textarea
        aria-label={t("panels.teamsPanels.runs.planEditorLabel")}
        value={editText}
        onChange={(event) => onChange(event.target.value)}
        disabled={isSaving}
        spellCheck={false}
        className={cn(
          "min-h-80 w-full resize-y rounded-control border border-border bg-surface-solid px-3 py-2 font-mono text-xs leading-5 text-foreground outline-none focus:border-accent-teal",
          "disabled:cursor-wait disabled:opacity-60",
        )}
      />
      {saveError ? (
        <p
          role="alert"
          className="rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {saveError}
        </p>
      ) : null}
      <button
        type="button"
        onClick={onSave}
        disabled={isSaving}
        className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-wait disabled:opacity-60"
      >
        {isSaving
          ? t("panels.teamsPanels.runs.planSaving")
          : t("panels.teamsPanels.runs.planSave")}
      </button>
    </div>
  );
}