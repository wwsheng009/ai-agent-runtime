import { useCallback, useEffect, useEffectEvent, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { RuntimeApiError } from "@/api/runtime/shared";
import {
  getRuntimeTeamRun,
  getRuntimeTeamRunPreflight,
  isRuntimeTeamProductCapabilitySupported,
  startRuntimeTeamRun,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRunPreflightReport,
  type RuntimeTeamRun,
  type RuntimeTeamRunResponse,
} from "@/lib/runtime-api";

import {
  clearStartKey,
  getOrCreateStartKey,
  isDocumentHidden,
  isTerminal,
  isTemporaryRunReadFailure,
  maxTransientErrorPollDelayMs,
  maxRunPollDelayMs,
  minRunPollDelayMs,
  shouldObserve,
  terminalSummaryPollDelayMs,
} from "./runtime-team-runs-view-utils";

type UseRuntimeTeamRunMonitorProps = {
  capabilities: RuntimeTeamProductCapabilities;
  initialDetail?: RuntimeTeamRunResponse | null;
  onRunUpdated: (run: RuntimeTeamRun) => void;
  run: RuntimeTeamRun;
};

function canHaveSummary(run: RuntimeTeamRun) {
  return (
    isTerminal(run) &&
    (run.summary_state === "ready" || run.summary_state === "failed")
  );
}

function matchesDetail(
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

export function useRuntimeTeamRunMonitor({
  capabilities,
  initialDetail = null,
  onRunUpdated,
  run,
}: UseRuntimeTeamRunMonitorProps) {
  const { t } = useTranslation("workspace");
  const [observedRun, setObservedRun] = useState(run);
  const [detail, setDetail] = useState(initialDetail);
  const terminalRevision = isTerminal(run) ? `${run.version}:${run.event_seq}` : "";
  const [error, setError] = useState<string | null>(null);
  const [temporarilyUnavailable, setTemporarilyUnavailable] = useState(false);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isStarting, setIsStarting] = useState(false);
  const [startError, setStartError] = useState<string | null>(null);
  const [preflight, setPreflight] =
    useState<RuntimeTeamRunPreflightReport | null>(null);
  const [preflightError, setPreflightError] = useState<string | null>(null);
  const [isPreflightLoading, setIsPreflightLoading] = useState(false);
  const [preflightDetailsAnchor, setPreflightDetailsAnchor] =
    useState<HTMLElement | null>(null);
  const requestControllerRef = useRef<AbortController | null>(null);
  const preflightControllerRef = useRef<AbortController | null>(null);
  const terminalSummaryObservationRef = useRef({
    runId: run.id,
    count: 0,
  });
  const pollDelayRef = useRef(minRunPollDelayMs);
  const pollProgressRef = useRef({
    runId: run.id,
    noProgressCount: 0,
    failureCount: 0,
  });
  const observedRunRef = useRef(run);
  const onRunUpdatedRef = useRef(onRunUpdated);
  const selectedRunIdRef = useRef(run.id);
  const tRef = useRef(t);

  useEffect(() => {
    onRunUpdatedRef.current = onRunUpdated;
    tRef.current = t;
  }, [onRunUpdated, t]);

  useEffect(() => {
    selectedRunIdRef.current = run.id;
    return () => {
      selectedRunIdRef.current = "";
    };
  }, [run.id]);

  useEffect(() => {
    const previousRun = observedRunRef.current;
    if (
      previousRun.id === run.id &&
      (run.version < previousRun.version ||
        run.event_seq < previousRun.event_seq)
    ) {
      return;
    }

    const resetRunScopedState =
      previousRun.id !== run.id ||
      previousRun.version !== run.version ||
      previousRun.status !== run.status;
    observedRunRef.current = run;
    setObservedRun(run);
    if (resetRunScopedState) {
      setError(null);
      setTemporarilyUnavailable(false);
      setStartError(null);
      setPreflight(null);
      setPreflightError(null);
    }
  }, [run]);

  const loadPreflight = useCallback(
    async (targetRun: RuntimeTeamRun = observedRunRef.current) => {
      const isDraft = targetRun.status.trim().toLowerCase() === "draft";
      const supported = isRuntimeTeamProductCapabilitySupported(
        capabilities,
        "run_preflight",
      );
      if (targetRun.id !== selectedRunIdRef.current || !isDraft || !supported) {
        preflightControllerRef.current?.abort();
        setIsPreflightLoading(false);
        setPreflight(null);
        setPreflightError(null);
        return null;
      }

      preflightControllerRef.current?.abort();
      const controller = new AbortController();
      preflightControllerRef.current = controller;
      setIsPreflightLoading(true);
      setPreflightError(null);
      try {
        const response = await getRuntimeTeamRunPreflight(targetRun.id, {
          signal: controller.signal,
        });
        if (
          controller.signal.aborted ||
          preflightControllerRef.current !== controller ||
          targetRun.id !== selectedRunIdRef.current
        ) {
          return response.preflight;
        }
        if (
          response.preflight.run_id !== targetRun.id ||
          response.preflight.version !== targetRun.version
        ) {
          setPreflight(null);
          return null;
        }
        setPreflight(response.preflight);
        setPreflightError(null);
        return response.preflight;
      } catch (loadError) {
        if (
          controller.signal.aborted ||
          preflightControllerRef.current !== controller
        ) {
          return null;
        }
        setPreflight((current) =>
          current?.run_id === targetRun.id &&
          current.version === targetRun.version
            ? current
            : null,
        );
        setPreflightError(
          loadError instanceof Error
            ? loadError.message
            : tRef.current("panels.teamsPanels.runs.preflightUnavailable"),
        );
        return null;
      } finally {
        if (
          !controller.signal.aborted &&
          preflightControllerRef.current === controller &&
          targetRun.id === selectedRunIdRef.current
        ) {
          setIsPreflightLoading(false);
        }
      }
    },
    [capabilities],
  );

  useEffect(() => {
    void loadPreflight();
    return () => {
      preflightControllerRef.current?.abort();
      preflightControllerRef.current = null;
    };
  }, [loadPreflight, run.id, run.status, run.version]);

  const observeRun = useCallback(async () => {
    requestControllerRef.current?.abort();
    const controller = new AbortController();
    requestControllerRef.current = controller;
    setIsRefreshing(true);
    try {
      const response = await getRuntimeTeamRun(run.id, {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        requestControllerRef.current !== controller ||
        run.id !== selectedRunIdRef.current
      ) {
        return null;
      }
      if (response.run.id !== run.id) {
        throw new Error(
          tRef.current("panels.teamsPanels.runs.selectedRunUnavailable"),
        );
      }
      const previousRun = observedRunRef.current;
      if (
        response.run.version < previousRun.version ||
        response.run.event_seq < previousRun.event_seq
      ) {
        // A refresh can finish after another surface has already delivered a
        // newer snapshot. Never move the monitor's authoritative view or
        // cursor backwards when that happens.
        return previousRun;
      }
      const madeProgress =
        response.run.event_seq > previousRun.event_seq ||
        response.run.version > previousRun.version;
      observedRunRef.current = response.run;
      setObservedRun(response.run);
      // Replace even when the CAS did not move: a newer diagnostic may
      // supersede a usable body before the Run projection has caught up.
      setDetail(response);
      onRunUpdatedRef.current(response.run);
      setError(null);
      setTemporarilyUnavailable(false);
      if (
        response.run.summary_state === "pending" &&
        isTerminal(response.run)
      ) {
        pollProgressRef.current.noProgressCount = 0;
        pollProgressRef.current.failureCount = 0;
        pollDelayRef.current = terminalSummaryPollDelayMs;
      } else if (!isTerminal(response.run)) {
        pollProgressRef.current.failureCount = 0;
        if (madeProgress) {
          pollProgressRef.current.noProgressCount = 0;
          pollDelayRef.current = minRunPollDelayMs;
        } else {
          pollProgressRef.current.noProgressCount += 1;
          pollDelayRef.current = Math.min(
            minRunPollDelayMs *
              2 ** (pollProgressRef.current.noProgressCount - 1),
            maxRunPollDelayMs,
          );
        }
      }
      return response.run;
    } catch (loadError) {
      if (
        controller.signal.aborted ||
        requestControllerRef.current !== controller
      ) {
        return null;
      }
      setError(
        loadError instanceof Error
          ? loadError.message
          : tRef.current("panels.teamsPanels.runs.refreshFailed"),
      );
      const isRetryableResponse =
        loadError instanceof RuntimeApiError &&
        (loadError.status === 429 || loadError.status === 503);
      setTemporarilyUnavailable(isTemporaryRunReadFailure(loadError));
      pollProgressRef.current.failureCount += 1;
      const backoffDelay = Math.min(
        minRunPollDelayMs * 2 ** (pollProgressRef.current.failureCount - 1),
        maxTransientErrorPollDelayMs,
      );
      pollDelayRef.current =
        isRetryableResponse && loadError.retryAfterMs !== null
          ? Math.max(minRunPollDelayMs, loadError.retryAfterMs)
          : backoffDelay;
      return null;
    } finally {
      if (
        !controller.signal.aborted &&
        requestControllerRef.current === controller
      ) {
        setIsRefreshing(false);
      }
    }
  }, [run.id]);

  // Reading a detail must not restart polling, but visibility changes need
  // the latest detail and the remaining observation budget.
  const needsObservation = useEffectEvent(() => {
    const current = observedRunRef.current;
    return (
      shouldObserve(current, terminalSummaryObservationRef.current.count) ||
      (canHaveSummary(current) && !matchesDetail(detail, current))
    );
  });

  useEffect(() => {
    let cancelled = false;
    let timer: number | undefined;
    if (pollProgressRef.current.runId !== run.id) {
      pollProgressRef.current = {
        runId: run.id,
        noProgressCount: 0,
        failureCount: 0,
      };
      pollDelayRef.current = minRunPollDelayMs;
    }
    if (terminalSummaryObservationRef.current.runId !== run.id) {
      terminalSummaryObservationRef.current = { runId: run.id, count: 0 };
    }

    const observe = async () => {
      if (isDocumentHidden()) {
        return;
      }
      const nextRun = await observeRun();
      if (cancelled || isDocumentHidden()) {
        return;
      }
      // The callback outlives the render that created it. Use the ref on
      // failed reads so a terminal snapshot followed by a transient error
      // cannot fall back to the initial active snapshot and reset the bounded
      // summary observation window.
      const current = nextRun ?? observedRunRef.current;
      if (isTerminal(current) && current.summary_state === "pending") {
        terminalSummaryObservationRef.current.count += 1;
      } else if (!isTerminal(current)) {
        terminalSummaryObservationRef.current.count = 0;
      }
      if (shouldObserve(current, terminalSummaryObservationRef.current.count)) {
        timer = window.setTimeout(observe, pollDelayRef.current);
      }
    };

    const handleVisibilityChange = () => {
      if (cancelled) {
        return;
      }
      if (isDocumentHidden()) {
        if (timer !== undefined) {
          window.clearTimeout(timer);
          timer = undefined;
        }
        requestControllerRef.current?.abort();
        requestControllerRef.current = null;
        setIsRefreshing(false);
        return;
      }
      if (timer !== undefined) {
        window.clearTimeout(timer);
        timer = undefined;
      }
      if (needsObservation()) {
        void observe();
      }
    };
    document.addEventListener("visibilitychange", handleVisibilityChange);

    if (needsObservation()) {
      void observe();
    }

    return () => {
      cancelled = true;
      if (timer !== undefined) {
        window.clearTimeout(timer);
      }
      document.removeEventListener("visibilitychange", handleVisibilityChange);
      requestControllerRef.current?.abort();
      requestControllerRef.current = null;
      preflightControllerRef.current?.abort();
      preflightControllerRef.current = null;
    };
  }, [observeRun, run.id, run.status, run.summary_state, terminalRevision]);

  const canStart =
    observedRun.status.trim().toLowerCase() === "draft" &&
    isRuntimeTeamProductCapabilitySupported(capabilities, "run_start") &&
    isRuntimeTeamProductCapabilitySupported(capabilities, "run_preflight") &&
    !isPreflightLoading &&
    !preflightError &&
    preflight?.run_id === observedRun.id &&
    preflight.version === observedRun.version &&
    preflight.ready;
  const isDraftRun = observedRun.status.trim().toLowerCase() === "draft";
  const preflightIsSupported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_preflight",
  );
  const preflightFindings = preflight?.findings ?? [];
  const preflightBlockers =
    preflight?.blockers ??
    preflightFindings.filter((finding) => finding.severity === "blocker");
  const preflightWarnings =
    preflight?.warnings ??
    preflightFindings.filter((finding) => finding.severity === "warning");
  const preflightInfos =
    preflight?.infos ??
    preflightFindings.filter((finding) => finding.severity === "info");

  async function handleStart() {
    if (!canStart || isStarting) {
      return;
    }
    const attemptedRun = observedRun;
    setIsStarting(true);
    setStartError(null);
    const idempotencyKey = getOrCreateStartKey(
      attemptedRun.id,
      attemptedRun.version,
    );
    try {
      const response = await startRuntimeTeamRun(
        attemptedRun.id,
        { expected_version: attemptedRun.version },
        { idempotencyKey },
      );
      clearStartKey(attemptedRun.id, attemptedRun.version);
      if (selectedRunIdRef.current !== attemptedRun.id) {
        return;
      }
      setObservedRun(response.run);
      observedRunRef.current = response.run;
      onRunUpdatedRef.current(response.run);
    } catch (startFailure) {
      if (selectedRunIdRef.current !== attemptedRun.id) {
        return;
      }
      setStartError(
        startFailure instanceof Error
          ? startFailure.message
          : t("panels.teamsPanels.runs.startFailed"),
      );
      // Start may have lost a version race, or the server may have committed
      // while its response was lost. Refresh Runtime state before allowing a
      // retry; only a matching fresh draft preflight can enable Start again.
      setPreflight(null);
      setPreflightError(null);
      const latestRun = await observeRun();
      if (!latestRun || selectedRunIdRef.current !== attemptedRun.id) {
        return;
      }
      if (
        latestRun.status.trim().toLowerCase() !== "draft" ||
        latestRun.version !== attemptedRun.version
      ) {
        clearStartKey(attemptedRun.id, attemptedRun.version);
      }
      if (latestRun.status.trim().toLowerCase() === "draft") {
        await loadPreflight(latestRun);
      } else {
        setStartError(null);
      }
    } finally {
      if (selectedRunIdRef.current === attemptedRun.id) {
        setIsStarting(false);
      }
    }
  }

  const summaryLabel =
    observedRun.summary_state === "pending"
      ? t("panels.teamsPanels.runs.summaryStates.pending")
      : observedRun.summary_state === "ready"
        ? t("panels.teamsPanels.runs.summaryStates.ready")
        : observedRun.summary_state === "failed"
          ? t("panels.teamsPanels.runs.summaryStates.failed")
          : observedRun.summary_state === "not_applicable"
            ? t("panels.teamsPanels.runs.summaryStates.not_applicable")
            : t("panels.teamsPanels.runs.summaryStates.unknown");
  const statusLabel =
    observedRun.status || t("panels.teamsPanels.details.statusUnknown");
  const applyRunUpdate = (nextRun: RuntimeTeamRun) => {
    setObservedRun(nextRun);
    observedRunRef.current = nextRun;
    onRunUpdatedRef.current(nextRun);
  };

  return {
    applyRunUpdate,
    canStart,
    error,
    handleStart,
    isDraftRun,
    isPreflightLoading,
    isRefreshing,
    isStarting,
    loadPreflight,
    observeRun,
    preflight,
    preflightBlockers,
    preflightDetailsAnchor,
    preflightError,
    preflightFindings,
    preflightInfos,
    preflightIsSupported,
    preflightWarnings,
    setPreflightDetailsAnchor,
    startError,
    statusLabel,
    summaryDetail:
      canHaveSummary(observedRun) && matchesDetail(detail, observedRun)
        ? detail
        : null,
    summaryLabel,
    temporarilyUnavailable,
    observedRun,
  };
}
