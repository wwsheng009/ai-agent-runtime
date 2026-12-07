import { useEffect, useRef, useState } from "react";

import {
  listRuntimeTeamRuns,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";

type RuntimeTeamRunsDataOptions = {
  limit?: number;
};

/**
 * 侧栏的运行摘要：只读 team_runs，不再触碰 legacy teams 目录。
 */
export function useRuntimeTeamRunsData({
  limit = 6,
}: RuntimeTeamRunsDataOptions = {}) {
  const [runtimeRuns, setRuntimeRuns] = useState<RuntimeTeamRun[]>([]);
  const [runtimeRunsError, setRuntimeRunsError] = useState<string | null>(null);
  const [runtimeRunsLoading, setRuntimeRunsLoading] = useState(true);
  const [runtimeRunsRefreshing, setRuntimeRunsRefreshing] = useState(false);
  const requestControllerRef = useRef<AbortController | null>(null);

  useEffect(() => {
    let cancelled = false;
    requestControllerRef.current?.abort();
    const controller = new AbortController();
    requestControllerRef.current = controller;

    void (async () => {
      setRuntimeRunsLoading(true);

      try {
        const response = await listRuntimeTeamRuns({
          limit,
          signal: controller.signal,
        });

        if (cancelled || controller.signal.aborted) {
          return;
        }

        setRuntimeRuns(response.runs);
        setRuntimeRunsError(null);
      } catch (error) {
        if (cancelled || controller.signal.aborted) {
          return;
        }

        const message =
          error instanceof Error ? error.message : "failed to load Team Runs";
        setRuntimeRunsError(message);
      } finally {
        if (
          !cancelled &&
          !controller.signal.aborted &&
          requestControllerRef.current === controller
        ) {
          setRuntimeRunsLoading(false);
          setRuntimeRunsRefreshing(false);
        }
      }
    })();

    return () => {
      cancelled = true;
      requestControllerRef.current?.abort();
      controller.abort();
      if (requestControllerRef.current === controller) {
        requestControllerRef.current = null;
      }
    };
  }, [limit]);

  function refreshRuntimeRuns() {
    requestControllerRef.current?.abort();
    const controller = new AbortController();
    requestControllerRef.current = controller;
    setRuntimeRunsRefreshing(true);
    setRuntimeRunsError(null);

    void listRuntimeTeamRuns({ limit, signal: controller.signal })
      .then((response) => {
        if (
          controller.signal.aborted ||
          requestControllerRef.current !== controller
        ) {
          return;
        }
        setRuntimeRuns(response.runs);
      })
      .catch((error) => {
        if (
          controller.signal.aborted ||
          requestControllerRef.current !== controller
        ) {
          return;
        }
        const message =
          error instanceof Error
            ? error.message
            : "failed to refresh Team Runs";
        setRuntimeRunsError(message);
      })
      .finally(() => {
        if (
          !controller.signal.aborted &&
          requestControllerRef.current === controller
        ) {
          setRuntimeRunsLoading(false);
          setRuntimeRunsRefreshing(false);
        }
      });
  }

  return {
    refreshRuntimeRuns,
    runtimeRuns,
    runtimeRunsError,
    runtimeRunsLoading,
    runtimeRunsRefreshing,
  };
}
