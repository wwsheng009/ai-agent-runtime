import { RuntimeApiError } from "@/api/runtime/shared";
import type { RuntimeTeamRun, RuntimeTeamRunResponse } from "@/lib/runtime-api";

const terminalStatuses = new Set([
  "done",
  "failed",
  "partially_completed",
  "canceled",
]);
const maxTerminalSummaryObservations = 8;
export const minRunPollDelayMs = 1_000;
export const maxRunPollDelayMs = 8_000;
export const maxTransientErrorPollDelayMs = 8_000;
export const terminalSummaryPollDelayMs = 5_000;

export function isTerminal(run: RuntimeTeamRun): boolean {
  return terminalStatuses.has(run.status.trim().toLowerCase());
}

export function isTemporaryRunReadFailure(error: unknown): boolean {
  if (error instanceof RuntimeApiError) {
    return error.status === 429 || error.status === 503;
  }
  return (
    error instanceof TypeError ||
    (typeof DOMException !== "undefined" &&
      error instanceof DOMException &&
      error.name === "TimeoutError")
  );
}

export function isDocumentHidden(): boolean {
  return document.visibilityState === "hidden";
}

export function shouldObserve(
  run: RuntimeTeamRun,
  terminalSummaryObservations = 0,
): boolean {
  if (run.status.trim().toLowerCase() === "draft") {
    return false;
  }
  return (
    !isTerminal(run) ||
    (run.summary_state === "pending" &&
      terminalSummaryObservations < maxTerminalSummaryObservations)
  );
}

function createIdempotencyKey(runId: string): string {
  const cryptoApi = globalThis.crypto;
  if (cryptoApi && typeof cryptoApi.randomUUID === "function") {
    return `web-team-run-start-${runId}-${cryptoApi.randomUUID()}`;
  }
  return `web-team-run-start-${runId}-${Date.now()}`;
}

export function getOrCreateStartKey(runId: string, version: number): string {
  const storageKey = `team-run-start:${runId}:${version}`;
  try {
    const existing = window.sessionStorage.getItem(storageKey);
    if (existing) {
      return existing;
    }
  } catch {
    // Storage may be unavailable in privacy-restricted browser contexts.
  }
  const idempotencyKey = createIdempotencyKey(runId);
  try {
    window.sessionStorage.setItem(storageKey, idempotencyKey);
  } catch {
    // Keep this attempt usable even when sessionStorage is disabled.
  }
  return idempotencyKey;
}

export function clearStartKey(runId: string, version: number): void {
  try {
    window.sessionStorage.removeItem(`team-run-start:${runId}:${version}`);
  } catch {
    // Storage may be unavailable in privacy-restricted browser contexts.
  }
}

export function formatTimestamp(value: string | null | undefined): string {
  if (!value) {
    return "—";
  }
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return value;
  }
  return date.toLocaleString();
}

export function canHaveSummary(run: RuntimeTeamRun) {
  return (
    isTerminal(run) &&
    (run.summary_state === "ready" || run.summary_state === "failed")
  );
}

export function matchesDetail(
  detail: RuntimeTeamRunResponse | null,
  run: RuntimeTeamRun,
) {
  const snapshot = detail?.run;
  return (
    snapshot?.id === run.id &&
    snapshot.version === run.version &&
    snapshot.event_seq === run.event_seq &&
    snapshot.status === run.status &&
    snapshot.summary_state === run.summary_state
  );
}
