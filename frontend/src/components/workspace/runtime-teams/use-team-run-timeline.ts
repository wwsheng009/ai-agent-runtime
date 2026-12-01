import { useCallback, useEffect, useRef, useState } from "react";

import {
  isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunEvents,
  streamRuntimeTeamEvents,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
  type RuntimeTeamRunEventRecord,
} from "@/lib/runtime-api";

export const TEAM_RUN_TIMELINE_PAGE_SIZE = 200;
export const TEAM_RUN_TIMELINE_MAX_EVENTS = 1000;
export const TEAM_RUN_TIMELINE_POLL_MS = 5_000;
export const TEAM_RUN_TIMELINE_RETRY_MS = 10_000;
export const TEAM_RUN_TIMELINE_RECONNECT_MS = 1_500;
export const TEAM_RUN_TIMELINE_IDLE_TIMEOUT_MS = 45_000;

export type TeamRunTimelineConnection =
  | "idle"
  | "loading"
  | "streaming"
  | "polling"
  | "reconnecting"
  | "error"
  | "unsupported";

function isDocumentHidden(): boolean {
  return document.visibilityState === "hidden";
}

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
  const runIDRef = useRef(run.id);
  const cursorRef = useRef(0);
  const seenRef = useRef(new Set<number>());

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
      setConnection("unsupported");
      setEvents([]);
      setError(null);
      setIsLoading(false);
      return;
    }
    if (runIDRef.current !== run.id) {
      runIDRef.current = run.id;
      seenRef.current = new Set();
      cursorRef.current = Math.max(0, run.event_seq - TEAM_RUN_TIMELINE_PAGE_SIZE);
      setEvents([]);
      setError(null);
    }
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

    const ingest = (incoming: RuntimeTeamRunEventRecord[]) => {
      if (incoming.length === 0) {
        return;
      }
      let cursor = cursorRef.current;
      for (const event of incoming) {
        if (!Number.isFinite(event.seq) || event.seq <= 0) {
          continue;
        }
        seenRef.current.add(event.seq);
        cursor = Math.max(cursor, event.seq);
      }
      cursorRef.current = cursor;
      setEvents((current) => mergeRuntimeTeamRunEvents(current, incoming));
      setError(null);
    };

    const readDelta = async (initial: boolean): Promise<boolean> => {
      requestController?.abort();
      const controller = new AbortController();
      requestController = controller;
      if (initial && events.length === 0) {
        setIsLoading(true);
      }
      try {
        const response = await listRuntimeTeamRunEvents(run.id, {
          afterSeq: cursorRef.current,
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
        ingest(response.events);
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
          if (!stopped) {
            setIsLoading(false);
          }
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
        const ok = await readDelta(false);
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
            ingest([event]);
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
      setIsLoading(events.length === 0);
      const ok = await readDelta(true);
      if (stopped) {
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
    // The effect is scoped to one Run identity and capability surface. Parent
    // polling can change run.version/event_seq without reconnecting the stream.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cursorSupported, isVisible, refreshEpoch, run.id, streamSupported]);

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