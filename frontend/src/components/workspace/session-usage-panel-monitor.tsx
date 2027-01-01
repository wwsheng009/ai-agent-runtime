import { useState } from "react";
import { useTranslation } from "react-i18next";

import type { SessionAssessment, SessionBudgetSummary, SessionMetrics, SessionMetricTotals, UpstreamSessionProgress } from "@/types/runtime";
import { formatUsageDuration, formatUsageNumber, formatUsageRate } from "./session-usage-panel-shared";
import { MonitorArchive } from "./session-usage-panel-archive";

function numberText(value?: number | null) {
  return value == null ? "—" : String(value);
}

function stamp(ms?: number) {
  return ms ? new Date(ms).toLocaleString() : "—";
}

export function BudgetLabel({ budget }: { budget?: SessionBudgetSummary }) {
  const { t } = useTranslation("usageAnalytics");
  if (!budget) return <span className="text-muted-foreground">{t("monitor.unknown")}</span>;
  return (
    <div className="text-xs leading-5 tabular-nums">
      <div>{t("monitor.generation", { n: numberText(budget.generation) })} · {t(`monitor.${budget.requirements || "unknown"}`)}</div>
      {(["turns", "calls"] as const).map((key) => {
        const value = budget[key];
        return value && <div key={key} className={value.until_handoff === 0 ? "text-analytics-warning" : undefined}>
          {t(`monitor.${key}`)} {value.used}/{value.limit}
          {value.until_handoff === 0 && ` · ${t("monitor.handoff")}`}
        </div>;
      })}
      {budget.missing_pairs && <div>{t("monitor.pairs")}</div>}
      {budget.partial && <div className="text-analytics-warning">{t("monitor.partial")}</div>}
    </div>
  );
}

function Assessment({ value }: { value?: SessionAssessment }) {
  const { t } = useTranslation("usageAnalytics");
  const checks = value?.checks ?? [];
  const status = value?.status || "unknown";
  return (
    <div className="grid gap-1">
      <h4 className="font-semibold">
        {t("monitor.minimum")} · {t(`monitor.${status}`)}
        {checks.length > 0 && value?.passed != null && ` ${value.passed}/${checks.length}`}
      </h4>
      <dl className="grid gap-x-6 gap-y-1 @lg:grid-cols-2">
        {checks.map((check) => {
          const known = check.status === "met" || check.status === "unmet";
          return (
            <div key={check.name} className="flex flex-wrap items-baseline justify-between gap-x-2">
              <dt>{t(`monitor.${check.name}`)}</dt>
              <dd className={check.status === "unmet" ? "text-analytics-warning" : "text-muted-foreground"}>
                {known ? `${check.actual ?? "—"}/${check.minimum ?? "—"}` : t("monitor.unknown")}
                {check.status === "unmet" && check.missing > 0 && ` · ${t("monitor.short", { n: numberText(check.missing) })}`}
              </dd>
            </div>
          );
        })}
      </dl>
    </div>
  );
}

function Totals({ value: v }: { value: SessionMetricTotals }) {
  const { t } = useTranslation("usageAnalytics");
  const cache = v.reported_input > 0 && v.cache_read != null ? formatUsageRate(v.cache_read / v.reported_input) : "—";
  return (
    <div className="grid gap-x-5 gap-y-1 text-muted-foreground @2xl:grid-cols-2">
      <p>{t("monitor.users", { messages: numberText(v.user_messages), batches: numberText(v.user_interactions), turns: numberText(v.assistant_turns) })}</p>
      <p>{t("monitor.sends", { logical: numberText(v.logical_requests), sent: numberText(v.model_attempts), retry: numberText(v.retry_attempts), compact: numberText(v.compact_attempts) })}</p>
      <p>{t("monitor.tools", { executed: numberText(v.tool_executions), paired: numberText(v.tool_pairs), failed: numberText(v.tool_failures), continuations: numberText(v.tool_continuations) })}</p>
      <p>{t("monitor.cache", { rate: cache, reports: v.successes > 0 && v.cache_reports != null ? `${v.cache_reports}/${v.successes}` : "—", bytes: formatUsageNumber(v.payload_bytes) })}</p>
    </div>
  );
}

