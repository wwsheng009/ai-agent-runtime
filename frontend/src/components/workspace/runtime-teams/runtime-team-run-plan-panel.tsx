import { RefreshCcwIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { RuntimeApiError } from "@/api/runtime/shared";
import { Badge } from "@/components/ui/badge";
import {
  getRuntimeTeamRunPlan,
  isRuntimeTeamProductCapabilitySupported,
  updateRuntimeTeamRunPlan,
  type RuntimeTeamPlanConfig,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";

import {
  PlanEditor,
  PlanFacts,
  PlanGraph,
} from "./runtime-team-run-plan-sections";
import { RuntimeTeamRunPlanProposal } from "./runtime-team-run-plan-proposal";
import { isGoalDrivenTeamRun } from "./runtime-team-run-plan-proposal-state";
import { useRuntimeTeamRunPlanProposalApply } from "./use-runtime-team-run-plan-proposal-apply";

type RuntimeTeamRunPlanPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  onRefreshRun: () => Promise<RuntimeTeamRun | null> | void;
  onRunUpdated: (run: RuntimeTeamRun) => void;
  run: RuntimeTeamRun;
};

function planConfigFromRunSnapshot(
  run: RuntimeTeamRun,
): RuntimeTeamPlanConfig | null {
  const snapshot = run.config_snapshot as Record<string, unknown> | undefined;
  const plan = snapshot?.plan_config;
  if (!plan || typeof plan !== "object" || Array.isArray(plan)) {
    return null;
  }
  return plan as RuntimeTeamPlanConfig;
}

function planSourceFromRunSnapshot(run: RuntimeTeamRun): "compiled" | "manual" {
  const snapshot = run.config_snapshot as Record<string, unknown> | undefined;
  return snapshot?.plan_source === "manual" ? "manual" : "compiled";
}

export function RuntimeTeamRunPlanPanel({
  capabilities,
  onRefreshRun,
  onRunUpdated,
  run,
}: RuntimeTeamRunPlanPanelProps) {
  const { t } = useTranslation("workspace");
  const supported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_plan_read",
  );
  const editable = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_plan_edit",
  );
  const plannerSupported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "planner_compile",
  );
  const [snapshotPlan, setSnapshotPlan] = useState<RuntimeTeamPlanConfig | null>(
    null,
  );
  const [planSource, setPlanSource] = useState<"compiled" | "manual">(
    "compiled",
  );
  const [planContentHash, setPlanContentHash] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [refreshEpoch, setRefreshEpoch] = useState(0);
  const [editOpen, setEditOpen] = useState(false);
  const [editText, setEditText] = useState("");
  const [saveError, setSaveError] = useState<string | null>(null);
  const [isSaving, setIsSaving] = useState(false);
  const controllerRef = useRef<AbortController | null>(null);
  const loadedRunIDRef = useRef("");
  const runRef = useRef(run);
  runRef.current = run;
  const tRef = useRef(t);
  tRef.current = t;

  const loadPlan = useCallback(async () => {
    if (!supported) {
      setSnapshotPlan(null);
      setPlanSource("compiled");
      setPlanContentHash("");
      setError(null);
      setIsLoading(false);
      return;
    }
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const requestedRun = runRef.current;
    if (loadedRunIDRef.current !== requestedRun.id) {
      loadedRunIDRef.current = requestedRun.id;
      setSnapshotPlan(null);
      setPlanSource("compiled");
      setPlanContentHash("");
      setError(null);
      setEditOpen(false);
    }
    setIsLoading(true);
    try {
      const response = await getRuntimeTeamRunPlan(requestedRun.id, {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        runRef.current.id !== requestedRun.id
      ) {
        return;
      }
      if (response.run?.id !== requestedRun.id) {
        setError(tRef.current("panels.teamsPanels.runs.planInvalidResponse"));
        return;
      }
      setSnapshotPlan(planConfigFromRunSnapshot(response.run));
      setPlanSource(planSourceFromRunSnapshot(response.run));
      setPlanContentHash(response.run.plan_content_hash ?? "");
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
          : tRef.current("panels.teamsPanels.runs.planLoadFailed"),
      );
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        setIsLoading(false);
      }
    }
  }, [supported]);

  useEffect(() => {
    void loadPlan();
  }, [loadPlan, refreshEpoch, run.id, run.version]);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  const plan = snapshotPlan;
  const isDraft =
    run.status.trim().toLowerCase() === "draft" &&
    run.phase.trim().toLowerCase() === "draft";
  const frozen = !isDraft;
  const canEdit = supported && editable && isDraft && plan !== null;
  const canPropose =
    supported &&
    editable &&
    plannerSupported &&
    isDraft &&
    isGoalDrivenTeamRun(run);
  const {
    applyError: proposalApplyError,
    applyProposal,
    isApplying: isApplyingProposal,
  } = useRuntimeTeamRunPlanProposalApply({
    canApply: canPropose,
    disabled: isSaving,
    onApplied: (response) => {
      setSnapshotPlan(planConfigFromRunSnapshot(response.run));
      setPlanSource(planSourceFromRunSnapshot(response.run));
      setPlanContentHash(response.run.plan_content_hash ?? "");
      setEditOpen(false);
      onRunUpdated(response.run);
    },
    onApplyStarted: () => controllerRef.current?.abort(),
    onRefreshRun,
    run,
  });

  function openEditor() {
    if (!plan) {
      return;
    }
    setEditText(JSON.stringify(plan, null, 2));
    setSaveError(null);
    setEditOpen(true);
  }

  async function savePlan() {
    if (!canEdit || isSaving || isApplyingProposal || !plan) {
      return;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(editText);
    } catch {
      setSaveError(t("panels.teamsPanels.runs.planInvalidJson"));
      return;
    }
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      setSaveError(t("panels.teamsPanels.runs.planInvalidJson"));
      return;
    }
    const requestedRun = runRef.current;
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    setIsSaving(true);
    setSaveError(null);
    try {
      const response = await updateRuntimeTeamRunPlan(
        requestedRun.id,
        {
          expected_version: requestedRun.version,
          plan: parsed as RuntimeTeamPlanConfig,
        },
        { signal: controller.signal },
      );
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        runRef.current.id !== requestedRun.id
      ) {
        return;
      }
      if (response.run?.id !== requestedRun.id) {
        setSaveError(t("panels.teamsPanels.runs.planInvalidResponse"));
        return;
      }
      setSnapshotPlan(planConfigFromRunSnapshot(response.run));
      setPlanSource(planSourceFromRunSnapshot(response.run));
      setPlanContentHash(response.run.plan_content_hash ?? "");
      setEditOpen(false);
      onRunUpdated(response.run);
    } catch (saveFailure) {
      if (
        controller.signal.aborted ||
        controllerRef.current !== controller ||
        runRef.current.id !== requestedRun.id
      ) {
        return;
      }
      if (
        saveFailure instanceof RuntimeApiError &&
        saveFailure.status === 409
      ) {
        setSaveError(t("panels.teamsPanels.runs.planVersionConflict"));
        await onRefreshRun();
      } else {
        setSaveError(
          t("panels.teamsPanels.runs.planSaveFailed", {
            error:
              saveFailure instanceof Error
                ? saveFailure.message
                : t("panels.teamsPanels.runs.controlFailedUnknown"),
          }),
        );
      }
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        setIsSaving(false);
      }
    }
  }

  return (
    <section
      aria-labelledby="team-run-plan-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.planEyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h4
              id="team-run-plan-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.planTitle")}
            </h4>
            {frozen && plan ? (
              <Badge>{t("panels.teamsPanels.runs.planBoundBadge")}</Badge>
            ) : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.planBoundary")}
          </p>
        </div>
        <div className="flex shrink-0 flex-wrap gap-2">
          {supported ? (
            <button
              type="button"
              onClick={() => setRefreshEpoch((current) => current + 1)}
              disabled={isLoading || isSaving || isApplyingProposal}
              className="inline-flex min-h-11 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
            >
              <RefreshCcwIcon
                size={14}
                aria-hidden="true"
                className={isLoading ? "animate-spin" : ""}
              />
              {t("panels.teamsPanels.runs.planRefresh")}
            </button>
          ) : null}
          {canEdit ? (
            <button
              type="button"
              onClick={editOpen ? () => setEditOpen(false) : openEditor}
              disabled={isSaving || isApplyingProposal}
              className="min-h-11 rounded-control border border-border px-3 py-2 text-xs font-medium text-foreground transition hover:border-border-strong hover:bg-surface-soft-hover disabled:cursor-wait disabled:opacity-60"
            >
              {editOpen
                ? t("panels.teamsPanels.runs.planCloseEditor")
                : t("panels.teamsPanels.runs.planOpenEditor")}
            </button>
          ) : null}
        </div>
      </div>

      {!supported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.planUnsupported")}
        </p>
      ) : (
        <>
          {!editable && isDraft ? (
            <p className="mt-3 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.runs.planEditUnsupported")}
            </p>
          ) : null}
          {frozen ? (
            <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.planFrozen")}
            </p>
          ) : null}
          {error ? (
            <p
              role="alert"
              className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.planError", { error })}
            </p>
          ) : null}
          {canPropose ? (
            <RuntimeTeamRunPlanProposal
              applyError={proposalApplyError}
              isApplying={isApplyingProposal}
              onApply={applyProposal}
              run={run}
            />
          ) : null}
          {isLoading && !plan ? (
            <p
              role="status"
              aria-live="polite"
              className="mt-3 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.planLoading")}
            </p>
          ) : !plan ? (
            <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.planEmpty")}
            </p>
          ) : (
            <>
              <PlanFacts
                plan={plan}
                planContentHash={planContentHash}
                planSource={planSource}
                t={t}
              />
              {editOpen ? (
                <PlanEditor
                  editText={editText}
                  isSaving={isSaving}
                  onChange={setEditText}
                  onSave={() => void savePlan()}
                  saveError={saveError}
                  t={t}
                />
              ) : (
                <PlanGraph plan={plan} t={t} />
              )}
            </>
          )}
        </>
      )}
    </section>
  );
}
