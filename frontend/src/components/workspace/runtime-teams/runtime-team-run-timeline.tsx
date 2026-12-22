import { RefreshCcwIcon } from "lucide-react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import {
  describeEventPayload,
  prettyEventType,
} from "./runtime-team-run-format";
import { formatRelativeTimestamp } from "@/lib/utils";
import {
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";

import { useRuntimeTeamRunTimeline } from "./use-team-run-timeline";

type TeamRunTimelineProps = {
  capabilities: RuntimeTeamProductCapabilities;
  run: RuntimeTeamRun;
};

export function RuntimeTeamRunTimeline({
  capabilities,
  run,
}: TeamRunTimelineProps) {
  const { t } = useTranslation("workspace");
  const supported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_event_cursor",
  );
  const {
    connection,
    error,
    events,
    isLoading,
    refresh,
  } = useRuntimeTeamRunTimeline(run, capabilities);

  return (
    <section
      aria-labelledby="team-run-timeline-title"
      className="mt-4 rounded-card border border-border bg-surface-softer p-3"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
            {t("panels.teamsPanels.runs.timelineEyebrow")}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <h4
              id="team-run-timeline-title"
              className="text-sm font-semibold text-foreground"
            >
              {t("panels.teamsPanels.runs.timelineTitle")}
            </h4>
            <Badge>{events.length}</Badge>
            {supported ? (
              <span role="status" className="text-xs text-muted-foreground">
                {connectionLabel(connection, t)}
              </span>
            ) : null}
          </div>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.timelineBoundary")}
          </p>
        </div>
        {supported ? (
          <button
            type="button"
            onClick={refresh}
            disabled={isLoading}
            className="inline-flex min-h-11 shrink-0 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-wait disabled:opacity-60"
          >
            <RefreshCcwIcon
              size={14}
              aria-hidden="true"
              className={isLoading ? "motion-safe:animate-spin" : ""}
            />
            {t("panels.teamsPanels.runs.timelineRefresh")}
          </button>
        ) : null}
      </div>

      {!supported ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.runs.timelineUnsupported")}
        </p>
      ) : (
        <>
          {error ? (
            <p
              role="alert"
              className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.timelineError", { error })}
            </p>
          ) : null}
          {isLoading && events.length === 0 ? (
            <p
              role="status"
              aria-live="polite"
              className="mt-3 text-sm leading-6 text-muted-foreground"
            >
              {t("panels.teamsPanels.runs.timelineLoading")}
            </p>
          ) : events.length === 0 ? (
            <p className="mt-3 rounded-control border border-dashed border-border px-3 py-2 text-sm leading-6 text-muted-foreground">
              {t("panels.teamsPanels.runs.timelineEmpty")}
            </p>
          ) : (
            <ol className="mt-3 max-h-[28rem] space-y-1.5 overflow-y-auto pr-1">
              {events.map((event) => (
                <li
                  key={`${event.seq}-${event.type}`}
                  className="rounded-control border border-border bg-surface-solid px-3 py-2"
                >
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                      <div className="break-words app-text-13 font-semibold text-foreground">
                        {prettyEventType(event.type)}
                        {event.type === "team.summary" &&
                        (event.payload?.used_fallback === true ||
                          event.payload?.summary_source === "fallback") ? (
                          <span className="ml-2 text-xs font-medium">
                            {t("panels.teamsPanels.runs.summaryFallback")}
                          </span>
                        ) : null}
                      </div>
                      <div className="mt-0.5 break-words text-xs leading-5 text-muted-foreground">
                        {describeEventPayload(event)}
                      </div>
                    </div>
                    <div className="shrink-0 text-right">
                      <div className="app-text-10 uppercase tracking-[0.12em] text-muted-foreground">
                        {t("panels.teamsPanels.runs.timelineSeq", {
                          seq: event.seq,
                        })}
                      </div>
                      <div className="mt-1 text-xs text-muted-foreground">
                        {formatRelativeTimestamp(event.timestamp)}
                      </div>
                    </div>
                  </div>
                </li>
              ))}
            </ol>
          )}
        </>
      )}
    </section>
  );
}

function connectionLabel(
  connection: ReturnType<typeof useRuntimeTeamRunTimeline>["connection"],
  t: TFunction<"workspace">,
): string {
  switch (connection) {
    case "streaming":
      return t("panels.teamsPanels.runs.timelineConnection.streaming");
    case "polling":
      return t("panels.teamsPanels.runs.timelineConnection.polling");
    case "reconnecting":
      return t("panels.teamsPanels.runs.timelineConnection.reconnecting");
    case "loading":
      return t("panels.teamsPanels.runs.timelineConnection.loading");
    case "error":
      return t("panels.teamsPanels.runs.timelineConnection.error");
    case "idle":
      return t("panels.teamsPanels.runs.timelineConnection.idle");
    case "settled":
      return t("panels.teamsPanels.runs.timelineConnection.settled");
    case "more":
      return t("panels.teamsPanels.runs.timelineConnection.more");
    default:
      return t("panels.teamsPanels.runs.timelineConnection.unsupported");
  }
}