function Thread({ value: v }: { value: UpstreamSessionProgress }) {
  const { t } = useTranslation("usageAnalytics");
  return (
    <div className="grid min-w-0 gap-3">
      <div className="grid gap-2 @lg:grid-cols-2">
        {(["turns", "calls"] as const).map((key) => {
          const allowance = v[key];
          const limit = key === "calls" ? v.policy?.auto_compact_call_limit : v.policy?.auto_compact_assistant_turn_limit;
          return (
            <div key={key} className="rounded-card border border-border bg-surface-softer px-2.5 py-2">
              <div className="flex flex-wrap justify-between gap-x-2 font-medium">
                <span>{t(`monitor.${key}`)}</span>
                <span>{v.unknown ? t("monitor.unknown") : allowance ? `${allowance.used}/${allowance.limit}` : limit ? t("monitor.unknown") : t("monitor.off")}</span>
              </div>
              {!v.unknown && allowance && (
                <p className={allowance.until_handoff === 0 ? "text-analytics-warning" : "text-muted-foreground"}>
                  {t("monitor.remaining", { left: numberText(allowance.remaining), until: numberText(allowance.until_handoff) })}
                </p>
              )}
            </div>
          );
        })}
      </div>
      <div>
        <p>{t("monitor.pending", { n: numberText(v.pending), uncertain: numberText(v.uncertain), pairs: numberText(v.pending_pairs) })}</p>
        {v.unknown && <p className="text-analytics-warning">{t("monitor.partial")}</p>}
      </div>
      <Assessment value={v.unknown && v.requirements?.status === "met" ? undefined : v.requirements} />
      {!v.unknown && <Totals value={v} />}
    </div>
  );
}

type Request = NonNullable<SessionMetrics["requests"]>[number];

function Timeline({ sessionId, metrics, thread }: { sessionId?: string; metrics: SessionMetrics; thread: UpstreamSessionProgress }) {
  const { t } = useTranslation("usageAnalytics");
  const [archive, setArchive] = useState(false);
  const matches = (row: { provider: string; generation: number }) => row.provider === thread.provider && row.generation === thread.generation;
  const requests = (metrics.requests ?? []).filter(matches).reverse();
  const tools = (metrics.tools ?? []).filter(matches);
  return (
    <section className="grid min-w-0 gap-2 border-t border-border pt-2">
      <div className="flex flex-wrap items-center justify-between gap-x-2">
        <h4 className="font-semibold">{archive ? t("monitor.archive") : `${t("monitor.timeline")} · ${requests.length}`}</h4>
        {sessionId && <button type="button" className="min-h-11 cursor-pointer px-2 text-accent-primary hover:underline" onClick={() => setArchive(!archive)}>
          {t(archive ? "monitor.recent" : "monitor.archive")}
        </button>}
      </div>
      {archive && sessionId ? (
        <MonitorArchive sessionId={sessionId} metrics={metrics} thread={thread}>
          {(page) => <Records requests={page.requests} tools={page.tools} turns={page.turns} archived />}
        </MonitorArchive>
      ) : (
        <>
          {(thread.model_attempts > requests.length || thread.tool_executions > tools.length) && <p className="text-analytics-warning">{t("monitor.truncated")}</p>}
          <Records requests={requests} tools={tools} turns={metrics.recent_turns} />
        </>
      )}
    </section>
  );
}

type Receipts = NonNullable<SessionMetrics["tools"]>;
type RecordsProps = {
  requests: Request[];
  tools: Receipts;
  turns?: SessionMetrics["recent_turns"];
  archived?: boolean;
};

