import {
  ArchiveIcon,
  LoaderCircleIcon,
  PlusIcon,
  RefreshCcwIcon,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  getRuntimeTeamPlan,
  getRuntimeTeamPlanRevision,
  listRuntimeTeamPlanRevisions,
  listRuntimeTeamPlans,
} from "@/api/runtime/teams";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type { RuntimeTeamPlan, RuntimeTeamPlanRevision } from "@/types/runtime";
import { subscribeRuntimeTeamPlansChanged } from "@/lib/runtime-team-plans-sync";
import { cn } from "@/lib/utils";

import { TeamPlanCompileDialog } from "./team-plan-compile-dialog";
import {
  PlanDetailsView,
  type TeamPlanDetails,
} from "./team-plans-panel-content";

function getErrorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

function planStatusClass(status: RuntimeTeamPlan["status"]): string {
  if (status === "compiled") {
    return "border-accent-teal/25 bg-accent-teal/10 text-accent-teal";
  }
  return "border-accent-gold/25 bg-accent-gold/10 text-accent-orange";
}

function planStatusLabel(
  status: RuntimeTeamPlan["status"],
  translate: (key: string) => string,
): string {
  if (status === "compiled") {
    return translate("panels.teamsPanels.plans.status.compiled");
  }
  return status;
}

export function TeamPlansPanel({
  className,
  onCreateRunFromPlan,
}: {
  className?: string;
  /** 跨面板导流：交给上层跳转到「运行」并预绑定该计划。 */
  onCreateRunFromPlan?: (planId: string, revision: number | null) => void;
}) {
  const { t } = useTranslation("workspace");
  const [plans, setPlans] = useState<RuntimeTeamPlan[]>([]);
  const [selectedPlanId, setSelectedPlanId] = useState<string | null>(null);
  const [details, setDetails] = useState<TeamPlanDetails | null>(null);
  const [selectedRevision, setSelectedRevision] = useState<number | null>(null);
  const [selectedRevisionDetails, setSelectedRevisionDetails] =
    useState<RuntimeTeamPlanRevision | null>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isLoadingDetails, setIsLoadingDetails] = useState(false);
  const [isLoadingRevision, setIsLoadingRevision] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [revisionError, setRevisionError] = useState<string | null>(null);
  const [isCompileOpen, setIsCompileOpen] = useState(false);
  const selectedPlanIdRef = useRef<string | null>(null);
  const catalogSequence = useRef(0);
  const detailsSequence = useRef(0);
  const revisionSequence = useRef(0);
  const revisionController = useRef<AbortController | null>(null);
  selectedPlanIdRef.current = selectedPlanId;

  const refreshCatalog = useCallback(async () => {
    const sequence = catalogSequence.current + 1;
    catalogSequence.current = sequence;
    setIsRefreshing(true);
    setError(null);
    try {
      const response = await listRuntimeTeamPlans();
      if (catalogSequence.current !== sequence) {
        return;
      }
      setPlans(response.plans ?? []);
      const currentSelectedPlanId = selectedPlanIdRef.current;
      if (
        currentSelectedPlanId &&
        !(response.plans ?? []).some(
          (plan) => plan.id === currentSelectedPlanId,
        )
      ) {
        setSelectedPlanId(null);
      }
    } catch (loadError) {
      if (catalogSequence.current === sequence) {
        setError(
          getErrorMessage(loadError, t("panels.teamsPanels.plans.loadFailed")),
        );
      }
    } finally {
      if (catalogSequence.current === sequence) {
        setIsLoading(false);
        setIsRefreshing(false);
      }
    }
  }, [t]);

  useEffect(() => {
    void refreshCatalog();
  }, [refreshCatalog]);

  // 从模板面板编译出来的计划不会经过本面板的 onCompiled，
  // 需要靠广播事件补一次目录刷新。
  useEffect(
    () => subscribeRuntimeTeamPlansChanged(() => void refreshCatalog()),
    [refreshCatalog],
  );

  useEffect(
    () => () => {
      revisionController.current?.abort();
    },
    [],
  );

  useEffect(() => {
    if (!selectedPlanId) {
      detailsSequence.current += 1;
      setDetails(null);
      setSelectedRevision(null);
      setSelectedRevisionDetails(null);
      setIsLoadingDetails(false);
      setRevisionError(null);
      return;
    }

    const controller = new AbortController();
    const sequence = detailsSequence.current + 1;
    detailsSequence.current = sequence;
    setIsLoadingDetails(true);
    setError(null);
    setRevisionError(null);
    setSelectedRevision(null);
    setSelectedRevisionDetails(null);

    void Promise.all([
      getRuntimeTeamPlan(selectedPlanId, { signal: controller.signal }),
      listRuntimeTeamPlanRevisions(selectedPlanId, {
        signal: controller.signal,
      }),
    ])
      .then(([planResponse, revisionsResponse]) => {
        if (
          controller.signal.aborted ||
          detailsSequence.current !== sequence
        ) {
          return;
        }
        const revisions = revisionsResponse.revisions ?? [];
        const latestRevision =
          planResponse.revision ??
          revisions.find(
            (revision) =>
              revision.revision === planResponse.plan.latest_revision,
          ) ??
          null;
        setDetails({
          capabilities:
            planResponse.capabilities ?? revisionsResponse.capabilities,
          plan: planResponse.plan,
          revision: latestRevision,
          revisions,
        });
        setSelectedRevision(latestRevision?.revision ?? null);
        setSelectedRevisionDetails(latestRevision);
      })
      .catch((loadError) => {
        if (!controller.signal.aborted && detailsSequence.current === sequence) {
          setError(
            getErrorMessage(
              loadError,
              t("panels.teamsPanels.plans.loadDetailsFailed"),
            ),
          );
        }
      })
      .finally(() => {
        if (
          !controller.signal.aborted &&
          detailsSequence.current === sequence
        ) {
          setIsLoadingDetails(false);
        }
      });

    return () => controller.abort();
  }, [selectedPlanId, t]);

  function clearSelection() {
    detailsSequence.current += 1;
    revisionSequence.current += 1;
    revisionController.current?.abort();
    revisionController.current = null;
    setSelectedPlanId(null);
    setDetails(null);
    setSelectedRevision(null);
    setSelectedRevisionDetails(null);
    setRevisionError(null);
  }

  async function inspectRevision(revisionNumber: number) {
    if (
      !details ||
      !Number.isInteger(revisionNumber) ||
      revisionNumber <= 0
    ) {
      return;
    }
    revisionController.current?.abort();
    const controller = new AbortController();
    revisionController.current = controller;
    const sequence = revisionSequence.current + 1;
    revisionSequence.current = sequence;
    setSelectedRevision(revisionNumber);
    setSelectedRevisionDetails(null);
    setIsLoadingRevision(true);
    setRevisionError(null);
    try {
      const response = await getRuntimeTeamPlanRevision(
        details.plan.id,
        revisionNumber,
        { signal: controller.signal },
      );
      if (
        controller.signal.aborted ||
        revisionSequence.current !== sequence
      ) {
        return;
      }
      if (
        response.revision.plan_id !== details.plan.id ||
        response.revision.revision !== revisionNumber
      ) {
        throw new Error(
          t("panels.teamsPanels.plans.invalidRevisionResponse"),
        );
      }
      setSelectedRevisionDetails(response.revision);
    } catch (loadError) {
      if (!controller.signal.aborted && revisionSequence.current === sequence) {
        setRevisionError(
          getErrorMessage(
            loadError,
            t("panels.teamsPanels.plans.loadRevisionFailed"),
          ),
        );
      }
    } finally {
      if (!controller.signal.aborted && revisionSequence.current === sequence) {
        setIsLoadingRevision(false);
      }
    }
  }

  const selectedPlan = plans.find((plan) => plan.id === selectedPlanId);
  const translate = (key: string) => String(t(key as never));
  const graph = selectedRevisionDetails;

  return (
    <section className={cn("space-y-3", className)}>
      <div className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {t("panels.teamsPanels.plans.eyebrow")}
          </div>
          <h2 className="mt-1 text-base font-semibold text-foreground">
            {t("panels.teamsPanels.plans.title")}
          </h2>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.plans.description")}
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <Button
            className="min-h-11"
            size="sm"
            variant="ghost"
            onClick={() => setIsCompileOpen(true)}
          >
            <PlusIcon aria-hidden="true" size={14} />
            {t("panels.teamsPanels.plans.compileOpen")}
          </Button>
          <Button
            aria-label={t("panels.teamsPanels.plans.refresh")}
            className="min-h-11 min-w-11"
            disabled={isRefreshing}
            size="sm"
            variant="ghost"
            onClick={() => void refreshCatalog()}
          >
            <RefreshCcwIcon
              aria-hidden="true"
              className={cn(isRefreshing && "animate-spin")}
              size={14}
            />
            <span className="sr-only sm:not-sr-only">
              {t("panels.teamsPanels.plans.refresh")}
            </span>
          </Button>
        </div>
      </div>

      {isCompileOpen ? (
        <TeamPlanCompileDialog
          onClose={() => setIsCompileOpen(false)}
          onCompiled={(planId) => {
            setIsCompileOpen(false);
            setSelectedPlanId(planId);
            void refreshCatalog();
          }}
        />
      ) : null}

      {error ? (
        <div
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="alert"
        >
          {error}
        </div>
      ) : null}

      <div className="grid gap-3 xl:grid-cols-[minmax(15rem,0.38fr)_minmax(0,1fr)]">
        <aside className="space-y-3 rounded-panel-lg border border-border bg-surface-softer p-3">
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-sm font-semibold text-foreground">
              {t("panels.teamsPanels.plans.catalogTitle")}
            </h3>
            <Badge>{plans.length}</Badge>
          </div>
          {isLoading ? (
            <p className="text-xs text-muted-foreground">
              {t("panels.teamsPanels.plans.loading")}
            </p>
          ) : plans.length === 0 && !error ? (
            <div className="rounded-card border border-dashed border-border px-3 py-3 text-xs leading-5 text-muted-foreground">
              <p>{t("panels.teamsPanels.plans.empty")}</p>
              <button
                className="mt-2 inline-flex min-h-11 items-center gap-1.5 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-2.5 py-1.5 text-xs font-medium text-foreground transition hover:bg-accent-teal/20"
                type="button"
                onClick={() => setIsCompileOpen(true)}
              >
                <PlusIcon aria-hidden="true" size={13} />
                {t("panels.teamsPanels.plans.emptyAction")}
              </button>
            </div>
          ) : (
            <div className="space-y-1.5">
              {plans.map((plan) => (
                <button
                  key={plan.id}
                  type="button"
                  aria-pressed={selectedPlanId === plan.id}
                  className={cn(
                    "min-h-11 w-full rounded-card border px-3 py-2 text-left transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    selectedPlanId === plan.id
                      ? "border-accent-primary-border bg-accent-primary-soft"
                      : "border-border bg-surface-soft hover:border-border-strong hover:bg-surface-soft-hover",
                  )}
                  onClick={() => {
                    setSelectedPlanId(plan.id);
                    setRevisionError(null);
                  }}
                >
                  <span className="flex items-start justify-between gap-2">
                    <span className="min-w-0">
                      <span className="block break-words text-sm font-medium text-foreground">
                        {plan.goal}
                      </span>
                      <span className="mt-0.5 block break-all text-[11px] text-muted-foreground">
                        {`${plan.blueprint_definition_id} · v${plan.blueprint_version}`}
                      </span>
                    </span>
                    <span
                      className={cn(
                        "shrink-0 rounded-full border px-1.5 py-0.5 text-[10px] uppercase tracking-[0.08em]",
                        planStatusClass(plan.status),
                      )}
                    >
                      {planStatusLabel(plan.status, translate)}
                    </span>
                  </span>
                  <span className="mt-2 block text-[11px] text-muted-foreground">
                    {t("panels.teamsPanels.plans.latestRevision", {
                      revision: String(plan.latest_revision),
                    })}
                  </span>
                </button>
              ))}
            </div>
          )}
        </aside>

        <div className="min-w-0">
          {isLoadingDetails ? (
            <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-4 text-sm text-muted-foreground">
              <LoaderCircleIcon
                aria-hidden="true"
                className="mr-2 inline animate-spin"
                size={14}
              />
              {t("panels.teamsPanels.plans.loadingDetails")}
            </div>
          ) : details && selectedPlan ? (
            <PlanDetailsView
              details={details}
              graph={graph}
              isLoadingRevision={isLoadingRevision}
              onClear={clearSelection}
              onCreateRun={
                onCreateRunFromPlan
                  ? (plan, revision) =>
                      onCreateRunFromPlan(plan.id, revision)
                  : undefined
              }
              onInspectRevision={(revision) => void inspectRevision(revision)}
              revisionError={revisionError}
              selectedRevision={selectedRevision}
            />
          ) : selectedPlan && error ? (
            <div
              className="rounded-panel-lg border border-accent-gold/25 bg-accent-gold/8 px-3.5 py-4 text-sm leading-6 text-muted-foreground"
              role="alert"
            >
              {error}
            </div>
          ) : (
            <div className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-3.5 py-8 text-center">
              <ArchiveIcon
                aria-hidden="true"
                className="mx-auto text-muted-foreground"
                size={20}
              />
              <p className="mt-2 text-sm font-medium text-foreground">
                {t("panels.teamsPanels.plans.noSelection")}
              </p>
              <p className="mx-auto mt-1 max-w-md text-xs leading-5 text-muted-foreground">
                {t("panels.teamsPanels.plans.noSelectionHint")}
              </p>
            </div>
          )}
        </div>
      </div>
    </section>
  );
}
