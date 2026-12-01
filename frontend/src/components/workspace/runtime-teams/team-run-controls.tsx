import {
  GitBranchIcon,
  PauseIcon,
  PlayIcon,
  RotateCcwIcon,
  XCircleIcon,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { RuntimeApiError } from "@/api/runtime/shared";
import { Badge } from "@/components/ui/badge";
import {
  cancelRuntimeTeamRun,
  isRuntimeTeamProductCapabilitySupported,
  pauseRuntimeTeamRun,
  replanRuntimeTeamRun,
  resumeRuntimeTeamRun,
  retryRuntimeTeamRun,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunAttemptRequest,
  type RuntimeTeamRunLifecycleRequest,
  type RuntimeTeamRunOperation,
} from "@/lib/runtime-api";
import { cn } from "@/lib/utils";

type TeamRunLifecycleAction =
  | "pause"
  | "resume"
  | "cancel"
  | "retry"
  | "replan";

type TeamRunControlsProps = {
  capabilities: RuntimeTeamProductCapabilities;
  onRefreshRun: () => Promise<RuntimeTeamRun | null> | void;
  onRunSelected: (runId: string) => void;
  onRunUpdated: (run: RuntimeTeamRun) => void;
  run: RuntimeTeamRun;
};

const terminalStatuses = new Set([
  "done",
  "failed",
  "partially_completed",
  "canceled",
  "cancelled",
]);
const actionCapability: Record<TeamRunLifecycleAction, string> = {
  pause: "run_pause",
  resume: "run_resume",
  cancel: "run_cancel",
  retry: "run_retry",
  replan: "run_replan",
};

function createIdempotencyKey(
  runId: string,
  action: TeamRunLifecycleAction,
  version: number,
): string {
  const cryptoApi = globalThis.crypto;
  const suffix =
    cryptoApi && typeof cryptoApi.randomUUID === "function"
      ? cryptoApi.randomUUID()
      : `${Date.now()}`;
  return `web-team-run-${action}-${runId}-${version}-${suffix}`;
}

function getOrCreateOperationKey(
  runId: string,
  action: TeamRunLifecycleAction,
  version: number,
): string {
  const storageKey = `team-run-operation:${runId}:${action}:${version}`;
  try {
    const existing = window.sessionStorage.getItem(storageKey);
    if (existing) {
      return existing;
    }
  } catch {
    // Storage may be unavailable in privacy-restricted browser contexts.
  }
  const idempotencyKey = createIdempotencyKey(runId, action, version);
  try {
    window.sessionStorage.setItem(storageKey, idempotencyKey);
  } catch {
    // Keep the attempt usable even when sessionStorage is disabled.
  }
  return idempotencyKey;
}

function clearOperationKey(
  runId: string,
  action: TeamRunLifecycleAction,
  version: number,
): void {
  try {
    window.sessionStorage.removeItem(
      `team-run-operation:${runId}:${action}:${version}`,
    );
  } catch {
    // Storage may be unavailable in privacy-restricted browser contexts.
  }
}

function normalizedStatus(status: string): string {
  return status.trim().toLowerCase();
}

export function TeamRunControls({
  capabilities,
  onRefreshRun,
  onRunSelected,
  onRunUpdated,
  run,
}: TeamRunControlsProps) {
  const { t } = useTranslation("workspace");
  const [busyAction, setBusyAction] =
    useState<TeamRunLifecycleAction | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [lastOperation, setLastOperation] =
    useState<RuntimeTeamRunOperation | null>(null);
  const controllerRef = useRef<AbortController | null>(null);
  const runRef = useRef(run);
  runRef.current = run;

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  useEffect(() => {
    controllerRef.current?.abort();
    controllerRef.current = null;
    setBusyAction(null);
    setError(null);
    setLastOperation(null);
  }, [run.id]);

  const status = normalizedStatus(run.status);
  const phase = normalizedStatus(run.phase);
  const isTerminal = terminalStatuses.has(status);
  const capabilityEntries: Array<[TeamRunLifecycleAction, boolean]> = (
    Object.keys(actionCapability) as TeamRunLifecycleAction[]
  ).map((action) => [
    action,
    isRuntimeTeamProductCapabilitySupported(
      capabilities,
      actionCapability[action],
    ),
  ]);
  const anyCapability = capabilityEntries.some(([, supported]) => supported);
  const actions = {
    pause: status === "active" && phase === "running",
    resume: status === "paused" && phase === "paused",
    cancel: status === "active" || status === "paused",
    retry: isTerminal,
    replan: status === "paused" || isTerminal,
  };
  const visibleActions = capabilityEntries
    .filter(([action, supported]) => supported && actions[action])
    .map(([action]) => action);
  const noApplicableActions = anyCapability && visibleActions.length === 0;

  async function runAction(action: TeamRunLifecycleAction) {
    if (
      busyAction ||
      !actions[action] ||
      !isRuntimeTeamProductCapabilitySupported(
        capabilities,
        actionCapability[action],
      )
    ) {
      return;
    }
    const actionRun = run;
    const actionRunID = actionRun.id;
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    setBusyAction(action);
    setError(null);
    setLastOperation(null);
    const idempotencyKey = getOrCreateOperationKey(
      actionRunID,
      action,
      actionRun.version,
    );
    const lifecycleRequest: RuntimeTeamRunLifecycleRequest = {
      expected_version: actionRun.version,
      reason: `web_team_run_${action}`,
    };
    const attemptRequest: RuntimeTeamRunAttemptRequest = {
      expected_version: actionRun.version,
      reason: `web_team_run_${action}`,
    };
    try {
      const response =
        action === "pause"
          ? await pauseRuntimeTeamRun(actionRunID, lifecycleRequest, {
              idempotencyKey,
              signal: controller.signal,
            })
          : action === "resume"
            ? await resumeRuntimeTeamRun(actionRunID, lifecycleRequest, {
                idempotencyKey,
                signal: controller.signal,
              })
            : action === "cancel"
              ? await cancelRuntimeTeamRun(actionRunID, lifecycleRequest, {
                  idempotencyKey,
                  signal: controller.signal,
                })
              : action === "retry"
                ? await retryRuntimeTeamRun(actionRunID, attemptRequest, {
                    idempotencyKey,
                    signal: controller.signal,
                  })
                : await replanRuntimeTeamRun(actionRunID, attemptRequest, {
                    idempotencyKey,
                    signal: controller.signal,
                  });
      clearOperationKey(actionRunID, action, actionRun.version);
      if (controller.signal.aborted || runRef.current.id !== actionRunID) {
        return;
      }
      setLastOperation(response.operation ?? null);
      onRunUpdated(response.run);
      if (action === "retry" || action === "replan") {
        onRunSelected(response.run.id);
      }
    } catch (mutationError) {
      if (controller.signal.aborted || runRef.current.id !== actionRunID) {
        return;
      }
      const conflict =
        mutationError instanceof RuntimeApiError &&
        mutationError.status === 409;
      setError(
        conflict
          ? t("panels.teamsPanels.runs.controlVersionConflict")
          : t("panels.teamsPanels.runs.controlFailed", {
              error:
                mutationError instanceof Error
                  ? mutationError.message
                  : t("panels.teamsPanels.runs.controlFailedUnknown"),
            }),
      );
      if (conflict) {
        await onRefreshRun();
      }
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        if (runRef.current.id === actionRunID) {
          setBusyAction(null);
        }
      }
    }
  }

  return (
    <section
      aria-labelledby="team-run-controls-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.controlsEyebrow")}
          </div>
          <h4
            id="team-run-controls-title"
            className="mt-1 text-sm font-semibold text-foreground"
          >
            {t("panels.teamsPanels.runs.controlsTitle")}
          </h4>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.controlsBoundary")}
          </p>
        </div>
        {lastOperation ? (
          <Badge>
            {t("panels.teamsPanels.runs.controlOperation", {
              kind: lastOperation.kind,
              status: lastOperation.status,
            })}
          </Badge>
        ) : null}
      </div>

      {!anyCapability ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.controlsUnsupported")}
        </p>
      ) : noApplicableActions ? (
        <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.controlsNoActions")}
        </p>
      ) : (
        <div className="mt-3 flex flex-wrap gap-2">
          {visibleActions.map((action) => {
            const busy = busyAction === action;
            const icon =
              action === "pause" ? (
                <PauseIcon size={14} aria-hidden="true" />
              ) : action === "resume" ? (
                <PlayIcon size={14} aria-hidden="true" />
              ) : action === "cancel" ? (
                <XCircleIcon size={14} aria-hidden="true" />
              ) : action === "retry" ? (
                <RotateCcwIcon size={14} aria-hidden="true" />
              ) : (
                <GitBranchIcon size={14} aria-hidden="true" />
              );
            return (
              <button
                key={action}
                type="button"
                onClick={() => void runAction(action)}
                disabled={busyAction !== null}
                className={cn(
                  "inline-flex min-h-11 items-center gap-1.5 rounded-control border px-3 py-2 text-sm font-medium transition disabled:cursor-wait disabled:opacity-60",
                  action === "cancel"
                    ? "border-accent-red/35 bg-accent-red/8 text-foreground hover:bg-accent-red/15"
                    : "border-border bg-surface-solid text-foreground hover:border-border-strong hover:bg-surface-soft-hover",
                )}
              >
                {icon}
                {busy
                  ? t(`panels.teamsPanels.runs.controlPending.${action}`)
                  : t(`panels.teamsPanels.runs.controlActions.${action}`)}
              </button>
            );
          })}
        </div>
      )}

      {error ? (
        <p
          role="alert"
          className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {error}
        </p>
      ) : null}
    </section>
  );
}