function Records({ requests, tools, turns, archived }: RecordsProps) {
  const { t } = useTranslation("usageAnalytics");
  const [page, setPage] = useState(0);
  const pages = Math.max(1, Math.ceil(requests.length / 10));
  const index = Math.min(page, pages - 1);
  const groups = new Map<number, Request[]>();
  const known = new Set(requests.map(r => r.id));
  const detached = tools.filter(tool => !tool.request_id || !known.has(tool.request_id));
  for (const r of requests.slice(index * 10, index * 10 + 10)) {
    // Old snapshots, prewarms and compactions have no attributable turn.
    const key = r.turn_ref || -r.id;
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key)!.push(r);
  }
  return (
    <>
      {requests.some(r => r.turn_ref) && <p className="text-muted-foreground">{t("monitor.turnHint")}</p>}
      {[...groups].map(([key, rows]) => {
        const turn = turns?.[key];
        // Legacy servers supply only individual records. Never present that
        // page's counts as the total for a turn that might span other pages.
        const failed = turn?.tool_failures ?? tools.filter(tool => tool.failed && rows.some(r => r.id === tool.request_id)).length;
        const empty = turn?.no_output ?? rows.filter(r => r.status === "no_output").length;
        const uncertain = turn?.uncertain ?? rows.filter(r => r.status === "uncertain").length;
        const issue = turn?.last_issue;
        const entries = rows.map(r => (
          <SendRecord key={r.id} r={r} tools={tools.filter(tool => tool.request_id === r.id)} />
        ));
        return key < 0 ? entries[0] : (
          <details key={`turn-${key}`} className="min-w-0 rounded-card bg-surface-softer px-3">
            <summary className="min-h-11 cursor-pointer py-3">
              <strong>{t("monitor.turnRef", { id: String(key) })}</strong> · {stamp(rows[0].sent_at)} ·{" "}
              {turn && t(archived ? "monitor.turnArchived" : "monitor.turnRecent", { sends: numberText(turn.sends) })}
              {(!turn || turn.sends !== rows.length) && <>
                {turn && " · "}{t("monitor.turnPage", { sends: numberText(rows.length) })}
              </>}
              <span className={`block ${failed || empty || uncertain || issue ? "text-analytics-warning" : "text-muted-foreground"}`}>
                {t("monitor.turnOutcomes", { empty: numberText(empty), uncertain: numberText(uncertain), failed: numberText(failed) })}
                {turn && turn.retries > 0 && <> · {t("monitor.turnRetries", {
                  completed: numberText(turn.completed_retries), retries: numberText(turn.retries),
                })}</>}
                {turn && issue && <span className="block">
                  {t("monitor.turnIssues", { issues: numberText(turn.issues), id: numberText(turn.last_issue_id) })}
                  {" · "}{t(`monitor.issues.${issue.kind}`)}{issue.code ? ` ${issue.code}` : ""}
                </span>}
              </span>
            </summary>
            <div className="grid gap-2 pb-2">{entries}</div>
          </details>
        );
      })}
      {pages > 1 && (
        <div className="flex flex-wrap items-center justify-end gap-3">
          <button type="button" disabled={index === 0} className="min-h-11 cursor-pointer px-2 disabled:cursor-default disabled:opacity-50" onClick={() => setPage(index - 1)}>{t("sessions.previous")}</button>
          {index + 1}/{pages}
          <button type="button" disabled={index + 1 === pages} className="min-h-11 cursor-pointer px-2 disabled:cursor-default disabled:opacity-50" onClick={() => setPage(index + 1)}>{t("sessions.next")}</button>
        </div>
      )}
      <ToolReceipts tools={detached} detached />
    </>
  );
}

function SendRecord({ r, tools }: { r: Request; tools: Receipts }) {
  const { t } = useTranslation("usageAnalytics");
  const flags = [
    r.retry_of ? t("monitor.retryOf", { id: String(r.retry_of) }) : r.retry && t("monitor.retry"),
    r.compact && t("monitor.compact"), r.prewarm && t("monitor.prewarm"),
  ].filter(Boolean).join(" · ");
  return (
    <details className="min-w-0 rounded-card border border-border px-3">
      <summary className="min-h-11 cursor-pointer py-3">
        #{r.id} · {stamp(r.sent_at)} · {r.transport} · {t(`monitor.outcome.${r.status}`)} {flags}
        {r.issue && <span className="text-analytics-warning">
          {" · "}{t(`monitor.issues.${r.issue.kind}`)}{r.issue.code ? ` ${r.issue.code}` : ""}
        </span>}
        <span className="ml-2 text-muted-foreground">{t("monitor.wire", { bytes: formatUsageNumber(r.bytes), cached: formatUsageNumber(r.cached) })}</span>
      </summary>
      <div className="grid gap-2 border-t border-border py-2">
        <p>{t("monitor.request", {
          window: numberText(r.window_id), full: numberText(r.full_bytes || undefined),
          input: r.usage_reported ? numberText(r.input) : "—", output: r.usage_reported ? numberText(r.output) : "—",
          duration: r.status === "pending" ? "—" : formatUsageDuration(r.duration_ms),
        })}</p>
        {r.requirements && <Assessment value={r.requirements} />}
        <ToolReceipts tools={tools} />
      </div>
    </details>
  );
}

function ToolReceipts({ tools, detached = false }: { tools: Receipts; detached?: boolean }) {
  const { t } = useTranslation("usageAnalytics");
  if (!tools.length) return null;
  return (
    <details>
      <summary className="min-h-11 cursor-pointer py-3">{t(detached ? "monitor.detachedTools" : "monitor.receipts")} · {tools.length}</summary>
      <ul className="max-h-64 overflow-auto">
        {tools.map((tool, i) => (
          <li key={`${tool.request_id}/${tool.name}/${i}`} className="flex flex-wrap justify-between gap-x-2 border-t border-border py-1">
            <span className="min-w-0 [overflow-wrap:anywhere]">#{tool.request_id ?? "—"} · {tool.name}</span>
            <span>{t(tool.failed ? "monitor.failed" : "monitor.paired")} · {formatUsageDuration(tool.duration_ms)} · {t("monitor.resultBytes", { bytes: formatUsageNumber(tool.bytes) })}</span>
          </li>
        ))}
      </ul>
    </details>
  );
}

