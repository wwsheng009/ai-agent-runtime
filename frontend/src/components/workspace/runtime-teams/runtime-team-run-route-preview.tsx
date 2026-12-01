import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { type RuntimeTeamRoutePreview } from "@/lib/runtime-api";

function routePreviewString(
  route: Record<string, unknown> | undefined,
  field: string,
) {
  const value = route?.[field];
  return typeof value === "string" && value.trim() ? value : null;
}

export function RunRoutePreviewList({
  previews,
}: {
  previews: RuntimeTeamRoutePreview[];
}) {
  const { t } = useTranslation("workspace");

  return (
    <div className="space-y-2">
      <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
        {t("panels.teamsPanels.runs.routePreviews")}
      </div>
      {previews.map((preview, index) => {
        const provider = routePreviewString(preview.route, "provider");
        const model = routePreviewString(preview.route, "model");
        const reasoningEffort = routePreviewString(
          preview.route,
          "reasoning_effort",
        );
        const source = routePreviewString(preview.route, "source");
        const fallbackReason = routePreviewString(
          preview.route,
          "fallback_reason",
        );
        const error =
          preview.error ?? routePreviewString(preview.route, "error");
        const warnings = Array.isArray(preview.route?.warnings)
          ? preview.route.warnings.filter(
              (warning): warning is string =>
                typeof warning === "string" && warning.trim().length > 0,
            )
          : [];
        const fallbackUsed =
          preview.route?.fallback_used === true ||
          routePreviewString(preview.route, "fallback_used") === "true";
        const fields = [
          provider
            ? {
                label: t("panels.teamsPanels.details.preflight.provider"),
                value: provider,
              }
            : null,
          model
            ? {
                label: t("panels.teamsPanels.details.preflight.model"),
                value: model,
              }
            : null,
          reasoningEffort
            ? {
                label: t(
                  "panels.teamsPanels.details.preflight.reasoningEffort",
                ),
                value: reasoningEffort,
              }
            : null,
          source
            ? {
                label: t("panels.teamsPanels.details.preflight.routeSource"),
                value: source,
              }
            : null,
        ].filter(
          (field): field is { label: string; value: string } => field !== null,
        );

        return (
          <article
            key={`${preview.task_id ?? "task"}-${preview.teammate_id ?? "member"}-${index}`}
            className="rounded-control border border-border bg-surface-solid px-3 py-2"
          >
            <div className="flex flex-wrap items-center gap-1.5">
              <Badge>{preview.capability}</Badge>
              {preview.task_id ? (
                <span className="font-mono text-[11px] text-muted-foreground">
                  {t("panels.teamsPanels.runs.routePreviewTask", {
                    id: preview.task_id,
                  })}
                </span>
              ) : null}
              {preview.teammate_id ? (
                <span className="font-mono text-[11px] text-muted-foreground">
                  {t("panels.teamsPanels.runs.routePreviewTeammate", {
                    id: preview.teammate_id,
                  })}
                </span>
              ) : null}
              {preview.session_id ? (
                <span className="font-mono text-[11px] text-muted-foreground">
                  {t("panels.teamsPanels.runs.routePreviewSession", {
                    id: preview.session_id,
                  })}
                </span>
              ) : null}
            </div>
            {fields.length > 0 ? (
              <dl className="mt-2 grid gap-2 sm:grid-cols-2">
                {fields.map((field) => (
                  <div key={field.label} className="min-w-0">
                    <dt className="app-text-11 uppercase tracking-[0.1em] text-muted-foreground">
                      {field.label}
                    </dt>
                    <dd className="mt-0.5 break-words font-mono text-xs text-foreground">
                      {field.value}
                    </dd>
                  </div>
                ))}
              </dl>
            ) : null}
            {fallbackUsed || fallbackReason ? (
              <p className="mt-1.5 text-xs leading-5 text-muted-foreground">
                {t("panels.teamsPanels.runs.routePreviewFallback", {
                  reason: fallbackReason ?? "—",
                })}
              </p>
            ) : null}
            {warnings.length > 0 ? (
              <p className="mt-1.5 text-xs leading-5 text-muted-foreground">
                {t("panels.teamsPanels.runs.routePreviewWarnings", {
                  warnings: warnings.join(", "),
                })}
              </p>
            ) : null}
            {error ? (
              <p className="mt-1.5 text-xs leading-5 text-accent-red">
                {t("panels.teamsPanels.runs.routePreviewError", { error })}
              </p>
            ) : null}
          </article>
        );
      })}
    </div>
  );
}
