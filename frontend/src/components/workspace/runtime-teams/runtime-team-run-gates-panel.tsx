import { RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import {
  isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunGates,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunGate,
} from "@/lib/runtime-api";
import { cn } from "@/lib/utils";

type RuntimeTeamRunGatesPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  run: RuntimeTeamRun;
};

export function RuntimeTeamRunGatesPanel({
  capabilities,
  run,
}: RuntimeTeamRunGatesPanelProps) {
  const { t } = useTranslation("workspace");
  const supported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "gate_read",
  );
  const gateRuntime = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "gate_runtime",
  );
  const boundedFix = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "bounded_fix_cycle",
  );
  const [gates, setGates] = useState<RuntimeTeamRunGate[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [refreshEpoch, setRefreshEpoch] = useState(0);
  const controllerRef = useRef<AbortController | null>(null);
  const runIDRef = useRef(run.id);
  const loadedRunIDRef = useRef("");
  const tRef = useRef(t);
  tRef.current = t;
  runIDRef.current = run.id;

  const loadGates = useCallback(async () => {
    if (!supported) {
      setGates([]);
      setError(null);
      setIsLoading(false);
      return;
    }
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const requestedRunID = runIDRef.current;
    setIsLoading(true);
    try {
      const response = await listRuntimeTeamRunGates(requestedRunID, {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        runIDRef.current !== requestedRunID
      ) {
        return;
      }
      if (response.run_id !== requestedRunID) {
        setGates([]);
        setError(tRef.current("panels.teamsPanels.runs.gatesInvalidResponse"));
        return;
      }
      setGates(response.gates ?? []);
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
          : tRef.current("panels.teamsPanels.runs.gatesLoadFailed"),
      );
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        setIsLoading(false);
      }
    }
  }, [supported]);

  useEffect(() => {
    if (loadedRunIDRef.current !== run.id) {
      loadedRunIDRef.current = run.id;
      setGates([]);
      setError(null);
    }
    void loadGates();
  }, [loadGates, refreshEpoch, run.event_seq, run.id, run.version]);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  return (
    <section
      aria-labelledby="team-run-gates-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.gatesEyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h4
              id="team-run-gates-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.gatesTitle")}
            </h4>
            {supported ? <Badge>{gates.length}</Badge> : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.gatesBoundary")}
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
            {t("panels.teamsPanels.runs.gatesRefresh")}
          </button>
        ) : null}
      </div>

      {!supported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.gatesUnsupported")}
        </p>
      ) : (
        <>
          {gateRuntime ? (
            <p className="mt-3 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.runs.gatesRuntimeSupported")}
            </p>
          ) : (
            <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.gatesRuntimeUnsupported")}
            </p>
          )}
          {!boundedFix ? (
            <p className="mt-2 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.runs.gatesBoundedFixUnsupported")}
            </p>
          ) : null}
          {error ? (
            <p
              role="alert"
              className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.gatesError", { error })}
            </p>
          ) : null}
          {isLoading && gates.length === 0 ? (
            <p
              role="status"
              aria-live="polite"
              className="mt-3 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.gatesLoading")}
            </p>
          ) : gates.length === 0 ? (
            <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.gatesEmpty")}
            </p>
          ) : (
            <ul className="mt-3 space-y-2">
              {gates.map((gate) => (
                <GateCard gate={gate} key={gate.id} />
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
}

function GateCard({ gate }: { gate: RuntimeTeamRunGate }) {
  const { t } = useTranslation("workspace");
  const findings = gate.findings ?? [];
  return (
    <li className="rounded-control border border-border bg-surface-solid px-3 py-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-words text-sm font-semibold text-foreground">
            {gate.gate_key}
          </div>
          <div className="mt-0.5 break-words font-mono text-[11px] text-muted-foreground">
            {gate.phase_key}
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          <span
            className={cn(
              "rounded-full border px-2 py-0.5 app-text-11 uppercase tracking-[0.1em]",
              gate.status === "approved"
                ? "border-accent-teal/30 bg-accent-teal/10 text-accent-teal"
                : gate.status === "failed"
                  ? "border-accent-red/30 bg-accent-red/8 text-foreground"
                  : gate.status === "fix_required"
                    ? "border-accent-gold/30 bg-accent-gold/10 text-foreground"
                    : "border-border bg-surface-softer text-muted-foreground",
            )}
          >
            {gateStatusLabel(gate.status, t)}
          </span>
          {gate.verdict ? <Badge>{gate.verdict}</Badge> : null}
        </div>
      </div>

      <dl className="mt-3 grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
        <GateFact
          label={t("panels.teamsPanels.runs.gateCondition")}
          value={gate.condition || "—"}
        />
        <GateFact
          label={t("panels.teamsPanels.runs.gateOnFail")}
          value={gate.on_fail || "—"}
        />
        <GateFact
          label={t("panels.teamsPanels.runs.gateReviewer")}
          value={gate.reviewer_member_key || "—"}
        />
        <GateFact
          label={t("panels.teamsPanels.runs.gateReviewTask")}
          value={gate.review_task_id || "—"}
        />
        <GateFact
          label={t("panels.teamsPanels.runs.gateFixCycle")}
          value={`${gate.fix_cycle} / ${gate.max_fix_cycles}`}
        />
        <GateFact
          label={t("panels.teamsPanels.runs.gateVersion")}
          value={String(gate.version)}
        />
      </dl>

      <div className="mt-3">
        <div className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
          {t("panels.teamsPanels.runs.gateFindings", { count: findings.length })}
        </div>
        {findings.length === 0 ? (
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.gateNoFindings")}
          </p>
        ) : (
          <ul className="mt-2 space-y-1.5">
            {findings.map((finding, index) => (
              <li
                key={`${finding.summary}-${finding.file ?? ""}-${finding.line ?? ""}-${index}`}
                className="rounded-control border border-border bg-surface-softer px-2.5 py-2 text-xs leading-5 text-foreground"
              >
                <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
                  {finding.severity ? (
                    <span className="font-mono text-[10px] uppercase tracking-[0.08em] text-muted-foreground">
                      {finding.severity}
                    </span>
                  ) : null}
                  {finding.file ? (
                    <span className="break-all font-mono text-[10px] text-muted-foreground">
                      {finding.file}
                      {finding.line !== undefined ? `:${finding.line}` : ""}
                    </span>
                  ) : null}
                </div>
                <p className="mt-1 break-words">{finding.summary}</p>
              </li>
            ))}
          </ul>
        )}
      </div>
    </li>
  );
}

function GateFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 rounded-control border border-border bg-surface-softer px-2.5 py-2">
      <dt className="app-text-10 uppercase tracking-[0.1em] text-muted-foreground">
        {label}
      </dt>
      <dd className="mt-0.5 break-words text-xs text-foreground">{value}</dd>
    </div>
  );
}

function gateStatusLabel(
  status: string,
  t: TFunction<"workspace">,
): string {
  switch (status) {
    case "pending":
      return t("panels.teamsPanels.runs.gateStatus.pending");
    case "waiting_review":
      return t("panels.teamsPanels.runs.gateStatus.waiting_review");
    case "approved":
      return t("panels.teamsPanels.runs.gateStatus.approved");
    case "fix_required":
      return t("panels.teamsPanels.runs.gateStatus.fix_required");
    case "failed":
      return t("panels.teamsPanels.runs.gateStatus.failed");
    default:
      return status || t("panels.teamsPanels.runs.gateStatus.unknown");
  }
}