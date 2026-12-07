import { RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import {
  isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunAttempts,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunAttempt,
} from "@/lib/runtime-api";
import { formatRelativeTimestamp } from "@/lib/utils";

import { useRuntimeTeamStatusLabels } from "./use-runtime-team-status-labels";

type RuntimeTeamRunAttemptsPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  run: RuntimeTeamRun;
};

export function RuntimeTeamRunAttemptsPanel({
  capabilities,
  run,
}: RuntimeTeamRunAttemptsPanelProps) {
  const { t } = useTranslation("workspace");
  const { labelStatus, labelPhase } = useRuntimeTeamStatusLabels();
  const supported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "attempt_lineage",
  );
  const [attempts, setAttempts] = useState<RuntimeTeamRunAttempt[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [refreshEpoch, setRefreshEpoch] = useState(0);
  const controllerRef = useRef<AbortController | null>(null);
  const requestedRunIDRef = useRef(run.id);
  const loadedRunIDRef = useRef("");
  const tRef = useRef(t);
  tRef.current = t;
  requestedRunIDRef.current = run.id;

  const loadAttempts = useCallback(async () => {
    if (!supported) {
      setAttempts([]);
      setError(null);
      setIsLoading(false);
      return;
    }
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const requestedRunID = requestedRunIDRef.current;
    if (loadedRunIDRef.current !== requestedRunID) {
      loadedRunIDRef.current = requestedRunID;
      setAttempts([]);
      setError(null);
    }
    setIsLoading(true);
    try {
      const response = await listRuntimeTeamRunAttempts(requestedRunID, {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        requestedRunIDRef.current !== requestedRunID
      ) {
        return;
      }
      if (response.run_id !== requestedRunID) {
        setAttempts([]);
        setError(tRef.current("panels.teamsPanels.runs.attemptsInvalidResponse"));
        return;
      }
      setAttempts(
        [...(response.attempts ?? [])].sort(
          (left, right) => left.attempt_number - right.attempt_number,
        ),
      );
      setError(null);
    } catch (loadError) {
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller
      ) {
        return;
      }
      setError(
        loadError instanceof Error
          ? loadError.message
          : tRef.current("panels.teamsPanels.runs.attemptsLoadFailed"),
      );
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        setIsLoading(false);
      }
    }
  }, [supported]);

  useEffect(() => {
    void loadAttempts();
  }, [loadAttempts, refreshEpoch, run.id]);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  return (
    <section
      aria-labelledby="team-run-attempts-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.attemptsEyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h4
              id="team-run-attempts-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.attemptsTitle")}
            </h4>
            {supported ? <Badge>{attempts.length}</Badge> : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.attemptsBoundary")}
          </p>
        </div>
        {supported ? (
          <button
            type="button"
            onClick={() => setRefreshEpoch((current) => current + 1)}
            disabled={isLoading}
            className="inline-flex min-h-11 shrink-0 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
          >
            <RefreshCcwIcon
              size={14}
              aria-hidden="true"
              className={isLoading ? "animate-spin" : ""}
            />
            {t("panels.teamsPanels.runs.attemptsRefresh")}
          </button>
        ) : null}
      </div>

      {!supported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.attemptsUnsupported")}
        </p>
      ) : error ? (
        <p
          role="alert"
          className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.attemptsError", { error })}
        </p>
      ) : isLoading && attempts.length === 0 ? (
        <p
          role="status"
          aria-live="polite"
          className="mt-3 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.attemptsLoading")}
        </p>
      ) : attempts.length === 0 ? (
        <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.attemptsEmpty")}
        </p>
      ) : (
        <ol className="mt-3 space-y-2">
          {attempts.map((attempt) => (
            <li
              key={`${attempt.run_id}-${attempt.attempt_number}`}
              className="rounded-control border border-border bg-surface-solid px-3 py-2.5"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="min-w-0">
                  <div className="break-words font-mono text-xs text-foreground">
                    {attempt.run_id}
                  </div>
                  <div className="mt-0.5 text-xs text-muted-foreground">
                    {t("panels.teamsPanels.runs.attemptNumber", {
                      number: attempt.attempt_number,
                    })}
                  </div>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge>{labelStatus(attempt.status)}</Badge>
                  <Badge>{labelPhase(attempt.phase)}</Badge>
                </div>
              </div>
              <dl className="mt-2 grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
                {attempt.retry_of_run_id ? (
                  <AttemptFact
                    label={t("panels.teamsPanels.runs.attemptParent")}
                    value={attempt.retry_of_run_id}
                  />
                ) : null}
                <AttemptFact
                  label={t("panels.teamsPanels.runs.attemptPlanRevision")}
                  value={
                    attempt.plan_edit_revision !== undefined
                      ? String(attempt.plan_edit_revision)
                      : "—"
                  }
                />
                <AttemptFact
                  label={t("panels.teamsPanels.runs.attemptSnapshot")}
                  value={attempt.execution_snapshot_checksum || "—"}
                />
                <AttemptFact
                  label={t("panels.teamsPanels.runs.attemptCreatedAt")}
                  value={formatRelativeTimestamp(attempt.created_at)}
                />
                <AttemptFact
                  label={t("panels.teamsPanels.runs.attemptStartedAt")}
                  value={
                    attempt.started_at
                      ? formatRelativeTimestamp(attempt.started_at)
                      : "—"
                  }
                />
                <AttemptFact
                  label={t("panels.teamsPanels.runs.attemptTerminalAt")}
                  value={
                    attempt.terminal_at
                      ? formatRelativeTimestamp(attempt.terminal_at)
                      : "—"
                  }
                />
              </dl>
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}

function AttemptFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 rounded-control border border-border bg-surface-softer px-2.5 py-2">
      <dt className="app-text-10 uppercase tracking-[0.1em] text-muted-foreground">
        {label}
      </dt>
      <dd className="mt-0.5 break-words font-mono text-[11px] text-foreground">
        {value}
      </dd>
    </div>
  );
}