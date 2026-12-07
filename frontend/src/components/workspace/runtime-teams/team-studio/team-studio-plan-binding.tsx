import { LoaderCircleIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  listRuntimeTeamPlanRevisions,
  listRuntimeTeamPlans,
} from "@/lib/runtime-api";
import type {
  RuntimeTeamPlan,
  RuntimeTeamPlanRevision,
} from "@/types/runtime";

export type TeamStudioPlanBindingSelection = {
  planId: string;
  planRevision: number | null;
};

export type TeamStudioPlanBindingStatus = {
  loading: boolean;
  error: string | null;
};

type TeamStudioPlanBindingProps = {
  disabled?: boolean;
  /**
   * 跨面板导流用：从 Plan 详情页跳转过来时预绑定该计划。
   * 只在首次加载完计划目录后生效一次，之后完全交给用户操作。
   */
  initialPlanId?: string;
  /** 与 initialPlanId 搭配，指定要预选的修订号；缺省用 latest_revision。 */
  initialPlanRevision?: number | null;
  onSelectionChange: (selection: TeamStudioPlanBindingSelection) => void;
  onStatusChange: (status: TeamStudioPlanBindingStatus) => void;
};

function errorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

export function TeamStudioPlanBinding({
  disabled = false,
  initialPlanId,
  initialPlanRevision = null,
  onSelectionChange,
  onStatusChange,
}: TeamStudioPlanBindingProps) {
  const { t } = useTranslation("workspace");
  const [plans, setPlans] = useState<RuntimeTeamPlan[]>([]);
  const [selectedPlanId, setSelectedPlanId] = useState("");
  const [revisions, setRevisions] = useState<RuntimeTeamPlanRevision[]>([]);
  const [selectedRevision, setSelectedRevision] = useState("");
  const [isLoadingPlans, setIsLoadingPlans] = useState(true);
  const [isLoadingRevisions, setIsLoadingRevisions] = useState(false);
  const [catalogError, setCatalogError] = useState<string | null>(null);
  const [revisionError, setRevisionError] = useState<string | null>(null);
  const planRequestSequence = useRef(0);
  const revisionRequestSequence = useRef(0);
  const revisionController = useRef<AbortController | null>(null);
  const selectionCallback = useRef(onSelectionChange);
  const statusCallback = useRef(onStatusChange);
  const translation = useRef(t);

  selectionCallback.current = onSelectionChange;
  statusCallback.current = onStatusChange;
  translation.current = t;

  function reportSelection(planId: string, planRevision: number | null) {
    selectionCallback.current({ planId, planRevision });
  }

  function reportStatus(status: TeamStudioPlanBindingStatus) {
    statusCallback.current(status);
  }

  useEffect(() => {
    const controller = new AbortController();
    const sequence = planRequestSequence.current + 1;
    planRequestSequence.current = sequence;

    setIsLoadingPlans(true);
    setCatalogError(null);
    void listRuntimeTeamPlans({
      status: "compiled",
      signal: controller.signal,
    })
      .then((response) => {
        if (
          controller.signal.aborted ||
          planRequestSequence.current !== sequence
        ) {
          return;
        }
        setPlans(
          (response.plans ?? []).filter((plan) => plan.status === "compiled"),
        );
      })
      .catch((loadError: unknown) => {
        if (
          !controller.signal.aborted &&
          planRequestSequence.current === sequence
        ) {
          setCatalogError(
            errorMessage(
              loadError,
              translation.current(
                "panels.teamsPanels.studio.planBindingCatalogFailed",
              ),
            ),
          );
        }
      })
      .finally(() => {
        if (
          !controller.signal.aborted &&
          planRequestSequence.current === sequence
        ) {
          setIsLoadingPlans(false);
        }
      });

    return () => controller.abort();
  }, []);

  // 跨面板导流：计划目录加载完成后，按 URL 携带的 plan 预绑定一次。
  // 用 appliedInitialRef 保证只执行一次，避免覆盖用户后续的手动选择。
  const appliedInitialRef = useRef("");
  useEffect(() => {
    if (isLoadingPlans || catalogError) {
      return;
    }
    const wanted = initialPlanId?.trim() ?? "";
    if (!wanted || appliedInitialRef.current === wanted) {
      return;
    }
    if (!plans.some((plan) => plan.id === wanted)) {
      appliedInitialRef.current = wanted;
      return;
    }
    appliedInitialRef.current = wanted;
    handlePlanChange(wanted, initialPlanRevision);
    // handlePlanChange 是稳定语义的本地函数，仅依赖目录状态即可。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [catalogError, initialPlanId, initialPlanRevision, isLoadingPlans, plans]);

  useEffect(() => {
    return () => {
      revisionController.current?.abort();
      revisionController.current = null;
      revisionRequestSequence.current += 1;
    };
  }, []);

  function handlePlanChange(planId: string, preferredRevisionHint?: number | null) {
    revisionController.current?.abort();
    revisionController.current = null;
    const sequence = revisionRequestSequence.current + 1;
    revisionRequestSequence.current = sequence;

    setSelectedPlanId(planId);
    setRevisions([]);
    setSelectedRevision("");
    setRevisionError(null);
    reportSelection(planId, null);

    if (!planId) {
      setIsLoadingRevisions(false);
      reportStatus({ loading: false, error: null });
      return;
    }

    const plan = plans.find((candidate) => candidate.id === planId);
    const controller = new AbortController();
    revisionController.current = controller;
    setIsLoadingRevisions(true);
    reportStatus({ loading: true, error: null });

    void listRuntimeTeamPlanRevisions(planId, { signal: controller.signal })
      .then((response) => {
        if (
          controller.signal.aborted ||
          revisionRequestSequence.current !== sequence
        ) {
          return;
        }
        if (response.plan_id !== planId) {
          throw new Error(
            translation.current(
              "panels.teamsPanels.studio.planBindingInvalidRevisionResponse",
            ),
          );
        }

        const availableRevisions = [...(response.revisions ?? [])];
        if (
          availableRevisions.some(
            (revision) =>
              revision.plan_id !== planId ||
              !Number.isInteger(revision.revision) ||
              revision.revision <= 0,
          )
        ) {
          throw new Error(
            translation.current(
              "panels.teamsPanels.studio.planBindingInvalidRevisionResponse",
            ),
          );
        }
        availableRevisions.sort((left, right) => right.revision - left.revision);
        if (availableRevisions.length === 0) {
          throw new Error(
            translation.current(
              "panels.teamsPanels.studio.planBindingNoRevisions",
            ),
          );
        }

        const preferredRevision =
          availableRevisions.find(
            (revision) =>
              typeof preferredRevisionHint === "number" &&
              revision.revision === preferredRevisionHint,
          ) ??
          availableRevisions.find(
            (revision) => revision.revision === plan?.latest_revision,
          ) ??
          availableRevisions[0];
        setRevisions(availableRevisions);
        setSelectedRevision(String(preferredRevision.revision));
        setRevisionError(null);
        reportSelection(planId, preferredRevision.revision);
        reportStatus({ loading: false, error: null });
      })
      .catch((loadError: unknown) => {
        if (
          controller.signal.aborted ||
          revisionRequestSequence.current !== sequence
        ) {
          return;
        }
        const message = errorMessage(
          loadError,
          translation.current(
            "panels.teamsPanels.studio.planBindingRevisionsFailed",
          ),
        );
        setRevisionError(message);
        reportSelection(planId, null);
        reportStatus({ loading: false, error: message });
      })
      .finally(() => {
        if (
          !controller.signal.aborted &&
          revisionRequestSequence.current === sequence
        ) {
          setIsLoadingRevisions(false);
        }
      });
  }

  function handleRevisionChange(value: string) {
    const revisionNumber = Number(value);
    const revision = revisions.find(
      (candidate) => candidate.revision === revisionNumber,
    );
    if (
      !selectedPlanId ||
      !revision ||
      revision.plan_id !== selectedPlanId ||
      !Number.isInteger(revisionNumber) ||
      revisionNumber <= 0
    ) {
      setSelectedRevision("");
      reportSelection(selectedPlanId, null);
      reportStatus({
        loading: false,
        error: translation.current(
          "panels.teamsPanels.studio.planBindingRevision",
        ),
      });
      return;
    }

    setSelectedRevision(value);
    setRevisionError(null);
    reportSelection(selectedPlanId, revisionNumber);
    reportStatus({ loading: false, error: null });
  }

  const selectedPlan = plans.find((plan) => plan.id === selectedPlanId);

  return (
    <fieldset
      aria-busy={isLoadingPlans || isLoadingRevisions}
      className="mt-4 rounded-card border border-accent-primary-border/50 bg-accent-primary-soft/20 p-3"
    >
      <legend className="px-1 text-xs font-semibold uppercase tracking-[0.12em] text-foreground">
        {t("panels.teamsPanels.studio.planBindingTitle")}
      </legend>
      <p className="mb-3 mt-1 text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.studio.planBindingHint")}
      </p>
      <div className="grid gap-2 sm:grid-cols-2">
        <label className="block text-xs text-muted-foreground">
          {t("panels.teamsPanels.studio.planBindingPlan")}
          <select
            aria-label={t("panels.teamsPanels.studio.planBindingPlan")}
            className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus-visible:border-accent-primary-border focus-visible:ring-2 focus-visible:ring-ring"
            disabled={disabled || isLoadingPlans}
            value={selectedPlanId}
            onChange={(event) => handlePlanChange(event.target.value)}
          >
            <option value="">
              {t("panels.teamsPanels.studio.planBindingStandalone")}
            </option>
            {plans.map((plan) => (
              <option key={plan.id} value={plan.id}>
                {t("panels.teamsPanels.studio.planBindingPlanOption", {
                  goal: plan.goal || plan.id,
                  id: plan.id,
                  revision: String(plan.latest_revision),
                })}
              </option>
            ))}
          </select>
        </label>
        <label className="block text-xs text-muted-foreground">
          {t("panels.teamsPanels.studio.planBindingRevision")}
          <select
            aria-label={t("panels.teamsPanels.studio.planBindingRevision")}
            className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus-visible:border-accent-primary-border focus-visible:ring-2 focus-visible:ring-ring"
            disabled={disabled || !selectedPlanId || isLoadingRevisions}
            value={selectedRevision}
            onChange={(event) => handleRevisionChange(event.target.value)}
          >
            <option value="">
              {isLoadingRevisions
                ? t("panels.teamsPanels.studio.planBindingLoadingRevisions")
                : t("panels.teamsPanels.studio.planBindingRevisionPlaceholder")}
            </option>
            {revisions.map((revision) => (
              <option key={revision.id} value={String(revision.revision)}>
                {t("panels.teamsPanels.studio.planBindingRevisionOption", {
                  revision: String(revision.revision),
                  hash: revision.content_hash.trim()
                    ? revision.content_hash.trim().slice(0, 12)
                    : "—",
                })}
              </option>
            ))}
          </select>
        </label>
      </div>
      {isLoadingPlans ? (
        <p
          className="mt-2 flex items-center gap-1.5 text-xs text-muted-foreground"
          role="status"
        >
          <LoaderCircleIcon
            aria-hidden="true"
            className="motion-safe:animate-spin"
            size={13}
          />
          {t("panels.teamsPanels.studio.planBindingLoading")}
        </p>
      ) : null}
      {isLoadingRevisions ? (
        <p className="mt-2 text-xs leading-5 text-muted-foreground" role="status">
          {t("panels.teamsPanels.studio.planBindingLoadingRevisions")}
        </p>
      ) : null}
      {catalogError ? (
        <p
          className="mt-2 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-2.5 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {t("panels.teamsPanels.studio.planBindingCatalogUnavailable", {
            error: catalogError,
          })}
        </p>
      ) : null}
      {revisionError ? (
        <p
          className="mt-2 rounded-control border border-accent-red/25 bg-accent-red/8 px-2.5 py-2 text-xs leading-5 text-muted-foreground"
          role="alert"
        >
          {revisionError}
        </p>
      ) : null}
      {!isLoadingPlans && !catalogError && plans.length === 0 ? (
        <p className="mt-2 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.studio.planBindingEmpty")}
        </p>
      ) : null}
      {selectedPlan && selectedRevision ? (
        <p className="mt-2 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.studio.planBindingSelected", {
            plan: selectedPlan.id,
            revision: selectedRevision,
          })}
        </p>
      ) : null}
    </fieldset>
  );
}
