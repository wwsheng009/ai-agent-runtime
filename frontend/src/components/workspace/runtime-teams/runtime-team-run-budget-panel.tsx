import { RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import {
  getRuntimeTeamRunBudget,
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunBudget,
} from "@/lib/runtime-api";
import { cn } from "@/lib/utils";

type RuntimeTeamRunBudgetPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  run: RuntimeTeamRun;
};

export function RuntimeTeamRunBudgetPanel({
  capabilities,
  run,
}: RuntimeTeamRunBudgetPanelProps) {
  const { t } = useTranslation("workspace");
  const supported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "budget_hard_stop",
  );
  const [budget, setBudget] = useState<RuntimeTeamRunBudget | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [refreshEpoch, setRefreshEpoch] = useState(0);
  const controllerRef = useRef<AbortController | null>(null);
  const runIDRef = useRef(run.id);
  const loadedRunIDRef = useRef("");
  const tRef = useRef(t);
  runIDRef.current = run.id;
  tRef.current = t;

  const loadBudget = useCallback(async () => {
    if (!supported) {
      setBudget(null);
      setError(null);
      setIsLoading(false);
      return;
    }
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const requestedRunID = runIDRef.current;
    if (loadedRunIDRef.current !== requestedRunID) {
      loadedRunIDRef.current = requestedRunID;
      setBudget(null);
      setError(null);
    }
    setIsLoading(true);
    try {
      const response = await getRuntimeTeamRunBudget(requestedRunID, {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        runIDRef.current !== requestedRunID
      ) {
        return;
      }
      if (response.run_id !== requestedRunID || response.budget?.run_id !== requestedRunID) {
        setBudget(null);
        setError(tRef.current("panels.teamsPanels.runs.budgetInvalidResponse"));
        return;
      }
      setBudget(response.budget);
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
          : tRef.current("panels.teamsPanels.runs.budgetLoadFailed"),
      );
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        setIsLoading(false);
      }
    }
  }, [supported]);

  useEffect(() => {
    void loadBudget();
  }, [loadBudget, refreshEpoch, run.event_seq, run.id, run.version]);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  return (
    <section
      aria-labelledby="team-run-budget-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.budgetEyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h4
              id="team-run-budget-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.budgetTitle")}
            </h4>
            {supported && budget ? (
              budget.exhausted ? (
                <Badge>{t("panels.teamsPanels.runs.budgetExhausted")}</Badge>
              ) : budget.configured && budget.active ? (
                <Badge>{t("panels.teamsPanels.runs.budgetHealthy")}</Badge>
              ) : (
                <Badge>{t("panels.teamsPanels.runs.budgetInactive")}</Badge>
              )
            ) : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.budgetBoundary")}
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
            {t("panels.teamsPanels.runs.budgetRefresh")}
          </button>
        ) : null}
      </div>

      {!supported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.budgetUnsupported")}
        </p>
      ) : error ? (
        <p
          role="alert"
          className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.budgetError", { error })}
        </p>
      ) : isLoading && !budget ? (
        <p
          role="status"
          aria-live="polite"
          className="mt-3 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.budgetLoading")}
        </p>
      ) : budget ? (
        <BudgetContent budget={budget} />
      ) : null}
    </section>
  );
}

