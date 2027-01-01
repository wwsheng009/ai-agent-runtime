import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { getAnalyticsMonitorHistory } from "@/api/runtime/analytics";
import { readAdminToken } from "@/lib/admin-token";
import type { MonitorHistory, SessionMetrics, UpstreamSessionProgress } from "@/types/runtime";
import { formatUsageNumber, formatUsageRate } from "./session-usage-panel-shared";

const action = "min-h-11 cursor-pointer px-2 text-accent-primary hover:underline disabled:cursor-default disabled:opacity-50";

type Props = {
  sessionId: string;
  metrics: SessionMetrics;
  thread: UpstreamSessionProgress;
  children: (page: MonitorHistory) => ReactNode;
};

// Mounted only on explicit expansion. The owning usage hook unmounts detail
// synchronously when the session or credential changes.
export function MonitorArchive({ sessionId, metrics, thread, children }: Props) {
  const { t } = useTranslation("usageAnalytics");
  const [cursors, setCursors] = useState<number[]>([]);
  const [windowId, setWindowId] = useState<number>();
  const [reload, setReload] = useState(0);
  const [page, setPage] = useState<MonitorHistory | null>();
  const { provider, generation } = thread;
  const { archive_id, revision } = metrics;
  const before = cursors.at(-1);

  useEffect(() => {
    if (!archive_id) return;
    const controller = new AbortController();
    const { signal } = controller;
    setPage(undefined);
    void getAnalyticsMonitorHistory(sessionId, {
      archive_id, provider, generation, before, window_id: windowId, adminToken: readAdminToken(), signal,
    }).then((data) => {
      if (signal.aborted) return;
      setPage(data.archive_id === archive_id && data.provider === provider && data.generation === generation && data.revision >= revision ? data : null);
    }).catch(() => { if (!signal.aborted) setPage(null); });
    return () => controller.abort();
  }, [archive_id, before, generation, provider, reload, revision, sessionId, windowId]);

  function filter(id?: number) {
    setCursors([]);
    setWindowId(id);
  }

  if (!archive_id) return <p>{t("monitor.gaps.legacy_ledger")}</p>;
  const pending = page === undefined;
  const next = page?.next_before;
  return (
    <div className="grid min-w-0 gap-2" aria-busy={pending}>
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" className={action} disabled={pending} onClick={() => setReload(reload + 1)}>{t(page === null ? "actions.retry" : "actions.refresh")}</button>
        {windowId != null && <button type="button" className={action} onClick={() => filter()}>{t("monitor.allWindows")}</button>}
        <div className="ml-auto flex items-center gap-2">
          <button type="button" className={action} disabled={pending || !cursors.length} onClick={() => setCursors(cursors.slice(0, -1))}>{t("sessions.previous")}</button>
          <span>{cursors.length + 1}</span>
          <button type="button" className={action} disabled={!next} onClick={() => next && setCursors([...cursors, next])}>{t("sessions.next")}</button>
        </div>
      </div>
      {pending ? <p role="status">{t("loading")}</p> : !page ? <p role="alert">{t("monitor.archiveError")}</p> : (
        <>
          <p role="status">{t("monitor.archived", {
            sends: `${page.archived}/${page.expected}`, tools: `${page.archived_tools}/${page.expected_tools}`, pending: String(page.pending),
          })}</p>
          {page.partial_reasons.map((reason) => <p className="text-analytics-warning" key={reason}>{t(`monitor.gaps.${reason}`)}</p>)}
          {!!page.retention_since && <p className="text-muted-foreground">{t("monitor.retained", { date: new Date(page.retention_since).toLocaleString() })}</p>}
          {page.windows.length > 0 && <div className="rounded-card bg-surface-softer p-2">
            <h5 className="font-medium">{t("monitor.trends")}</h5>
            {page.windows.map((w) => (
              <div key={w.window_id} className="flex flex-wrap items-center justify-between gap-x-3 border-t border-border">
                <button type="button" className={action} aria-pressed={windowId === w.window_id} onClick={() => filter(windowId == null ? w.window_id : undefined)}>
                  {t("monitor.byWindow", { n: String(w.window_id), attempts: String(w.attempts) })}
                </button>
                <span>{t("monitor.cache", {
                  rate: w.reported_input > 0 ? formatUsageRate(w.cache_read / w.reported_input) : "—",
                  reports: w.eligible ? `${w.cache_reports}/${w.eligible}` : "—",
                  bytes: formatUsageNumber(w.payload_bytes),
                })}</span>
              </div>
            ))}
          </div>}
          {children(page)}
        </>
      )}
    </div>
  );
}
