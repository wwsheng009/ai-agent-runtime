import { RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import {
  isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunTasks,
  listRuntimeTeamRunWorkers,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunTask,
  type RuntimeTeamRunWorkerRecord,
} from "@/lib/runtime-api";

import { useRuntimeTeamStatusLabels } from "./use-runtime-team-status-labels";

type RuntimeTeamRunExecutionPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  run: RuntimeTeamRun;
};

type ExecutionState = {
  error: string | null;
  isLoading: boolean;
  tasks: RuntimeTeamRunTask[];
  workers: RuntimeTeamRunWorkerRecord[];
};

const emptyExecutionState: ExecutionState = {
  error: null,
  isLoading: false,
  tasks: [],
  workers: [],
};

/**
 * Run-scoped execution projection: workers and tasks are read from the
 * Run's own endpoints. The Run ID is the only execution identity.
 */
export function RuntimeTeamRunExecutionPanel({
  capabilities,
  run,
}: RuntimeTeamRunExecutionPanelProps) {
  const { t } = useTranslation("workspace");
  const { labelStatus } = useRuntimeTeamStatusLabels();
  const supported =
    isRuntimeTeamProductCapabilitySupported(capabilities, "run_tasks_read") ||
    isRuntimeTeamProductCapabilitySupported(capabilities, "run_workers_read");
  const [state, setState] = useState<ExecutionState>(emptyExecutionState);
  const [refreshEpoch, setRefreshEpoch] = useState(0);
  const controllerRef = useRef<AbortController | null>(null);
  const requestedRunIDRef = useRef(run.id);
  requestedRunIDRef.current = run.id;

  const loadExecution = useCallback(async () => {
    if (!supported) {
      setState(emptyExecutionState);
      return;
    }
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const requestedRunID = requestedRunIDRef.current;
    setState((current) => ({
      ...current,
      error: null,
      isLoading: true,
    }));
    try {
      const [tasksResult, workersResult] = await Promise.allSettled([
        listRuntimeTeamRunTasks(requestedRunID, {
          limit: 50,
          signal: controller.signal,
        }),
        listRuntimeTeamRunWorkers(requestedRunID, {
          limit: 50,
          signal: controller.signal,
        }),
      ]);
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        requestedRunIDRef.current !== requestedRunID
      ) {
        return;
      }
      const tasks =
        tasksResult.status === "fulfilled" ? tasksResult.value.tasks ?? [] : [];
      const workers =
        workersResult.status === "fulfilled"
          ? workersResult.value.workers ?? []
          : [];
      const failure =
        tasksResult.status === "rejected"
          ? tasksResult.reason
          : workersResult.status === "rejected"
            ? workersResult.reason
            : null;
      setState({
        error:
          failure === null
            ? null
            : failure instanceof Error
              ? failure.message
              : t("panels.teamsPanels.runs.executionLoadFailed"),
        isLoading: false,
        tasks,
        workers,
      });
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
      }
    }
  }, [supported, t]);

  useEffect(() => {
    void loadExecution();
  }, [loadExecution, refreshEpoch, run.id]);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  return (
    <section
      aria-labelledby="team-run-execution-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.executionEyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h4
              id="team-run-execution-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.executionTitle")}
            </h4>
            {supported ? (
              <Badge>
                {t("panels.teamsPanels.runs.executionCounts", {
                  workers: state.workers.length,
                  tasks: state.tasks.length,
                })}
              </Badge>
            ) : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.executionBoundary")}
          </p>
        </div>
        {supported ? (
          <button
            type="button"
            onClick={() => setRefreshEpoch((current) => current + 1)}
            disabled={state.isLoading}
            className="inline-flex min-h-11 shrink-0 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
          >
            <RefreshCcwIcon
              size={14}
              aria-hidden="true"
              className={state.isLoading ? "animate-spin" : ""}
            />
            {t("panels.teamsPanels.runs.executionRefresh")}
          </button>
        ) : null}
      </div>

      {!supported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.executionUnsupported")}
        </p>
      ) : state.error ? (
        <p
          role="alert"
          className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.executionError", { error: state.error })}
        </p>
      ) : state.isLoading &&
        state.tasks.length === 0 &&
        state.workers.length === 0 ? (
        <p
          role="status"
          aria-live="polite"
          className="mt-3 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.executionLoading")}
        </p>
      ) : state.tasks.length === 0 && state.workers.length === 0 ? (
        <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
          {run.status === "draft"
            ? t("panels.teamsPanels.runs.executionEmptyDraft")
            : t("panels.teamsPanels.runs.executionEmpty")}
        </p>
      ) : (
        <div className="mt-3 grid gap-3 lg:grid-cols-2">
          <div className="min-w-0 rounded-control border border-border bg-surface-solid p-2.5">
            <h5 className="text-xs font-medium uppercase tracking-[0.12em] text-muted-foreground">
              {t("panels.teamsPanels.runs.executionWorkers")}
            </h5>
            <ul className="mt-2 space-y-2">
              {state.workers.length === 0 ? (
                <li className="text-sm text-muted-foreground">
                  {t("panels.teamsPanels.runs.executionEmpty")}
                </li>
              ) : (
                state.workers.map((worker) => (
                  <li
                    key={worker.id}
                    className="rounded-control border border-border bg-surface-soft px-2.5 py-2"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="truncate text-sm font-medium text-foreground">
                        {worker.name || worker.id}
                      </span>
                      <Badge>{labelStatus(worker.state || "unknown")}</Badge>
                    </div>
                    <div className="mt-1 break-all font-mono text-xs text-muted-foreground">
                      {worker.member_key || "—"} · {worker.session_id || "—"}
                    </div>
                  </li>
                ))
              )}
            </ul>
          </div>

          <div className="min-w-0 rounded-control border border-border bg-surface-solid p-2.5">
            <h5 className="text-xs font-medium uppercase tracking-[0.12em] text-muted-foreground">
              {t("panels.teamsPanels.runs.executionTasks")}
            </h5>
            <ul className="mt-2 space-y-2">
              {state.tasks.length === 0 ? (
                <li className="text-sm text-muted-foreground">
                  {t("panels.teamsPanels.runs.executionEmpty")}
                </li>
              ) : (
                state.tasks.map((task) => (
                  <li
                    key={task.id}
                    className="rounded-control border border-border bg-surface-soft px-2.5 py-2"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="truncate text-sm font-medium text-foreground">
                        {task.title || task.id}
                      </span>
                      <Badge>{labelStatus(task.status || "unknown")}</Badge>
                    </div>
                    <div className="mt-1 break-all font-mono text-xs text-muted-foreground">
                      {task.assignee || "—"} · {task.id}
                    </div>
                  </li>
                ))
              )}
            </ul>
          </div>
        </div>
      )}
    </section>
  );
}