function LargestMessages({ metrics }: { metrics: SessionMetrics }) {
  const { t } = useTranslation("usageAnalytics");
  if (!metrics.window?.known || !metrics.largest?.length) return null;
  const roles = ["system", "developer", "user", "assistant", "tool"] as const;
  return (
    <details className="mt-2 rounded-card bg-surface-softer px-3">
      <summary className="min-h-11 cursor-pointer py-3 font-medium">
        {t("monitor.largest")}
        {metrics.input_request_id != null && ` · ${t("monitor.inputRef", { id: String(metrics.input_request_id) })}`}
      </summary>
      <p className="text-muted-foreground">{t("monitor.position")}</p>
      <ol className="mt-1 pb-2">
        {metrics.largest.slice(0, 5).map((row) => {
          const role = roles.find(name => name === row.role);
          return (
            <li key={row.index} className="flex flex-wrap justify-between gap-x-3 border-t border-border py-1">
              <span>#{row.index + 1} · {role ? t(`monitor.roles.${role}`) : t("monitor.unknown")}</span>
              <span className="font-medium">{t("monitor.resultBytes", { bytes: numberText(row.bytes) })}</span>
            </li>
          );
        })}
      </ol>
    </details>
  );
}

function ImageSummary({ value }: { value: SessionMetrics["attachments"] }) {
  const { t } = useTranslation("usageAnalytics");
  const label = t("monitor.images", { n: numberText(value?.count) });
  if (!value?.count) return <p>{label}</p>;
  const bytes = numberText(value.known_bytes);
  const size = value.unknown === 0
    ? t("monitor.imageSize", { bytes })
    : value.unknown < value.count
      ? t("monitor.imageSizePartial", { bytes, unknown: numberText(value.unknown) })
      : t("monitor.imageSizeUnknown");
  return <p>{label} · {size}</p>;
}

export function SessionMonitor({ sessionId, metrics, expanded = false }: { sessionId?: string; metrics?: SessionMetrics; expanded?: boolean }) {
  const { t } = useTranslation("usageAnalytics");
  if (!metrics?.current) return <p className="text-xs text-muted-foreground">{t("monitor.unavailable")}</p>;
  const { current, rotations, window: w } = metrics;
  return (
    <section key={`${sessionId}/${metrics.archive_id}`} className="@container grid min-w-0 gap-3 text-xs leading-5 break-words tabular-nums" aria-label={t("monitor.title")}>
      <header>
        <h3 className="font-semibold">{t("monitor.title")} · {current.provider} · {t("monitor.generation", { n: numberText(current.generation) })}</h3>
        <p className="text-muted-foreground">{t("monitor.scope")}</p>
        <p className="text-muted-foreground">{t("monitor.revision", { date: stamp(metrics.updated_at), revision: String(metrics.revision) })}</p>
      </header>
      <Thread value={current} />
      {!expanded && !!metrics.attachments?.count && <ImageSummary value={metrics.attachments} />}
      {expanded && (
        <>
          {metrics.local && <details>
            <summary className="cursor-pointer py-2.5 font-medium">{t("monitor.local")}</summary>
            <Totals value={metrics.local} />
          </details>}
          <div className="min-w-0">
            <p>{t("monitor.window", { n: numberText(metrics.window_id), users: w?.known ? numberText(w.users) : "—", assistants: w?.known ? numberText(w.assistants) : "—", bytes: w?.known ? formatUsageNumber(metrics.message_bytes) : "—" })}</p>
            <ImageSummary value={metrics.attachments} />
            <LargestMessages metrics={metrics} />
          </div>
          <Timeline key={`${current.provider}/${current.generation}`} sessionId={sessionId} metrics={metrics} thread={current} />
          {rotations?.slice().reverse().map((thread) => (
            <details key={`${thread.provider}/${thread.generation}`} className="min-w-0 border-t border-border">
              <summary className="cursor-pointer py-3 font-medium">
                {thread.provider} · {t("monitor.generation", { n: numberText(thread.generation) })} · {t(`monitor.${thread.unknown ? "unknown" : thread.requirements?.status || "unknown"}`)}
                {thread.reasons?.map((reason) => ` · ${reason}`).join("")}
              </summary>
              <Thread value={thread} />
              <Timeline sessionId={sessionId} metrics={metrics} thread={thread} />
            </details>
          ))}
        </>
      )}
    </section>
  );
}