function BudgetContent({ budget }: { budget: RuntimeTeamRunBudget }) {
  const { t } = useTranslation("workspace");
  if (!budget.configured) {
    return (
      <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
        {t("panels.teamsPanels.runs.budgetUnlimited")}
      </p>
    );
  }
  const reason = budgetExhaustedReason(budget.exhausted_reason, t);
  return (
    <div className="mt-3 space-y-3">
      {!budget.active ? (
        <p className="rounded-control border border-dashed border-border px-3 py-2 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.runs.budgetNotActive")}
        </p>
      ) : null}
      {budget.exhausted ? (
        <p
          role="status"
          className="rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
        >
          {t("panels.teamsPanels.runs.budgetExhaustedWithReason", {
            reason,
          })}
        </p>
      ) : null}

      <div className="grid gap-2 sm:grid-cols-3">
        <BudgetMeter
          label={t("panels.teamsPanels.runs.budgetTokens")}
          used={formatCount(budget.used.tokens)}
          limit={formatLimit(budget.limits.token_budget, t)}
          remaining={
            budget.remaining.tokens === undefined
              ? t("panels.teamsPanels.runs.budgetUnlimitedValue")
              : formatCount(budget.remaining.tokens)
          }
          percent={budgetPercent(budget.used.tokens, budget.limits.token_budget)}
        />
        <BudgetMeter
          label={t("panels.teamsPanels.runs.budgetToolCalls")}
          used={formatCount(budget.used.tool_calls)}
          limit={formatLimit(budget.limits.tool_call_budget, t)}
          remaining={
            budget.remaining.tool_calls === undefined
              ? t("panels.teamsPanels.runs.budgetUnlimitedValue")
              : formatCount(budget.remaining.tool_calls)
          }
          percent={budgetPercent(
            budget.used.tool_calls,
            budget.limits.tool_call_budget,
          )}
        />
        <BudgetMeter
          label={t("panels.teamsPanels.runs.budgetWallTime")}
          used={formatSeconds(budget.used.elapsed_ms, t)}
          limit={
            budget.limits.wall_time_seconds > 0
              ? formatSeconds(
                  budget.limits.wall_time_seconds * 1000,
                  t,
                )
              : t("panels.teamsPanels.runs.budgetUnlimitedValue")
          }
          remaining={
            budget.remaining.wall_time_ms === undefined
              ? t("panels.teamsPanels.runs.budgetUnlimitedValue")
              : formatSeconds(budget.remaining.wall_time_ms, t)
          }
          percent={budgetPercent(
            budget.used.elapsed_ms,
            budget.limits.wall_time_seconds * 1000,
          )}
        />
      </div>
    </div>
  );
}

function BudgetMeter({
  label,
  used,
  limit,
  remaining,
  percent,
}: {
  label: string;
  used: string;
  limit: string;
  remaining: string;
  percent: number | null;
}) {
  const { t } = useTranslation("workspace");
  return (
    <div className="rounded-control border border-border bg-surface-solid px-3 py-2">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-semibold text-foreground">{label}</span>
        <span className="text-[11px] text-muted-foreground">
          {t("panels.teamsPanels.runs.budgetUsage", { used, limit })}
        </span>
      </div>
      {percent === null ? (
        <div className="mt-2 h-1.5 rounded-full bg-surface-softer" />
      ) : (
        <div
          className="mt-2 h-1.5 overflow-hidden rounded-full bg-surface-softer"
          role="progressbar"
          aria-label={label}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={Math.round(percent)}
        >
          <div
            className={cn(
              "h-full rounded-full",
              percent >= 100 ? "bg-accent-red" : "bg-accent-teal",
            )}
            style={{ width: `${percent}%` }}
          />
        </div>
      )}
      <div className="mt-1 text-[11px] text-muted-foreground">
        {t("panels.teamsPanels.runs.budgetRemaining", { remaining })}
      </div>
    </div>
  );
}

function budgetPercent(used: number, limit: number): number | null {
  if (!Number.isFinite(limit) || limit <= 0) {
    return null;
  }
  return Math.min(100, Math.max(0, (used / limit) * 100));
}

function formatCount(value: number): string {
  return Number.isFinite(value) ? String(Math.max(0, Math.trunc(value))) : "0";
}

function formatLimit(
  value: number,
  t: TFunction<"workspace">,
): string {
  if (!Number.isFinite(value) || value <= 0) {
    return t("panels.teamsPanels.runs.budgetUnlimitedValue");
  }
  return formatCount(value);
}

function formatSeconds(
  milliseconds: number,
  t: TFunction<"workspace">,
): string {
  const seconds = Math.max(0, Math.round(milliseconds / 1000));
  return t("panels.teamsPanels.runs.budgetSeconds", { seconds });
}

function budgetExhaustedReason(
  reason: string | undefined,
  t: TFunction<"workspace">,
): string {
  switch (reason) {
    case "token_budget":
      return t("panels.teamsPanels.runs.budgetReasons.token_budget");
    case "tool_call_budget":
      return t("panels.teamsPanels.runs.budgetReasons.tool_call_budget");
    case "wall_time":
      return t("panels.teamsPanels.runs.budgetReasons.wall_time");
    default:
      return t("panels.teamsPanels.runs.budgetReasons.unknown");
  }
}