import { useCallback, useEffect, useEffectEvent, useRef, useState } from "react";

import {
  isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunEvents,
  streamRuntimeTeamEvents,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunEventRecord,
} from "@/lib/runtime-api";

import { isDocumentHidden, isTerminal } from "./runtime-team-runs-view-utils";

export const TEAM_RUN_TIMELINE_PAGE_SIZE = 200;
export const TEAM_RUN_TIMELINE_MAX_EVENTS = 1000;
export const TEAM_RUN_TIMELINE_POLL_MS = 5_000;
export const TEAM_RUN_TIMELINE_RETRY_MS = 10_000;
export const TEAM_RUN_TIMELINE_RECONNECT_MS = 1_500;
export const TEAM_RUN_TIMELINE_IDLE_TIMEOUT_MS = 45_000;

export type TeamRunTimelineConnection =
  | "idle"
  | "settled"
  | "more"
  | "loading"
  | "streaming"
  | "polling"
  | "reconnecting"
  | "error"
  | "unsupported";

export function mergeRuntimeTeamRunEvents(
  current: RuntimeTeamRunEventRecord[],
  incoming: RuntimeTeamRunEventRecord[],
): RuntimeTeamRunEventRecord[] {
  if (incoming.length === 0) {
    return current;
  }
  const bySeq = new Map<number, RuntimeTeamRunEventRecord>();
  for (const event of current) {
    bySeq.set(event.seq, event);
  }
  for (const event of incoming) {
    bySeq.set(event.seq, event);
  }
  return Array.from(bySeq.values())
    .sort((left, right) => left.seq - right.seq)
    .slice(-TEAM_RUN_TIMELINE_MAX_EVENTS);
}

function errorMessage(error: unknown): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : "Team Run event timeline is unavailable";
}

