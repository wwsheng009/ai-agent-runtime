// UX 改造 P0-3：补齐 Plan 创建入口。
// `compileRuntimeTeamPlan` 早已实现（api/runtime/team-product-plans.ts:33）却在组件层
// 零调用，导致 Plan 面板纯只读、用户无法在 UI 产生 Plan，Blueprint → Plan 链条断裂。
// 本对话框只做三件事：选一个已发布的 Blueprint 版本 → 填一句 goal → 编译。
import { LoaderCircleIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  compileRuntimeTeamPlan,
  listRuntimeTeamDefinitions,
} from "@/api/runtime/teams";
import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import type { RuntimeTeamDefinition } from "@/types/runtime";

type CompileCandidate = {
  definitionId: string;
  label: string;
  version: number;
};

function errorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

function createCompileKey(): string {
  const cryptoApi = globalThis.crypto;
  if (cryptoApi && typeof cryptoApi.randomUUID === "function") {
    return `web-team-plan-compile-${cryptoApi.randomUUID()}`;
  }
  return `web-team-plan-compile-${Date.now()}-${Math.random().toString(36).slice(2)}`;
}

/** 已发布（published_version > 0）的 Blueprint 才能被编译成 Plan。 */
function buildCandidates(
  definitions: readonly RuntimeTeamDefinition[],
): CompileCandidate[] {
  const candidates: CompileCandidate[] = [];
  for (const definition of definitions) {
    const version = definition.published_version ?? 0;
    if (!Number.isInteger(version) || version <= 0) {
      continue;
    }
    candidates.push({
      definitionId: definition.id,
      label: definition.name?.trim()
        ? `${definition.name.trim()} · v${version}`
        : `${definition.id} · v${version}`,
      version,
    });
  }
  return candidates;
}

export function TeamPlanCompileDialog({
  initialDefinitionId,
  initialVersion,
  onClose,
  onCompiled,
}: {
  /** 从模板面板「发布后下一步」进来时预选该模板，避免用户再找一遍。 */
  initialDefinitionId?: string;
  initialVersion?: number;
  onClose: () => void;
  onCompiled: (planId: string) => void;
}) {
  const { t } = useTranslation("workspace");
  const [candidates, setCandidates] = useState<CompileCandidate[]>([]);
  const [selectedKey, setSelectedKey] = useState("");
  const [goal, setGoal] = useState("");
  const [isLoadingCatalog, setIsLoadingCatalog] = useState(true);
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const idempotencyKey = useRef(createCompileKey());
  useDialogLifecycle(true, onClose);

  useEffect(() => {
    const controller = new AbortController();
    setIsLoadingCatalog(true);
    setError(null);
    void listRuntimeTeamDefinitions({ signal: controller.signal })
      .then((response) => {
        if (controller.signal.aborted) {
          return;
        }
        const next = buildCandidates(response.definitions ?? []);
        setCandidates(next);
        const preferred = initialDefinitionId
          ? next.find(
              (candidate) =>
                candidate.definitionId === initialDefinitionId &&
                (initialVersion === undefined ||
                  candidate.version === initialVersion),
            )
          : undefined;
        const fallback = preferred ?? next[0];
        setSelectedKey(
          fallback ? `${fallback.definitionId}@${fallback.version}` : "",
        );
      })
      .catch((loadError: unknown) => {
        if (controller.signal.aborted) {
          return;
        }
        setError(
          errorMessage(
            loadError,
            t("panels.teamsPanels.plans.compileCatalogFailed"),
          ),
        );
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setIsLoadingCatalog(false);
        }
      });
    return () => controller.abort();
  }, [initialDefinitionId, initialVersion, t]);

  const handleSubmit = useCallback(async () => {
    const selected = candidates.find(
      (candidate) => `${candidate.definitionId}@${candidate.version}` === selectedKey,
    );
    const trimmedGoal = goal.trim();
    if (!selected) {
      setError(t("panels.teamsPanels.plans.compileSelectRequired"));
      return;
    }
    if (!trimmedGoal) {
      setError(t("panels.teamsPanels.plans.compileGoalRequired"));
      return;
    }
    setIsSubmitting(true);
    setError(null);
    try {
      const response = await compileRuntimeTeamPlan(
        {
          blueprint_id: selected.definitionId,
          blueprint_version: selected.version,
          goal: trimmedGoal,
        },
        { idempotencyKey: idempotencyKey.current },
      );
      onCompiled(response.plan.id);
    } catch (submitError) {
      setError(
        errorMessage(
          submitError,
          t("panels.teamsPanels.plans.compileFailed"),
        ),
      );
    } finally {
      setIsSubmitting(false);
    }
  }, [candidates, goal, onCompiled, selectedKey, t]);

  return (
    <DialogOverlay onDismiss={onClose}>
      <DialogPanel
        aria-labelledby="team-plan-compile-title"
        aria-modal="true"
        className="max-w-lg"
        role="dialog"
      >
        <div className="border-b border-border px-4 py-3">
          <h2
            id="team-plan-compile-title"
            className="text-base font-semibold text-foreground"
          >
            {t("panels.teamsPanels.plans.compileTitle")}
          </h2>
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.plans.compileHint")}
          </p>
        </div>

        <div className="min-h-0 flex-1 space-y-3 overflow-y-auto px-4 py-3">
          {isLoadingCatalog ? (
            <p className="flex items-center gap-2 text-xs text-muted-foreground">
              <LoaderCircleIcon
                aria-hidden="true"
                className="animate-spin"
                size={13}
              />
              {t("panels.teamsPanels.plans.compileLoadingCatalog")}
            </p>
          ) : candidates.length === 0 ? (
            <p className="rounded-card border border-dashed border-border px-3 py-3 text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.plans.compileNoBlueprint")}
            </p>
          ) : (
            <label className="block text-xs text-muted-foreground">
              {t("panels.teamsPanels.plans.compileBlueprintLabel")}
              <select
                className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
                value={selectedKey}
                onChange={(event) => setSelectedKey(event.currentTarget.value)}
              >
                {candidates.map((candidate) => (
                  <option
                    key={`${candidate.definitionId}@${candidate.version}`}
                    value={`${candidate.definitionId}@${candidate.version}`}
                  >
                    {candidate.label}
                  </option>
                ))}
              </select>
            </label>
          )}

          <label className="block text-xs text-muted-foreground">
            {t("panels.teamsPanels.plans.compileGoalLabel")}
            <textarea
              className="mt-1 block w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm leading-6 text-foreground outline-none focus:border-accent-teal/60"
              placeholder={t("panels.teamsPanels.plans.compileGoalPlaceholder")}
              rows={3}
              value={goal}
              onChange={(event) => setGoal(event.currentTarget.value)}
            />
          </label>

          {error ? (
            <p
              className="rounded-card border border-accent-orange/25 bg-accent-orange/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
              role="alert"
            >
              {error}
            </p>
          ) : null}
        </div>

        <div className="flex items-center justify-end gap-2 border-t border-border px-4 py-3">
          <button
            className="min-h-11 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
            type="button"
            onClick={onClose}
          >
            {t("panels.teamsPanels.plans.compileCancel")}
          </button>
          <button
            className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-wait disabled:opacity-60"
            disabled={
              isSubmitting || isLoadingCatalog || candidates.length === 0
            }
            type="button"
            onClick={() => void handleSubmit()}
          >
            {isSubmitting
              ? t("panels.teamsPanels.plans.compileSubmitting")
              : t("panels.teamsPanels.plans.compileSubmit")}
          </button>
        </div>
      </DialogPanel>
    </DialogOverlay>
  );
}