export function useRuntimeTeamRunTimeline(
  run: RuntimeTeamRun,
  capabilities: RuntimeTeamProductCapabilities,
) {
  const cursorSupported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_event_cursor",
  );
  const streamSupported = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "event_stream",
  );
  const [events, setEvents] = useState<RuntimeTeamRunEventRecord[]>([]);
  const [connection, setConnection] = useState<TeamRunTimelineConnection>(
    cursorSupported ? "loading" : "unsupported",
  );
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [refreshEpoch, setRefreshEpoch] = useState(0);
  const [isVisible, setIsVisible] = useState(() => !isDocumentHidden());
  const runIDRef = useRef<string | null>(null);
  const cursorRef = useRef(0);
  const completedReadRef = useRef<string | null>(null);
  const terminalSnapshot = isTerminal(run)
    ? `${run.event_seq}:${run.summary_state}:${refreshEpoch}`
    : null;
  // Only use the projection to open a new window. Active Run updates
  // must not move the live cursor or reconnect a healthy stream.
  const initialCursor = useEffectEvent(() =>
    Number.isSafeInteger(run.event_seq)
      ? Math.max(0, run.event_seq - TEAM_RUN_TIMELINE_PAGE_SIZE)
      : 0,
  );

  useEffect(() => {
    const handleVisibilityChange = () => {
      setIsVisible(!isDocumentHidden());
    };
    document.addEventListener("visibilitychange", handleVisibilityChange);
    return () => {
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, []);

  useEffect(() => {
    if (!cursorSupported) {
      runIDRef.current = null;
      setConnection("unsupported");
      setEvents([]);
      setError(null);
      setIsLoading(false);
      return;
    }
    if (runIDRef.current !== run.id) {
      runIDRef.current = run.id;
      cursorRef.current = initialCursor();
      completedReadRef.current = null;
      setEvents([]);
      setError(null);
    }
    // Tab visibility may resume an interrupted request, not silently load
    // another window after a completed terminal read.
    if (terminalSnapshot !== null && completedReadRef.current === terminalSnapshot) {
      return;
    }
    completedReadRef.current = null;
    if (!isVisible) {
      setConnection("idle");
      setIsLoading(false);
      return;
    }

    let stopped = false;
    let reconnecting = false;
    let retryTimer: ReturnType<typeof setTimeout> | undefined;
    let pollTimer: ReturnType<typeof setTimeout> | undefined;
    let streamController: AbortController | null = null;
    let requestController: AbortController | null = null;

    const ingest = (incoming: RuntimeTeamRunEventRecord[], cursor: number) => {
      cursorRef.current = Math.max(cursorRef.current, cursor);
      if (incoming.length > 0) {
        setEvents((current) => mergeRuntimeTeamRunEvents(current, incoming));
      }
      setError(null);
    };

    let fullPage = false;
    const readDelta = async (): Promise<boolean> => {
      requestController?.abort();
      const controller = new AbortController();
      requestController = controller;
      const afterSeq = cursorRef.current;
      try {
        const response = await listRuntimeTeamRunEvents(run.id, {
          afterSeq,
          limit: TEAM_RUN_TIMELINE_PAGE_SIZE,
          signal: controller.signal,
        });
        if (stopped || controller.signal.aborted) {
          return false;
        }
        if (response.run_id !== run.id) {
          setError("Runtime returned events for a different Team Run");
          return false;
        }
        const { events: page, next_cursor: next } = response;
        if (
          response.after_seq !== afterSeq ||
          page.length > TEAM_RUN_TIMELINE_PAGE_SIZE ||
          !Number.isSafeInteger(next) ||
          next !== (page.at(-1)?.seq ?? afterSeq) ||
          page.some(({ seq }, index) =>
            !Number.isSafeInteger(seq) || seq <= (index ? page[index - 1].seq : afterSeq),
          )
        ) {
          setError("Runtime returned an invalid Team Run event cursor");
          return false;
        }
        fullPage = page.length === TEAM_RUN_TIMELINE_PAGE_SIZE;
        ingest(page, next);
        return true;
      } catch (readError) {
        if (stopped || controller.signal.aborted) {
          return false;
        }
        setError(errorMessage(readError));
        return false;
      } finally {
        if (requestController === controller) {
          requestController = null;
        }
      }
    };

    const startPolling = () => {
      if (stopped) {
        return;
      }
      setConnection("polling");
      const poll = async () => {
        if (stopped) {
          return;
        }
        const ok = await readDelta();
        if (stopped) {
          return;
        }
        setConnection(ok ? "polling" : "error");
        pollTimer = setTimeout(
          () => void poll(),
          ok ? TEAM_RUN_TIMELINE_POLL_MS : TEAM_RUN_TIMELINE_RETRY_MS,
        );
      };
      pollTimer = setTimeout(() => void poll(), TEAM_RUN_TIMELINE_POLL_MS);
    };

    const startStream = async () => {
      if (stopped) {
        return;
      }
      const controller = new AbortController();
      streamController = controller;
      if (!reconnecting) {
        setConnection(cursorRef.current > 0 ? "reconnecting" : "loading");
      } else {
        setConnection("reconnecting");
      }
      reconnecting = true;
      try {
        await streamRuntimeTeamEvents(run.id, {
          after: cursorRef.current,
          idleTimeoutMs: TEAM_RUN_TIMELINE_IDLE_TIMEOUT_MS,
          signal: controller.signal,
          onClose: () => {
            if (!stopped && !controller.signal.aborted) {
              setConnection("reconnecting");
            }
          },
          onEvent: (event) => {
            if (stopped || controller.signal.aborted) {
              return;
            }
            if (!Number.isSafeInteger(event.seq) || event.seq <= 0) {
              return;
            }
            ingest([event], event.seq);
            setConnection("streaming");
          },
          onOpen: () => {
            if (!stopped && !controller.signal.aborted) {
              setConnection("streaming");
              setError(null);
            }
          },
        });
        if (stopped || controller.signal.aborted) {
          return;
        }
        setConnection("reconnecting");
        retryTimer = setTimeout(
          () => void startStream(),
          TEAM_RUN_TIMELINE_RECONNECT_MS,
        );
      } catch (streamError) {
        if (stopped || controller.signal.aborted) {
          return;
        }
        setConnection("polling");
        setError(errorMessage(streamError));
        startPolling();
      } finally {
        if (streamController === controller) {
          streamController = null;
        }
      }
    };

    const start = async () => {
      setConnection("loading");
      setIsLoading(true);
      let ok = await readDelta();
      // The Run projection may lag the Team log. Drain full terminal pages
      // up to one display window per refresh, without opening a live feed.
      for (
        let loaded = TEAM_RUN_TIMELINE_PAGE_SIZE;
        terminalSnapshot !== null &&
        !stopped && ok && fullPage &&
        loaded < TEAM_RUN_TIMELINE_MAX_EVENTS;
        loaded += TEAM_RUN_TIMELINE_PAGE_SIZE
      ) {
        ok = await readDelta();
      }
      if (stopped) {
        return;
      }
      setIsLoading(false);
      if (terminalSnapshot !== null) {
        completedReadRef.current = terminalSnapshot;
        setConnection(!ok ? "error" : fullPage ? "more" : "settled");
        return;
      }
      if (ok && streamSupported) {
        void startStream();
        return;
      }
      startPolling();
    };

    void start();

    return () => {
      stopped = true;
      streamController?.abort();
      requestController?.abort();
      if (retryTimer !== undefined) {
        clearTimeout(retryTimer);
      }
      if (pollTimer !== undefined) {
        clearTimeout(pollTimer);
      }
    };
  }, [
    cursorSupported,
    isVisible,
    refreshEpoch,
    run.id,
    streamSupported,
    terminalSnapshot,
  ]);

  const refresh = useCallback(() => {
    setRefreshEpoch((current) => current + 1);
  }, []);

  return {
    connection,
    error,
    events,
    isLoading,
    refresh,
  };
}